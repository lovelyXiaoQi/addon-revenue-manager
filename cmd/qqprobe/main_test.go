package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/qqbot"
)

const (
	testAppID  = "102000001"
	testSecret = "APP-SECRET-0123456789"
)

// fakeQQ 是假的 QQ 开放平台：/new 下是新域名，/old 下是旧域名。
type fakeQQ struct {
	mu       sync.Mutex
	oldToken string // 旧域名换凭证的回复；空时照常发凭证
	oldGate  int    // 旧域名取网关的 HTTP 状态码；0 时照常回答
	oldBody  string // 旧域名取网关失败时的正文；空时是 11244（凭证失效）
	calls    []string
}

func (f *fakeQQ) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch r.URL.Path {
	case "/new/app/getAppAccessToken", "/old/app/getAppAccessToken":
		var in map[string]string
		if json.Unmarshal(body, &in) != nil || in["appId"] != testAppID || in["clientSecret"] != testSecret {
			io.WriteString(w, `{"code":100016,"message":"invalid appid or secret `+testAppID+`"}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/old/") && f.oldToken != "" {
			io.WriteString(w, f.oldToken)
			return
		}
		exp := `"7200"`
		if strings.HasPrefix(r.URL.Path, "/old/") {
			exp = `7200`
		}
		fmt.Fprintf(w, `{"access_token":"TOKEN-SECRET-%s","expires_in":%s}`, r.URL.Path[1:4], exp)
	case "/new/gateway/bot", "/old/gateway/bot":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "QQBot TOKEN-SECRET-") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/old/") && f.oldGate != 0 {
			w.WriteHeader(f.oldGate)
			body := `{"code":11244,"message":"token not exist or expire"}`
			if f.oldBody != "" {
				body = f.oldBody
			}
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, `{"url":"wss://api.bot.qq.com/websocket/","shards":1,"session_start_limit":{"total":1000,"remaining":998,"reset_after":14400000,"max_concurrency":1}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type testRun struct {
	app            *app
	stdout, stderr *bytes.Buffer
	dir            string
	fake           *fakeQQ
	env            map[string]string
}

func newTestRun(t *testing.T) *testRun {
	t.Helper()
	f := &fakeQQ{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tr := &testRun{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, dir: filepath.Join(t.TempDir(), "data"), fake: f, env: map[string]string{}}
	tr.app = &app{
		stdout: tr.stdout, stderr: tr.stderr, stdin: strings.NewReader(""), // 没人确认：不建长连接
		getenv: func(k string) string { return tr.env[k] },
		now:    func() time.Time { return time.Date(2026, 12, 8, 7, 30, 0, 0, time.UTC) },
		endpoints: []endpoint{
			{"新域名", srv.URL + "/new/app/getAppAccessToken", srv.URL + "/new"},
			{"旧域名", srv.URL + "/old/app/getAppAccessToken", srv.URL + "/old"},
		},
		newClient: func(appID, secret string) *qqbot.Client {
			c := qqbot.New(appID, secret)
			c.HTTP = srv.Client()
			return c
		},
	}
	return tr
}

func (tr *testRun) run(t *testing.T, ctx context.Context, args ...string) int {
	t.Helper()
	return tr.app.run(ctx, append(args, "--data", tr.dir))
}

func (tr *testRun) writeConfig(t *testing.T, content string) {
	t.Helper()
	if err := os.MkdirAll(tr.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.dir, configFileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (tr *testRun) report(t *testing.T) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(tr.dir, "qqprobe-*.txt"))
	if len(list) != 1 || !strings.HasPrefix(filepath.Base(list[0]), "qqprobe-20261208-153000-") {
		t.Fatalf("报告文件：%v", list)
	}
	data, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertNoSecrets(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{testSecret, testAppID, "TOKEN-SECRET"} {
		if strings.Contains(text, s) {
			t.Errorf("出现了 %q：\n%s", s, text)
		}
	}
}

func TestHelp(t *testing.T) {
	tr := newTestRun(t)
	if code := tr.app.run(context.Background(), []string{"--help"}); code != exitOK {
		t.Fatal(code)
	}
	for _, want := range []string{"qqbot.json", `"app_id"`, `"app_secret"`, envAppSecret, "--config"} {
		if !strings.Contains(tr.stdout.String(), want) {
			t.Errorf("帮助里缺 %s", want)
		}
	}
}

func TestBadInput(t *testing.T) {
	cases := []struct {
		config string // 空：不写文件
		args   []string
		want   string
	}{
		{"", []string{"--secret", testSecret}, "不能写在命令行参数里"},
		{"", []string{"--app-secret=" + testSecret}, "不能写在命令行参数里"},
		{"", []string{"-Token", "x"}, "不能写在命令行参数里"},
		{"", nil, "文件不存在"},
		{"not json " + testSecret, nil, "不是 JSON"},
		{`{"app_id":"abc","app_secret":"` + testSecret + `"}`, nil, "app_id 应该是一串数字"},
		{`{"app_id":"102000001"}`, nil, "app_secret 是空的"},
		{`{"app_id":1}`, []string{"--nope"}, "参数不对"},
	}
	for _, tc := range cases {
		tr := newTestRun(t)
		if tc.config != "" {
			tr.writeConfig(t, tc.config)
		}
		if code := tr.run(t, context.Background(), tc.args...); code != exitUsage {
			t.Errorf("%v：退出码 %d", tc.args, code)
		}
		if msg := tr.stderr.String(); !strings.Contains(msg, tc.want) || strings.Contains(msg, testSecret) {
			t.Errorf("%v：%s", tc.args, msg)
		}
		if list, _ := filepath.Glob(filepath.Join(tr.dir, "qqprobe-*.txt")); len(list) != 0 || len(tr.fake.calls) != 0 {
			t.Errorf("%v：不该发请求、写报告", tc.args)
		}
	}
}

func TestReport(t *testing.T) {
	tr := newTestRun(t)
	tr.fake.oldGate, tr.fake.oldBody = http.StatusBadGateway, `{"message":"bad gateway"}`           // 不是停止类的失败：照常往下走
	tr.writeConfig(t, string(rune(0xFEFF))+`{"app_id": 102000001, "app_secret": "`+testSecret+`"}`) // 带 BOM、app_id 写成数字
	if code := tr.run(t, context.Background()); code != exitIncomplete {                            // 没人确认：报告存了，但没测完
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	text := tr.report(t)
	for _, want := range []string{
		"QQ 机器人协议探测报告", "生成时间：2026-12-08 15:30:00（北京时间）", "本报告不含 AppID、AppSecret、调用凭证",
		"| 1 | 换凭证（新域名 （其他主机）） | P01 | 成功 |", "expires_in=7200 秒（JSON 字符串）", "expires_in=7200 秒（JSON 数字）",
		"url=wss://api.bot.qq.com/websocket/；shards=1；会话剩余 998/1000，4.0 小时后重置；max_concurrency=1",
		"| 4 | 取网关 GET /gateway/bot（旧域名 （其他主机）） | P01 P03 | 失败 | 502 |  | other |",
		"、与本包现有假设不符的地方\n- （没有）", "、没测的\n", "- 长连接和群里的各项：没有确认", "| 确认 |  | 未确认 |",
		"| 开始 | 0 秒 | 998 | 0 | 0 | 0 |", "脱敏复查：替换 0 处",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	out := tr.stdout.String() + tr.stderr.String()
	if !strings.Contains(out, text) || !strings.Contains(tr.stderr.String(), "[4/20] 取网关 GET /gateway/bot（旧域名") {
		t.Errorf("终端输出：\n%s", out)
	}
	assertNoSecrets(t, text)
	assertNoSecrets(t, out)
}

func TestReportMismatchesAndEnvCredentials(t *testing.T) {
	tr := newTestRun(t)
	tr.env = map[string]string{envAppID: testAppID, envAppSecret: testSecret} // 不用配置文件
	tr.fake.oldToken = `{"code":123456,"message":"x"}`
	if code := tr.run(t, context.Background()); code != exitIncomplete {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	text := tr.report(t)
	for _, want := range []string{"| 3 | 换凭证（旧域名", "| 失败 | 200 | 123456 | other |", "| 4 | 取网关 GET /gateway/bot（旧域名", "跳过（没换到凭证）",
		"- 错误码 123456 不在本包的分类表里"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, text)
}

func TestCanceledStillWritesReport(t *testing.T) {
	tr := newTestRun(t)
	tr.writeConfig(t, `{"app_id":"102000001","app_secret":"`+testSecret+`"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := tr.run(t, ctx); code != exitIncomplete {
		t.Fatal(code)
	}
	if text := tr.report(t); strings.Count(text, "已中止") != 4 {
		t.Errorf("%s", text)
	}
}

func TestIsSecretFlag(t *testing.T) {
	for arg, want := range map[string]bool{
		"--secret": true, "-app_secret=x": true, "--ClientSecret": true, "--access-token": true,
		"--config": false, "--data=x": false, "secret": false,
	} {
		if got := isSecretFlag(arg); got != want {
			t.Errorf("%s：%v", arg, got)
		}
	}
}

// 同一个机器人同时只许一个探测：锁被占着时不发请求、退出码 2；进程已经不在的旧锁接管。
func TestLockFile(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	release, _, err := acquireLock(dir, testAppID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, holder, err := acquireLock(dir, testAppID, now); !errors.Is(err, errLocked) || holder.PID != os.Getpid() {
		t.Fatalf("应拿不到：%v %+v", err, holder)
	}
	if _, _, err := acquireLock(dir, "999", now); err != nil { // 别的机器人不受影响
		t.Fatal(err)
	}
	data, _ := os.ReadFile(lockPath(dir, testAppID))
	if strings.Contains(string(data), testAppID) || strings.Contains(lockPath(dir, testAppID), testAppID) {
		t.Error("锁文件里不该有 AppID")
	}
	release()
	if _, err := os.Stat(lockPath(dir, testAppID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("释放之后锁还在")
	}
	// 异常退出留下的：记录的进程不在了，接管
	raw, _ := json.Marshal(lockInfo{PID: 0x7ffffff0, Started: now})
	_ = os.WriteFile(lockPath(dir, testAppID), raw, 0o600)
	release, _, err = acquireLock(dir, testAppID, now)
	if err != nil {
		t.Fatalf("进程不在了应接管旧锁：%v", err)
	}
	release()
	// 记录的进程还在：放了多久都不算陈旧
	raw, _ = json.Marshal(lockInfo{PID: os.Getpid(), Started: now.Add(-13 * time.Hour), Nonce: "x"})
	_ = os.WriteFile(lockPath(dir, testAppID), raw, 0o600)
	if _, _, err := acquireLock(dir, testAppID, now); !errors.Is(err, errLocked) {
		t.Fatalf("进程还在，13 小时前的锁也不该被接管：%v", err)
	}
	_ = os.Remove(lockPath(dir, testAppID))
	// 释放时锁已经换成别人的：不删
	release, _, err = acquireLock(dir, testAppID, now)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(lockInfo{PID: os.Getpid(), Started: now, Nonce: "someone-else"})
	_ = os.WriteFile(lockPath(dir, testAppID), other, 0o600)
	release()
	if data, err := os.ReadFile(lockPath(dir, testAppID)); err != nil || string(data) != string(other) {
		t.Fatalf("删掉了别人的锁：%v", err)
	}
	_ = os.Remove(lockPath(dir, testAppID))
	// 不同的数据目录各拿各的
	r1, _, err1 := acquireLock(filepath.Join(dir, "a"), testAppID, now)
	r2, _, err2 := acquireLock(filepath.Join(dir, "b"), testAppID, now)
	if err1 != nil || err2 != nil {
		t.Fatalf("不同的数据目录应各自拿到：%v %v", err1, err2)
	}
	r1()
	r2()
	// 锁被占着时运行探测
	tr := newTestRun(t)
	tr.env = map[string]string{envAppID: testAppID, envAppSecret: testSecret}
	hold, _, err := acquireLock(tr.dir, testAppID, now)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	if code := tr.run(t, context.Background()); code != exitUsage || !strings.Contains(tr.stderr.String(), "另一个探测正在运行") || len(tr.fake.calls) != 0 {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
}

// 报告文件独占创建：同一秒两次运行不会互相覆盖。
func TestReportFilesDoNotOverwrite(t *testing.T) {
	tr := newTestRun(t)
	tr.env = map[string]string{envAppID: testAppID, envAppSecret: testSecret}
	for range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		tr.run(t, ctx)
	}
	if list, _ := filepath.Glob(filepath.Join(tr.dir, "qqprobe-20261208-153000-*.txt")); len(list) != 2 {
		t.Fatalf("%v", list)
	}
}
