package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// 库只能由 init 和 user create 新建：别的要用库的命令在库不存在时回答"数据库不存在：路径"、退出码 1，数据目录里什么文件都
// 不留下（不建库、不建 -wal/-shm、不生成密钥文件、不建 backups/）；库是个空文件（结构版本 0）时同样拒绝，文件原样不动。
func TestCommandsDoNotCreateTheDatabase(t *testing.T) {
	e := newCLIEnv(t)
	dbPath := filepath.Join(e.dir, "arris.db")
	commands := [][]string{
		{"user", "list"},
		{"user", "reset-password", "frank"},
		{"user", "reset-totp", "frank"},
		{"user", "unlock", "frank"},
		{"backup"},
		{"backup", filepath.Join(e.dir, "copy.db")},
		{"reset-encrypted"},
		{"reset-encrypted", "--yes"},
		{"serve"},
	}
	entries := func() []string {
		list, err := os.ReadDir(e.dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, d := range list {
			names = append(names, d.Name())
		}
		return names
	}
	for _, args := range commands {
		e.run("", args...).wantFail(t, exitError, "错误：数据库不存在："+dbPath)
		if got := entries(); len(got) != 0 {
			t.Fatalf("%v 不该留下任何文件：%v", args, got)
		}
	}
	// 空文件（结构版本 0）：拒绝，文件原样，旁边不多出东西。
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range commands[:4] {
		e.run("", args...).wantFail(t, exitError, "结构版本是 0")
	}
	e.run("", "reset-encrypted").wantFail(t, exitError, "结构版本是 0")
	if info, err := os.Stat(dbPath); err != nil || info.Size() != 0 || !slices.Equal(entries(), []string{"arris.db"}) {
		t.Fatalf("空文件应原样不动：%v %v %v", info, err, entries())
	}
	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}

	// init、user create 可以新建。
	e.run("", "init").wantOK(t)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal("init 应建库")
	}
	other := newCLIEnv(t)
	other.run("", "user", "create", "frank", "--role", "admin").wantOK(t)
	if _, err := os.Stat(filepath.Join(other.dir, "arris.db")); err != nil {
		t.Fatal("user create 应建库")
	}
	other.run("", "user", "list").wantOK(t)
}
