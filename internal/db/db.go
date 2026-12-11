// Package db 打开 SQLite 数据库并执行内嵌的迁移脚本。
package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // 纯 Go 的 SQLite 驱动，注册名为 "sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Open 打开（必要时创建）path 处的数据库，并设置好全库通用的参数：
// WAL、外键约束、写锁等待，以及"事务一开始就拿写锁"，避免读事务升级写事务时互相等死。
func Open(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建数据目录: %w", err)
		}
	}
	conn, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	// SQLite 同一时刻只有一个写者；连接数给小一点，读可以并行，写靠 busy_timeout 排队。
	conn.SetMaxOpenConns(4)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("打开数据库 %s: %w", path, err)
	}
	return conn, nil
}

func dsn(path string) string {
	// SQLite 的 URI 文件名里只有这三个字符需要转义，中文和空格可以原样出现。
	escaped := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
	pragmas := []string{
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"foreign_keys(ON)",
		"busy_timeout(5000)",
	}
	q := "_txlock=immediate"
	for _, p := range pragmas {
		q += "&_pragma=" + p
	}
	return "file:" + escaped + "?" + q
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		prefix, _, ok := strings.Cut(name, "_")
		if !ok || !strings.HasSuffix(name, ".sql") {
			return nil, fmt.Errorf("迁移文件名应形如 0001_xxx.sql: %s", name)
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("迁移文件名的编号不对: %s", name)
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: version, name: name, sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("迁移编号必须从 1 连续递增，%s 处断开", m.name)
		}
	}
	return out, nil
}

// LatestVersion 返回内嵌迁移的最高编号。
func LatestVersion() (int, error) {
	ms, err := loadMigrations()
	if err != nil {
		return 0, err
	}
	return len(ms), nil
}

// Migrate 把数据库升级到最新结构。每个迁移在自己的事务里执行，
// 进度记在 PRAGMA user_version 里，中途失败不会留下半截结构。不是这个平台的库（Identify）不升级，回答包着
// ErrForeignDatabase 的错误。
func Migrate(ctx context.Context, conn *sql.DB) error {
	return MigrateTo(ctx, conn, 0)
}

// MigrateTo 把数据库升级到结构版本 version（0 表示最新）。只往上升；库已经比 version 新时什么都不做。
// 升级测试用它先建出旧结构的库、放进数据，再用 Migrate 升到最新。
func MigrateTo(ctx context.Context, conn *sql.DB, version int) error {
	ms, err := loadMigrations()
	if err != nil {
		return err
	}
	// 不是这个平台的库（应用标识不对、结构版本不是正数、那个版本该有的表不全）不升级，什么都不改（见 identity.go）。
	current, err := Identify(ctx, conn)
	if err != nil {
		return err
	}
	if current > len(ms) {
		return fmt.Errorf("数据库结构版本 %d 比程序认识的 %d 新，请升级程序", current, len(ms))
	}
	switch {
	case version <= 0:
		version = len(ms)
	case version > len(ms):
		return fmt.Errorf("程序只认识到结构版本 %d，升不到 %d", len(ms), version)
	}
	if current >= version {
		return nil
	}
	for _, m := range ms[current:version] {
		err := Tx(ctx, conn, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, m.sql); err != nil {
				return err
			}
			// PRAGMA 不接受参数绑定；version 是我们自己解析出的整数。
			_, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(m.version))
			return err
		})
		if err != nil {
			return fmt.Errorf("执行迁移 %s: %w", m.name, err)
		}
	}
	return nil
}

// Tx 在一个写事务里运行 fn：fn 返回 nil 则提交，返回错误或 panic 则回滚。
func Tx(ctx context.Context, conn *sql.DB, fn func(tx *sql.Tx) error) (err error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				err = errors.Join(err, rbErr)
			}
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadTx 在一个只读事务里运行 fn：事务里的各次查询看到的是同一个快照（WAL 下读不阻塞写，也不拿写锁），
// 适合一个回答要分好几次查询拼出来的场合，免得中途有人写入、拼出一份前后对不上的结果。fn 的错误原样返回。
func ReadTx(ctx context.Context, conn *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// Querier 是 *sql.DB 和 *sql.Tx 的公共部分，方便同一段查询既能单独跑也能放进事务。
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Backup 把数据库在线备份成 dest 处的一个独立文件（包含还没合并进主文件的 WAL 数据）。
func Backup(ctx context.Context, conn *sql.DB, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("目标文件已存在: %s", dest)
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	_, err := conn.ExecContext(ctx, "VACUUM INTO ?", dest)
	return err
}
