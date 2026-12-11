// Package dbtest 给各包的测试提供一个建在临时目录里、已迁移到最新结构的数据库。
package dbtest

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"arris/internal/db"
)

// New 返回一个全新的、已迁移到最新结构的数据库，测试结束时自动关闭并随临时目录一起删除。
//
// 迁移在每个测试进程里只从头跑一次（b125）：第一次调用时在一个临时目录里建库、迁移到最新、把 WAL 并进库文件后关掉，留下库文件的
// 字节当模板；之后每次把这些字节原样写成这个测试临时目录里的 arris.db 再打开。纯 Go 的 SQLite 在竞态检测下慢十几倍，每个测试都把
// 四十多个迁移从头跑一遍是测试时间的大头。写出来的库和从头迁移的是同一份内容（结构、user_version、应用标识、迁移写进去的行、
// 自增计数都在库文件里），只有迁移时写入"当前时刻"的列是模板建成的时刻、不是这个测试开始的时刻（列在 dbtest_test.go 的
// migrationClockWrites 里，现在只有内置角色的 roles.created_at，没有代码读它）。打开后照常调 db.Migrate：库已是最新，它只核对
// 应用标识和结构版本，什么都不改。
// 迁移本身的测试不走这里（internal/db 的升级测试自己从头迁移；要旧结构的库用 NewAt）。
func New(t testing.TB) *sql.DB {
	t.Helper()
	data, err := templateBytes()
	if err != nil {
		t.Fatalf("准备测试数据库模板: %v", err)
	}
	path := filepath.Join(t.TempDir(), "arris.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("写测试数据库: %v", err)
	}
	return openAndMigrate(t, path, 0)
}

// NewAt 返回一个从头迁移到结构版本 version 的库（0 表示最新，同样从头迁移，不用模板）：升级测试用它建出旧结构的库，放进数据后再
// db.Migrate。
func NewAt(t testing.TB, version int) *sql.DB {
	t.Helper()
	return openAndMigrate(t, filepath.Join(t.TempDir(), "arris.db"), version)
}

func openAndMigrate(t testing.TB, path string, version int) *sql.DB {
	t.Helper()
	conn, err := db.Open(path)
	if err != nil {
		t.Fatalf("打开测试数据库: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.MigrateTo(context.Background(), conn, version); err != nil {
		t.Fatalf("迁移测试数据库: %v", err)
	}
	return conn
}

// template 是这个测试进程里迁移到最新结构的库文件的字节（只读，第一次用时建）。migrateStart、migrateEnd 是迁移开始、结束的
// 时刻：迁移里写"当前时刻"的列（见 dbtest_test.go 的 migrationClockWrites）在模板里落在这两个时刻之间。
var template struct {
	once                     sync.Once
	data                     []byte
	err                      error
	migrateStart, migrateEnd time.Time
}

func templateBytes() ([]byte, error) {
	template.once.Do(func() { template.data, template.err = buildTemplate() })
	return template.data, template.err
}

// buildTemplate 在临时目录里从头迁移出一个库，把 WAL 全部并进库文件、关掉连接后读出库文件；临时目录随即删掉。
func buildTemplate() ([]byte, error) {
	dir, err := os.MkdirTemp("", "arris-dbtest-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "arris.db")
	conn, err := db.Open(path)
	if err != nil {
		return nil, err
	}
	template.migrateStart = time.Now()
	if err := db.Migrate(context.Background(), conn); err != nil {
		conn.Close()
		return nil, err
	}
	template.migrateEnd = time.Now()
	var busy, logFrames, checkpointed int
	if err := conn.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Close(); err != nil {
		return nil, err
	}
	if busy != 0 {
		return nil, fmt.Errorf("WAL 没有并完（busy=%d）", busy)
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() > 0 {
		return nil, fmt.Errorf("关掉之后 WAL 里还有 %d 字节", fi.Size())
	}
	return os.ReadFile(path)
}
