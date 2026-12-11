package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/secret"
)

// db-check 和 init 是部署脚本和平台之间的约定（deploy/install.sh、deploy/vm/arris-backup.sh 按输出和退出码判断）：输出的格式、退出码都不能改。

// db-check 的退出码。
const (
	dbCheckOK       = 0
	dbCheckFailed   = 1 // 别的错误（包括命令行写得不对：2 留给"文件不存在"）
	dbCheckMissing  = 2 // 文件不存在
	dbCheckDamaged  = 3 // 完整性或外键检查不通过、结构版本不是正数、不是这个平台的库
	dbCheckTooNew   = 4 // 库的结构版本比程序新
	dbCheckKeyWrong = 5 // 服务器密钥对不上，或者库里有加密数据而没有给密钥
)

const dbCheckUsage = `用法：arris db-check [--db 文件]

只读检查数据库：完整性和外键、结构版本、应用标识、服务器密钥。不启动服务，不写库文件和 -wal。
不给 --db 时检查数据目录里的 arris.db。

旁边没有 -wal、-journal 的库文件（arris backup 写出的独立快照、干净关闭的库）按不可变文件打开，不新建任何文件。
旁边有 -wal 和 -shm 的（服务正开着，或者上次没有干净关闭）按在用的库只读打开，读得到 -wal 里的数据，已有的 -shm
内容可能变化。所有检查在同一个读事务里做。
符号链接、旁边有 -journal 的、有 -wal 而没有 -shm 的不检查，退出码 1。

正常时输出一行：ok schema=库的结构版本 app_schema=程序的结构版本 key=match|none
（key=none：库里没有用服务器密钥加密的数据）

退出码：0 正常（库的版本比程序旧也是 0，启动时会升级）；2 文件不存在；3 完整性或外键检查不通过、
结构版本不是正数、或者不是这个平台的库；4 库的结构版本比程序新；5 服务器密钥对不上，或库里有加密数据而没有
服务器密钥；1 别的错误（包括读不了密钥文件）。
`

// integrityLimit 是完整性检查最多报几条问题。
const integrityLimit = 5

// dbCheck 是 db-check 命令。它自己打印、返回退出码（退出码是约定，不走 run 的统一处理）。
func (a *app) dbCheck(ctx context.Context, args []string) int {
	flags := a.newFlagSet("db-check")
	file := flags.String("db", "", "要检查的库文件")
	positional, err := parseArgs(flags, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(a.stdout, dbCheckUsage)
		return dbCheckOK
	case err != nil || len(positional) != 0:
		fmt.Fprint(a.stderr, dbCheckUsage)
		return dbCheckFailed
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(a.stderr, "错误：%s\n", message(err))
		return dbCheckFailed
	}
	path := *file
	if path == "" {
		path = cfg.DBPath()
	}
	line, code, err := checkDatabase(ctx, cfg, path)
	if err != nil {
		fmt.Fprintf(a.stderr, "错误：%s\n", message(err))
		return code
	}
	fmt.Fprintln(a.stdout, line)
	return dbCheckOK
}

// checkDatabase 只读检查 path 处的库：完整性和外键 → 结构版本和应用标识 → 服务器密钥（cfg 里的 ARRIS_SECRET_KEY 或数据
// 目录里的 secret.key），都在同一个读事务里（在用的库也是同一个时刻的样子）。通过时返回约定的那一行；没通过时返回退出码
// 和原因。原因里没有密钥，也没有库里的数据。
//
// 不检查（退出码 1）的：path 是符号链接（-wal、-journal 该在它指向的文件旁边，在链接旁边找会把在用的库当成独立快照）；
// 旁边有 -journal（没写完的事务留下的回滚日志：主文件要先回滚才可信，只读检查做不了）；旁边有 -wal 而没有 -shm（只
// 拷了主文件和 -wal、或者 -shm 被删了：只读打开要新建 -shm）。悬空的符号链接按文件不存在（2）。
func checkDatabase(ctx context.Context, cfg config.Config, path string) (string, int, error) {
	appSchema, err := db.LatestVersion()
	if err != nil {
		return "", dbCheckFailed, err
	}
	if code, err := refuseUnsettled(path); err != nil {
		return "", code, err
	}
	conn, err := db.OpenReadOnly(path)
	switch {
	case errors.Is(err, db.ErrNoDatabase):
		return "", dbCheckMissing, err
	case db.IsCorrupt(err):
		return "", dbCheckDamaged, fmt.Errorf("不是完好的数据库：%w", err) // err 里有路径
	case err != nil:
		return "", dbCheckFailed, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", damagedOr(err), err
	}
	defer tx.Rollback()

	// 先查完整性：库坏了的时候，后面读出来的版本、密文都不可信。
	schema, err := db.Version(ctx, tx)
	if err != nil {
		return "", damagedOr(err), fmt.Errorf("读结构版本：%w", err)
	}
	problems, err := db.CheckIntegrity(ctx, tx, integrityLimit)
	if err != nil {
		return "", damagedOr(err), fmt.Errorf("完整性检查：%w", err)
	}
	if len(problems) > 0 {
		return "", dbCheckDamaged, errors.New(strings.Join(problems, "；"))
	}
	// 结构版本 0 是一张表都没建过的库（空文件，或者不是这个平台的库）：serve 会把它当成新库从头建表，
	// 原来该在这里的数据就悄悄没了，不能报正常。
	if schema == 0 {
		return "", dbCheckDamaged, fmt.Errorf("%s 的结构版本是 0：空文件，或者不是这个平台的数据库", path)
	}
	if _, err := db.Identify(ctx, tx); errors.Is(err, db.ErrForeignDatabase) {
		return "", dbCheckDamaged, fmt.Errorf("%s %w", path, err)
	} else if err != nil {
		return "", damagedOr(err), err
	}
	if schema > appSchema {
		return "", dbCheckTooNew, fmt.Errorf("库的结构版本 %d 比程序的 %d 新", schema, appSchema)
	}

	key, err := checkKeyAgainst(ctx, cfg, tx)
	if err != nil {
		var kerr *keyError
		if errors.As(err, &kerr) {
			return "", dbCheckKeyWrong, err
		}
		return "", damagedOr(err), err
	}
	return fmt.Sprintf("ok schema=%d app_schema=%d key=%s", schema, appSchema, key), dbCheckOK, nil
}

