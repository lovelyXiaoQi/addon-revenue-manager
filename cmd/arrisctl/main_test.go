package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const secret = "arris_pat_CLI-SECRET-abcdef0123456789"

// 各种出错路径的输出里搜不到令牌；令牌不能写在命令行参数里；非终端下 submit、cancel 没有 --yes 拒绝；login 存下的文件里
// 没有令牌明文（Windows 用 DPAPI）。
func TestNoTokenLeak(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/auth/token-info" && r.Header.Get("Authorization") == "Bearer "+secret:
			_, _ = w.Write([]byte(`{"id":1,"name":"笔记本","prefix":"arris_pa","effective_scopes":["uploads.read"],"username":"walter","display_name":"小明"}`))
		case r.URL.Path == "/api/submissions/9":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","detail":"` + r.Header.Get("Authorization") + `"}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"token","detail":"令牌认不出"}`))
		}
	}))
	defer ts.Close()
	var out, errb bytes.Buffer
	cred := t.TempDir()
	a := &app{stdin: strings.NewReader(secret + "\n"), stdout: &out, stderr: &errb, credDir: cred, taskDir: t.TempDir(),
		getenv:     func(k string) string { return map[string]string{"ARRIS_URL": ts.URL}[k] },
		isTerminal: func() bool { return false }, httpc: ts.Client()}
	run := func(args ...string) int { return a.run(context.Background(), args) }
	if code := run("login"); code != 0 {
		t.Fatalf("login：%d %s", code, errb.String())
	}
	raw, _ := os.ReadFile(filepath.Join(cred, "token.bin"))
	if bytes.Contains(raw, []byte("CLI-SECRET")) && runtime.GOOS == "windows" {
		t.Fatal("令牌明文存盘")
	}
	for _, args := range [][]string{{"whoami"}, {"status", "9"}, {"targets"}, {"submit", "9"}, {"cancel", "9"}, {"push", "--status", "tdeadbeefdeadbeef"},
		{"whoami", "--json"}, {"list", "--token", secret}, {"nonsense"}} {
		run(args...)
	}
	if code := run("submit", "9"); code != 2 || !strings.Contains(errb.String(), "--yes") {
		t.Fatalf("非终端的 submit：%d", code)
	}
	if code := run("list", "--token=x"); code != 2 {
		t.Fatal("命令行里的令牌没拒")
	}
	all := out.String() + errb.String()
	if strings.Contains(all, "CLI-SECRET") || !strings.Contains(all, "arris_pa…") {
		t.Fatalf("输出：\n%s", all)
	}
	if code := run("logout"); code != 0 {
		t.Fatal("logout")
	}
	a.getenv = func(string) string { return "" }
	if code := run("whoami"); code != 1 {
		t.Fatal("logout 之后还能用")
	}
}
