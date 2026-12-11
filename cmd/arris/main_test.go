package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/iam"
)

const (
	testSecretKey   = "cli-test-secret-key-0123456789"
	goodNewPassword = "violet-harbor-lantern-82"
)

// cliEnv 是一个临时数据目录，环境变量指向它。
type cliEnv struct {
	t   *testing.T
	dir string
}

// newCLIEnv 设好环境变量：数据目录是临时目录，密钥固定；其余 ARRIS_* 清空，免得开发机上的设置混进来。
func newCLIEnv(t *testing.T) *cliEnv {
	t.Helper()
	dir := t.TempDir()
	clearArrisEnv(t)
	t.Setenv("ARRIS_DATA_DIR", dir)
	t.Setenv("ARRIS_SECRET_KEY", testSecretKey)
	return &cliEnv{t: t, dir: dir}
}

func clearArrisEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ARRIS_") {
			t.Setenv(name, "")
		}
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func cheapArgon2() iam.Option {
	return iam.WithArgon2Params(auth.Argon2Params{Time: 1, Memory: 1024, Threads: 1, SaltLen: 16, KeyLen: 32})
}

// run 跑一次命令行（低成本的密码哈希）。
func (e *cliEnv) run(stdin string, args ...string) result {
	e.t.Helper()
	var out, errOut bytes.Buffer
	a := &app{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut, iamOptions: []iam.Option{cheapArgon2()},
		now: func() time.Time { return time.Date(2026, 12, 8, 5, 30, 0, 0, time.UTC) }}
	code := a.run(context.Background(), args)
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func (r result) wantOK(t *testing.T) result {
	t.Helper()
	if r.code != exitOK {
		t.Fatalf("退出码 %d；stdout：%s；stderr：%s", r.code, r.stdout, r.stderr)
	}
	return r
}

// wantCode 断言退出码，以及 stdout、stderr 各含一段文字（空串不限）。
func (r result) wantCode(t *testing.T, code int, stdout, stderr string) result {
	t.Helper()
	if r.code != code || !strings.Contains(r.stdout, stdout) || !strings.Contains(r.stderr, stderr) {
		t.Fatalf("want 退出码 %d、stdout 含 %q、stderr 含 %q；得到 %d\nstdout：%s\nstderr：%s", code, stdout, stderr, r.code, r.stdout, r.stderr)
	}
	return r
}

func (r result) wantFail(t *testing.T, code int, stderr string) {
	t.Helper()
	if r.code != code || !strings.Contains(r.stderr, stderr) {
		t.Fatalf("want 退出码 %d、stderr 含 %q；得到 %d；stdout：%s；stderr：%s", code, stderr, r.code, r.stdout, r.stderr)
	}
}

// open 打开数据目录里的库。调用方用完要关掉，不然 Windows 上删不掉临时目录。
func (e *cliEnv) open() *sql.DB {
	e.t.Helper()
	conn, err := db.Open(filepath.Join(e.dir, "arris.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	return conn
}

func (e *cliEnv) count(query string, args ...any) int {
	e.t.Helper()
	conn := e.open()
	defer conn.Close()
	var n int
	if err := conn.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *cliEnv) exec(query string, args ...any) {
	e.t.Helper()
	conn := e.open()
	defer conn.Close()
	if _, err := conn.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// login 用 iam 直接登录，确认密码真的生效了。
func (e *cliEnv) login(username, password string) (*iam.LoginResult, error) {
	e.t.Helper()
	svc, conn, err := (&app{iamOptions: []iam.Option{cheapArgon2()}}).openIAM(context.Background(), false)
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close()
	return svc.Login(context.Background(), iam.LoginInput{Username: username, Password: password, Client: iam.Client{IP: "cli-test"}})
}

func TestVersionNeedsNoConfiguration(t *testing.T) {
	clearArrisEnv(t)
	// 安装脚本在写配置之前就跑 arris version：不能碰数据目录，也不能因为缺密钥失败。
	t.Setenv("ARRIS_SESSION_IDLE_MINUTES", "not-a-number")
	cwd := t.TempDir()
	t.Chdir(cwd)
	var out, errOut bytes.Buffer
	code := (&app{stdout: &out, stderr: &errOut}).run(context.Background(), []string{"version"})
	if code != exitOK || out.String() != "arris dev\n" || errOut.Len() != 0 {
		t.Fatalf("%d %q %q", code, out.String(), errOut.String())
	}
	if entries, _ := os.ReadDir(cwd); len(entries) != 0 {
		t.Fatalf("version 不该建任何文件：%v", entries)
	}
}

func TestUsage(t *testing.T) {
	e := newCLIEnv(t)
	e.run("").wantFail(t, exitUsage, "用法：arris")
	e.run("", "frobnicate").wantFail(t, exitUsage, "不认识的命令：frobnicate")
	e.run("", "user").wantFail(t, exitUsage, "用法：arris")
	e.run("", "user", "delete", "x").wantFail(t, exitUsage, "不认识的命令：user delete")
	e.run("", "user", "create").wantFail(t, exitUsage, "要一个用户名")
	e.run("", "user", "create", "a", "b").wantFail(t, exitUsage, "要一个用户名")
	e.run("", "user", "create", "alice", "--colour", "red").wantFail(t, exitUsage, "flag provided but not defined")
	e.run("", "user", "unlock").wantFail(t, exitUsage, "要一个用户名")
	e.run("", "backup", "a", "b").wantFail(t, exitUsage, "用法：arris")
	e.run("", "serve", "extra").wantFail(t, exitUsage, "用法：arris")
	if r := e.run("", "help").wantOK(t); !strings.Contains(r.stdout, "user reset-totp") {
		t.Fatalf("help：%s", r.stdout)
	}
	if r := e.run("", "user", "create", "--help").wantOK(t); !strings.Contains(r.stdout, "--password-stdin") {
		t.Fatalf("--help：%s", r.stdout)
	}
	// 用法不对时什么都没建。
	if _, err := os.Stat(filepath.Join(e.dir, "arris.db")); err == nil {
		t.Fatal("用法不对时不该建数据库")
	}
}

func TestParseArgsAllowsOptionsAnywhere(t *testing.T) {
	a := &app{stderr: &bytes.Buffer{}}
	for _, args := range [][]string{
		{"alice", "--role", "admin", "--member", "Frank"},
		{"--role", "admin", "alice", "--member", "Frank"},
		{"--role=admin", "--member=Frank", "alice"},
		{"-role", "admin", "alice", "-member", "Frank"},
	} {
		fs := a.newFlagSet("t")
		var roles stringList
		fs.Var(&roles, "role", "")
		member := fs.String("member", "", "")
		pos, err := parseArgs(fs, args)
		if err != nil || len(pos) != 1 || pos[0] != "alice" || roles.String() != "admin" || *member != "Frank" {
			t.Fatalf("%v：%v %v %v %q", args, pos, err, roles, *member)
		}
	}
	fs := a.newFlagSet("t")
	pos, err := parseArgs(fs, []string{"--", "--role", "x"})
	if err != nil || len(pos) != 2 || pos[0] != "--role" {
		t.Fatalf("-- 之后都是普通参数：%v %v", pos, err)
	}
}