// refuseUnsettled 是 db-check 不检查的几种输入（见 checkDatabase）：返回退出码和原因；可以检查时返回 0, nil。
func refuseUnsettled(path string) (int, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return dbCheckMissing, fmt.Errorf("%w：%s", db.ErrNoDatabase, path)
	}
	link, err := os.Lstat(path)
	if err != nil {
		return dbCheckFailed, err
	}
	if link.Mode()&fs.ModeSymlink != 0 {
		return dbCheckFailed, fmt.Errorf("%s 是符号链接，不检查", path)
	}
	wal, shm, journal, err := db.Sidecars(path)
	switch {
	case err != nil:
		return dbCheckFailed, err
	case journal:
		return dbCheckFailed, fmt.Errorf("%s 旁边有 -journal（没写完的事务留下的回滚日志），不检查", path)
	case wal && !shm:
		return dbCheckFailed, fmt.Errorf("%s 旁边有 -wal 而没有 -shm，不检查", path)
	}
	return 0, nil
}

// damagedOr 把"库文件坏了"的错误归到 3，别的归到 1。
func damagedOr(err error) int {
	if db.IsCorrupt(err) {
		return dbCheckDamaged
	}
	return dbCheckFailed
}

// keyError 是服务器密钥和库对不上（退出码 5）。
type keyError struct{ msg string }

func (e *keyError) Error() string { return e.msg }

// checkKeyAgainst 用库里已有的密文核对服务器密钥（同 serve，见 keycheck.go）：库里没有加密的数据时不需要密钥，
// 返回 "none"；有加密的数据、手上的密钥解得开（哪怕只解得开一部分，同 serve）时返回 "match"。密钥不对、太短、没有时
// 返回 *keyError（退出码 5）；密钥文件在而读不了（权限、I/O 错误）时是别的错误（退出码 1）：那说明不了密钥对不对。
func checkKeyAgainst(ctx context.Context, cfg config.Config, conn db.Querier) (string, error) {
	cols, err := presentEncryptedColumns(ctx, conn)
	if err != nil {
		return "", err
	}
	has, err := hasEncryptedDataIn(ctx, conn, cols)
	if err != nil {
		return "", err
	}
	if !has {
		return "none", nil
	}
	box, source, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil && source == "" {
		return "", fmt.Errorf("库里有用服务器密钥加密的数据，%w", err) // 读密钥文件出错
	}
	if err != nil {
		return "", &keyError{"库里有用服务器密钥加密的数据，服务器密钥用不了：" + err.Error()}
	}
	if box == nil {
		return "", &keyError{fmt.Sprintf("库里有用服务器密钥加密的数据，没有服务器密钥（ARRIS_SECRET_KEY 没有设置，%s 也不存在）",
			cfg.SecretKeyFile())}
	}
	kc, err := checkServerKeyIn(ctx, conn, box, cols)
	if err != nil {
		return "", err
	}
	if kc.ok == 0 {
		where := "环境变量 ARRIS_SECRET_KEY"
		if source == secret.FromFile {
			where = cfg.SecretKeyFile()
		}
		return "", &keyError{fmt.Sprintf("服务器密钥（来自 %s）解不开库里加密的数据（核对了 %d 条，一条都解不开）", where, kc.checked)}
	}
	return "match", nil
}
