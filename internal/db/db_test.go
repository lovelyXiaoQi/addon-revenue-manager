package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// openMigrated 在 dir 下建一个已迁移到最新结构的库。
func openMigrated(t *testing.T, dir string) *sql.DB {
	t.Helper()
	conn, err := Open(filepath.Join(dir, "arris.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return conn
}

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	// 目录名带中文和空格，确认 DSN 的转义没问题。
	dir := filepath.Join(t.TempDir(), "数据 目录")
	conn := openMigrated(t, dir)
	ctx := context.Background()

	latest, err := LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != latest {
		t.Fatalf("user_version = %d, want %d", version, latest)
	}

	// 再跑一次不应报错，也不应重复插入默认角色。
	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var roles int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM roles").Scan(&roles); err != nil {
		t.Fatal(err)
	}
	if roles != 5 {
		t.Fatalf("默认角色数 = %d, want 5", roles)
	}

	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var fk int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatal("外键约束没有开启")
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	_, err := conn.Exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (999, 100, '2026-01-01', 0)`)
	if err == nil {
		t.Fatal("引用不存在的成员应该被外键拒绝")
	}
}

func TestTxRollsBackOnError(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	ctx := context.Background()
	boom := errors.New("boom")
	err := Tx(ctx, conn, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM members").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("回滚后成员数 = %d, want 0", n)
	}
}

func TestBackupProducesOpenableCopy(t *testing.T) {
	dir := t.TempDir()
	conn := openMigrated(t, dir)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "备份", "copy.db")
	if err := Backup(ctx, conn, dest); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if err := Backup(ctx, conn, dest); err == nil {
		t.Fatal("目标已存在时应拒绝覆盖")
	}
	copyConn, err := Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copyConn.Close()
	var name string
	if err := copyConn.QueryRowContext(ctx, "SELECT name FROM members").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "甲" {
		t.Fatalf("备份里的成员名 = %q", name)
	}
}
