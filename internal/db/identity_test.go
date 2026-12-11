package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 0008：库头写上应用标识；已有的数据、结构版本都照常升级。
func TestUpgradeFromVersion7AddsTheApplicationID(t *testing.T) {
	ctx := context.Background()
	conn := openAt(t, t.TempDir(), 7)
	if id, err := ApplicationIDOf(ctx, conn); err != nil || id != 0 {
		t.Fatalf("0007 的库没有应用标识：%d %v", id, err)
	}
	if _, err := conn.Exec(`INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if v, err := Identify(ctx, conn); err != nil || v != 7 {
		t.Fatalf("0007 的库按表核对：%d %v", v, err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	latest, _ := LatestVersion()
	if id, err := ApplicationIDOf(ctx, conn); err != nil || id != ApplicationID || userVersion(t, conn) != latest || latest < 8 {
		t.Fatalf("升级后：应用标识 %#x 版本 %d %v", id, userVersion(t, conn), err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM members`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("数据：%d %v", n, err)
	}
	// 新建的库直接带着应用标识。
	fresh := openAt(t, t.TempDir(), 0)
	if id, _ := ApplicationIDOf(ctx, fresh); id != ApplicationID {
		t.Fatalf("新建的库：%#x", id)
	}
}

// 不是这个平台的库：Identify 认得出来，Migrate 不升级、什么都不改。
func TestForeignDatabasesAreNotMigrated(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup []string
		want  string
	}{
		{"只有无关的表", []string{`CREATE TABLE notes (x TEXT)`, `PRAGMA user_version = 1`}, "结构版本 1 该有的表缺"},
		// 别的程序的库：结构版本也是 3，有同名的 members、users、payments，没有网易账号、作品、流水。
		{"有同名表的别的库", []string{`CREATE TABLE members (id INTEGER PRIMARY KEY)`, `CREATE TABLE users (id INTEGER PRIMARY KEY)`,
			`CREATE TABLE sessions (id TEXT)`, `CREATE TABLE payments (id INTEGER)`, `CREATE TABLE audit_log (id INTEGER)`,
			`CREATE TABLE items (id INTEGER)`, `PRAGMA user_version = 3`}, "结构版本 3 该有的表缺"},
		{"结构版本是负数", []string{`PRAGMA user_version = -1`}, "结构版本 -1 不是正数"},
		{"结构版本 0 却有表", []string{`CREATE TABLE notes (x TEXT)`}, "结构版本是 0，库里已有 1 张表"},
		{"别的应用标识", []string{`CREATE TABLE notes (x TEXT)`, `PRAGMA application_id = 7`, `PRAGMA user_version = 2`}, "应用标识是 0x7"},
		{"版本够新却没有应用标识", []string{`CREATE TABLE notes (x TEXT)`, `PRAGMA user_version = 8`}, "结构版本 8，库头没有应用标识"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "other.db")
			conn, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			for _, q := range c.setup {
				if _, err := conn.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			header := func() string {
				app, err := ApplicationIDOf(ctx, conn)
				if err != nil {
					t.Fatal(err)
				}
				v, err := Version(ctx, conn)
				if err != nil {
					t.Fatal(err)
				}
				return itoa(app) + "/" + itoa(int64(v))
			}
			before := header()
			if _, err := Identify(ctx, conn); !errors.Is(err, ErrForeignDatabase) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Identify：%v", err)
			}
			if err := Migrate(ctx, conn); !errors.Is(err, ErrForeignDatabase) {
				t.Fatalf("Migrate：%v", err)
			}
			var tables int
			if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'netease_accounts'`).Scan(&tables); err != nil || tables != 0 {
				t.Fatalf("不该建表：%d %v", tables, err)
			}
			if after := header(); after != before {
				t.Fatalf("库头被改动了：%s → %s", before, after)
			}
		})
	}
	// 空库（版本 0、一张表都没有）是新库：照常建。
	conn := openAt(t, t.TempDir(), 0)
	if v, err := Identify(ctx, conn); err != nil || v < 8 {
		t.Fatalf("%d %v", v, err)
	}
}

// 只读打开：符号链接、旁边有 -journal、-wal 的按在用的库打开（不当成不可变的快照）；别的才按独立快照。
func TestSnapshotOnlyForSettledFiles(t *testing.T) {
	dir := t.TempDir()
	path := closedDatabase(t, dir)
	check := func(p string, wantTarget string, wantSnapshot bool) {
		t.Helper()
		target, snapshot, err := snapshotPath(p)
		if err != nil || snapshot != wantSnapshot || filepath.Clean(target) != filepath.Clean(wantTarget) {
			t.Fatalf("%s：%s %v %v", p, target, snapshot, err)
		}
	}
	check(path, path, true)
	for _, suffix := range []string{"-journal", "-wal"} {
		if err := os.WriteFile(path+suffix, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		check(path, path, false)
		if err := os.Remove(path + suffix); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("建不了符号链接：%v", err)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	check(link, real, false)
	// 链接旁边的 -wal 不算数：找的是它指向的文件旁边的。
	if err := os.WriteFile(link+"-wal", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if wal, _, _, err := Sidecars(link); err != nil || !wal {
		t.Fatalf("Sidecars：%v %v", wal, err)
	}
	conn, err := OpenReadOnly(link)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if v, err := Identify(context.Background(), conn); err != nil || v < 8 {
		t.Fatalf("经链接读：%d %v", v, err)
	}
}
