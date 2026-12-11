package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// dirState 是目录里每个文件的名字、大小、修改时间和内容摘要，用来确认"什么都没有新建、改动"。
func dirState(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%s %d %d", e.Name(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			line += " " + hex.EncodeToString(sum[:])
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// walHeader 报告库文件头是不是标着 WAL 模式（第 18、19 字节是 2）：只有这样的库，只读打开才会去建 -wal、-shm。
func walHeader(t *testing.T, path string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return len(data) > 19 && data[18] == 2 && data[19] == 2
}

// closedDatabase 在 dir 下建一个迁移好、有一个成员的库，干净地关掉（SQLite 把 WAL 并进主文件、删掉 -wal 和 -shm）。
func closedDatabase(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "arris.db")
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("干净关闭后不该有 -wal：%v", err)
	}
	return path
}

// checkReadOnly 只读打开 path，读结构版本、做完整性检查、读一行数据、确认写不进去，然后关掉。
func checkReadOnly(t *testing.T, path string, wantMembers int) {
	t.Helper()
	ctx := context.Background()
	conn, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	latest, err := LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v, err := Version(ctx, conn); err != nil || v != latest {
		t.Fatalf("结构版本：%d %v", v, err)
	}
	if problems, err := CheckIntegrity(ctx, conn, 0); err != nil || len(problems) != 0 {
		t.Fatalf("完整性检查：%v %v", problems, err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM members`).Scan(&n); err != nil || n != wantMembers {
		t.Fatalf("成员：%d %v", n, err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('乙', 0, 0)`); err == nil {
		t.Fatal("只读打开不该写得进去")
	}
}

// 检查一个旁边没有 -wal 的库（干净关闭的库、在线备份出来的独立快照）：不新建、不改动目录里的任何文件——
// 不留下 -wal、-shm、-journal，主文件的内容和修改时间都不变。这两个库的文件头都标着 WAL 模式。
func TestOpenReadOnlyLeavesASnapshotUntouched(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "数据 目录")
	path := closedDatabase(t, dir)

	// 在线备份（VACUUM INTO）出来的独立快照，放在另一个目录里。
	live, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snapDir := t.TempDir()
	snap := filepath.Join(snapDir, ".partial-arris-20261208.db")
	if err := Backup(context.Background(), live, snap); err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}

	// 原样复制出来的库文件（文件头照旧标着 WAL 模式）。
	copied := filepath.Join(t.TempDir(), "copy.db")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !walHeader(t, path) || !walHeader(t, copied) {
		t.Fatal("干净关闭的库和它的副本，文件头应标着 WAL 模式（这个测试要的就是这种库）")
	}

	for _, p := range []string{path, snap, copied} {
		before := dirState(t, filepath.Dir(p))
		checkReadOnly(t, p, 1)
		checkReadOnly(t, p, 1) // 再来一次也一样
		if after := dirState(t, filepath.Dir(p)); after != before {
			t.Fatalf("检查改动了目录：\n之前：\n%s\n之后：\n%s", before, after)
		}
	}
}

