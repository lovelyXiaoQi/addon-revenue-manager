package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// 只读检查一个库文件（arris db-check、打开已有的库之前的核对），以及服务"只打开已有的库、不新建"（arris serve）。

// ErrNoDatabase 表示库文件不存在（OpenReadOnly、OpenExisting 不会新建它）。
var ErrNoDatabase = errors.New("数据库不存在")

// OpenReadOnly 只读打开 path 处已有的库：文件不存在时返回包着 ErrNoDatabase 的错误，不新建；不写库文件和 -wal。
//
// 难点在 WAL：库头标着 WAL 模式时，SQLite 的只读连接（mode=ro）也会在库旁边建 -wal、-shm（读要用它们），关闭时又因为
// 只读做不了检查点而不删，于是检查一个独立快照（备份）会在它旁边留下两个文件。所以分两种打开：
//
//   - 独立快照：path 本身不是符号链接，旁边没有 -wal、也没有 -journal。库文件本身就是全部已提交的数据（干净关闭时
//     SQLite 把 WAL 并进主文件后删掉它），用 immutable 打开——SQLite 只读主文件，不建 -wal、-shm、-journal，也不加锁。
//   - 在用的库：别的情况一律照常只读打开（mode=ro）。旁边有 -wal 的可能有还没并进主文件的数据（服务正开着它，或者上次
//     没干净关闭），读得到 WAL 里的数据；旁边有 -journal 的可能是没写完的事务（主文件要先回滚才可信），交给 SQLite 照
//     规矩处理（只读连接回滚不了时读会出错）；符号链接按它指向的文件打开，-wal、-journal 也在那个文件旁边找。只读连接
//     不写主文件和 -wal，也不删 -wal、-shm；-shm 不在时 SQLite 可能新建它，已有的 -shm 内容可能变化（读标记）。
//
// 拿不准的不按独立快照打开：把可能还在变、或者等着恢复的主文件当成不可变的读，读到的可能是半截的数据。db-check 对后两种
// 情况另有更严的规矩（见 cmd/arris 的 dbcheck.go）。
func OpenReadOnly(path string) (*sql.DB, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w：%s", ErrNoDatabase, path)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s 不是普通文件", path)
	}
	target, snapshot, err := snapshotPath(path)
	if err != nil {
		return nil, err
	}
	params := []string{"mode=ro"}
	if snapshot {
		params = append(params, "immutable=1")
	}
	params = append(params, "_pragma=busy_timeout(5000)", "_pragma=query_only(1)")
	conn, err := sql.Open("sqlite", "file:"+escapePath(target)+"?"+strings.Join(params, "&"))
	if err != nil {
		return nil, err
	}
	// 一个连接就够；也免得连接池在检查的过程中又开新的连接。
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("打开数据库 %s: %w", path, err)
	}
	return conn, nil
}

// snapshotPath 决定 path 怎么只读打开（见 OpenReadOnly）：返回要打开的文件（符号链接换成它指向的文件）和能不能按独立
// 快照打开。
func snapshotPath(path string) (string, bool, error) {
	link, err := os.Lstat(path)
	if err != nil {
		return "", false, err
	}
	target := path
	if link.Mode()&fs.ModeSymlink != 0 {
		if target, err = filepath.EvalSymlinks(path); err != nil {
			return "", false, err
		}
	}
	snapshot := target == path
	for _, suffix := range []string{"-wal", "-journal"} {
		switch _, err := os.Lstat(target + suffix); {
		case err == nil:
			snapshot = false
		case !errors.Is(err, fs.ErrNotExist):
			return "", false, err
		}
	}
	return target, snapshot, nil
}

// Sidecars 报告库文件 path 旁边的 -wal、-shm、-journal 在不在（符号链接不跟随：查的是 path 所在目录）。
func Sidecars(path string) (wal, shm, journal bool, err error) {
	exists := func(name string) (bool, error) {
		_, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	if wal, err = exists(path + "-wal"); err != nil {
		return
	}
	if shm, err = exists(path + "-shm"); err != nil {
		return
	}
	journal, err = exists(path + "-journal")
	return
}

// OpenExisting 同 Open（读写、WAL、外键……），只是库文件必须已经存在：不存在时返回包着 ErrNoDatabase 的错误，
// 不新建文件，也不建数据目录（serve 不能在没有库的时候自己建一个空库启动）。
func OpenExisting(path string) (*sql.DB, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w：%s", ErrNoDatabase, path)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s 不是普通文件", path)
	}
	// mode=rw：读写但不建文件，查完之后到打开之间文件被删掉了也不会悄悄新建一个。
	conn, err := sql.Open("sqlite", dsn(path)+"&mode=rw")
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(4)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("打开数据库 %s: %w", path, err)
	}
	return conn, nil
}

// Version 返回库的结构版本（PRAGMA user_version，迁移的进度）。0 是还没有迁移过的空库。
func Version(ctx context.Context, q Querier) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

// CheckIntegrity 做完整性检查（PRAGMA integrity_check）和外键检查（PRAGMA foreign_key_check），返回发现的问题
// （各最多 limit 条，limit ≤ 0 时取 10）；都通过时返回空。库文件坏得读不下去时返回错误（IsCorrupt 认得出来）。
func CheckIntegrity(ctx context.Context, q Querier, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 10
	}
	var problems []string
	rows, err := q.QueryContext(ctx, fmt.Sprintf("PRAGMA integrity_check(%d)", limit))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			return nil, err
		}
		if line != "ok" {
			problems = append(problems, "完整性检查："+line)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return nil, err
		}
		n++
		if n > limit {
			continue
		}
		row := "（没有 rowid）"
		if rowid.Valid {
			row = fmt.Sprintf("第 %d 行", rowid.Int64)
		}
		problems = append(problems, fmt.Sprintf("外键检查：表 %s %s引用的 %s 不存在", table, row, parent))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if n > limit {
		problems = append(problems, fmt.Sprintf("外键检查：另有 %d 处", n-limit))
	}
	return problems, nil
}

// IsCorrupt 报告 err 是不是"库文件坏了"：SQLite 的 SQLITE_CORRUPT（数据损坏）或 SQLITE_NOTADB（不是数据库文件）。
func IsCorrupt(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	// 驱动开着扩展错误码：低 8 位是主错误码。
	switch coded.Code() & 0xff {
	case sqliteCorrupt, sqliteNotADB:
		return true
	}
	return false
}

// SQLite 的主错误码（https://www.sqlite.org/rescode.html）。
const (
	sqliteBusy    = 5
	sqliteLocked  = 6
	sqliteCorrupt = 11
	sqliteNotADB  = 26
)

// escapePath 把路径写成 SQLite URI 文件名（同 dsn）。
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
}
