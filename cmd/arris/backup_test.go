package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arris/internal/db"
)

func TestBackup(t *testing.T) {
	e := newCLIEnv(t)
	// 数据库还不存在：报错，也不顺手建一个空库。
	e.run("", "backup").wantFail(t, exitError, "错误：数据库不存在："+filepath.Join(e.dir, "arris.db"))
	if _, err := os.Stat(filepath.Join(e.dir, "arris.db")); err == nil {
		t.Fatal("备份不该建数据库")
	}

	e.run("", "user", "create", "frank", "--role", "admin").wantOK(t)
	dest := filepath.Join(t.TempDir(), "sub", "备份.db")
	r := e.run("", "backup", dest).wantOK(t)
	if r.stdout != "已备份到 "+dest+"\n数据库备份不含服务器密钥（ARRIS_SECRET_KEY），需另行保存\n" {
		t.Fatalf("输出：%q", r.stdout)
	}
	conn, err := db.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	err = conn.QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'frank'`).Scan(&n)
	conn.Close()
	if err != nil || n != 1 {
		t.Fatalf("备份里的数据：%d %v", n, err)
	}
	// 目标已存在：不覆盖。
	e.run("", "backup", dest).wantFail(t, exitError, "目标文件已存在")

	// 不给目标：放到数据目录的 backups/ 下，文件名是北京时间（测试时钟是 UTC 05:30 = 北京 13:30）。
	r = e.run("", "backup").wantOK(t)
	auto := filepath.Join(e.dir, "backups", "arris-20261208-133000.db")
	if !strings.HasPrefix(r.stdout, "已备份到 "+auto+"\n") {
		t.Fatalf("输出：%q", r.stdout)
	}
	if _, err := os.Stat(auto); err != nil {
		t.Fatal(err)
	}

	// 密钥在数据目录的 secret.key 里时，提醒另外备份它。
	t.Setenv("ARRIS_SECRET_KEY", "")
	if err := os.WriteFile(filepath.Join(e.dir, "secret.key"), []byte(testSecretKey), 0o600); err != nil {
		t.Fatal(err)
	}
	r = e.run("", "backup", filepath.Join(t.TempDir(), "b2.db")).wantOK(t)
	if !strings.HasSuffix(r.stdout, "数据库备份不含 secret.key，需另行备份\n") {
		t.Fatalf("输出：%q", r.stdout)
	}
}