// 服务正开着的库（旁边有 -wal、-shm）照常只读打开：读得到还在 WAL 里、没并进主文件的数据；服务照常写。
func TestOpenReadOnlySeesALiveDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "arris.db")
	live, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := Migrate(ctx, live); err != nil {
		t.Fatal(err)
	}
	if _, err := live.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err != nil {
			t.Fatalf("服务开着时应有 %s：%v", suffix, err)
		}
	}
	checkReadOnly(t, path, 1)
	if _, err := live.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('乙', 0, 0)`); err != nil {
		t.Fatalf("检查之后服务照常写：%v", err)
	}
	checkReadOnly(t, path, 2)
}

// 文件不存在：OpenReadOnly、OpenExisting 都不新建（连数据目录都不建），返回 ErrNoDatabase。
func TestOpenWithoutCreating(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{filepath.Join(dir, "arris.db"), filepath.Join(dir, "没有的目录", "arris.db")} {
		for name, open := range map[string]func(string) (*sql.DB, error){"OpenReadOnly": OpenReadOnly, "OpenExisting": OpenExisting} {
			conn, err := open(path)
			if !errors.Is(err, ErrNoDatabase) || !strings.Contains(err.Error(), path) {
				if conn != nil {
					conn.Close()
				}
				t.Fatalf("%s(%s)：%v", name, path, err)
			}
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("不该建任何文件：%v", entries)
	}
	// 是目录而不是文件。
	if _, err := OpenReadOnly(dir); err == nil || !strings.Contains(err.Error(), "不是普通文件") {
		t.Fatalf("目录：%v", err)
	}
}

// OpenExisting 打开已有的库，参数和 Open 一样（WAL、外键）。
func TestOpenExisting(t *testing.T) {
	path := closedDatabase(t, t.TempDir())
	conn, err := OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := context.Background()
	var mode string
	var fk int
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode：%s %v", mode, err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys：%d %v", fk, err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('乙', 0, 0)`); err != nil {
		t.Fatal(err)
	}
}

// 外键对不上、文件写坏了、截断了，都查得出来；查出来的问题不带数据本身。
func TestCheckIntegrityFindsDamage(t *testing.T) {
	ctx := context.Background()

	// 外键：绕过约束写进一条指向不存在账号的恢复码。
	path := filepath.Join(t.TempDir(), "arris.db")
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	c, err := conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA foreign_keys = OFF`,
		`INSERT INTO user_recovery_codes (user_id, code_hash) VALUES (999, 'x')`, `PRAGMA foreign_keys = ON`} {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	c.Close()
	conn.Close()
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	problems, err := CheckIntegrity(ctx, ro, 0)
	ro.Close()
	if err != nil || len(problems) != 1 || problems[0] != "外键检查：表 user_recovery_codes 第 1 行引用的 users 不存在" {
		t.Fatalf("外键：%q %v", problems, err)
	}

	// 写坏：文件头不是 SQLite 的。
	bad := filepath.Join(t.TempDir(), "arris.db")
	if err := os.WriteFile(bad, []byte(strings.Repeat("not a database ", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	ro, err = OpenReadOnly(bad)
	if err == nil {
		_, err = Version(ctx, ro)
		ro.Close()
	}
	if !IsCorrupt(err) {
		t.Fatalf("写坏的文件：%v", err)
	}

	// 截断：只剩前一半。
	big := filepath.Join(t.TempDir(), "arris.db")
	conn, err = Open(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES (?, 0, 0)`,
			fmt.Sprintf("成员 %03d %s", i, strings.Repeat("长", 40))); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	info, err := os.Stat(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	// 坏在哪里决定了是打开时（读库的结构）就报损坏，还是完整性检查才查出来：两种都算查出来了。
	problems = nil
	ro, err = OpenReadOnly(big)
	if err == nil {
		problems, err = CheckIntegrity(ctx, ro, 0)
		ro.Close()
	}
	if len(problems) == 0 && !IsCorrupt(err) {
		t.Fatalf("截断的文件：%q %v", problems, err)
	}
}

func TestIsCorrupt(t *testing.T) {
	if IsCorrupt(nil) || IsCorrupt(errors.New("x")) || IsCorrupt(codedErr(5)) {
		t.Fatal("别的错误不算")
	}
	// 主错误码和扩展错误码（SQLITE_CORRUPT_INDEX = 779）都认。
	if !IsCorrupt(codedErr(11)) || !IsCorrupt(codedErr(26)) || !IsCorrupt(fmt.Errorf("包了一层：%w", codedErr(779))) {
		t.Fatal("损坏、不是数据库应认出来")
	}
}

type codedErr int

func (c codedErr) Error() string { return fmt.Sprintf("sqlite %d", int(c)) }
func (c codedErr) Code() int     { return int(c) }
