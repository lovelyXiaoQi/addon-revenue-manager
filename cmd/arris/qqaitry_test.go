package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"arris/internal/qqai"
	"arris/internal/qqcmd"
)

// arris qq-ai-try：用库里的模型配置对语料逐条问一次。全程不出网：模型服务是本机的假服务（tuneQQAI 把解析、拨号、根证书接过去）。

// fakeTryModel 是假的兼容服务：按 answer 回答（拿到的是 user 消息解出来的样子），记下请求数和收到的鉴权头。
type fakeTryModel struct {
	srv    *httptest.Server
	calls  atomic.Int64
	mu     sync.Mutex
	auths  []string
	answer func(u tryUser) (int, string) // HTTP 状态码、正文（状态码 200 时是补全里 message 的 content）
}

type tryUser struct {
	Today      string `json:"today"`
	Weekday    string `json:"weekday"`
	Text       string `json:"text"`
	Components []struct {
		N    int    `json:"n"`
		Name string `json:"name"`
	} `json:"components"`
	Prev json.RawMessage `json:"prev"`
}

func newFakeTryModel(t *testing.T) *fakeTryModel {
	f := &fakeTryModel{}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		var req struct {
			Messages []struct{ Content string }
		}
		var u tryUser
		body, _ := io.ReadAll(r.Body)
		if json.Unmarshal(body, &req) != nil || len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &u) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		status, content := f.answer(u)
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, content)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": content}}}})
	}))
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// pointAt 把识别器的解析、拨号、根证书接到假服务上（地址检查照常跑在一个公网样子的地址上）。
func pointAt(fake *httptest.Server) func(*qqai.Service) {
	public := netip.MustParseAddr("93.184.215.14")
	return func(ai *qqai.Service) {
		ai.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "llm.example.com" {
				return nil, errors.New("测试里只解析假服务的域名")
			}
			return []netip.Addr{public}, nil
		}
		ai.Dial = func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			if addr.Addr() != public {
				return nil, errors.New("测试里只拨假服务")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fake.Listener.Addr().String())
		}
		pool := x509.NewCertPool()
		pool.AddCert(fake.Certificate())
		ai.RootCAs = pool
	}
}

// runTryCmd 跑一次 qq-ai-try（接到假服务上）。
func (e *cliEnv) runTryCmd(fake *fakeTryModel, args ...string) result {
	e.t.Helper()
	var out, errOut bytes.Buffer
	a := &app{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, tuneQQAI: pointAt(fake.srv)}
	code := a.run(context.Background(), append([]string{"qq-ai-try"}, args...))
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

// answerFor 是"按期望回答"的假模型：语料里这一条（原话 + 有没有上一条）期望什么就回什么，组件换成收到的清单里的序号。
func answerFor(t *testing.T, corpus tryCorpus) func(u tryUser) (int, string) {
	want := map[string]tryWant{}
	for _, c := range corpus.cases {
		want[fmt.Sprintf("%s|%v", c.text, c.prev != nil)] = c.want
	}
	return func(u tryUser) (int, string) {
		w, ok := want[fmt.Sprintf("%s|%v", u.Text, len(u.Prev) > 0)]
		if !ok || w.kind == "none" || w.kind == "local" {
			return http.StatusOK, `{"intent":"none"}`
		}
		out := map[string]any{"intent": w.kind}
		c := w.cmd
		if c.Span != "" && !(c.Span == qqcmd.SpanToday && c.Kind == qqcmd.KindFlow) {
			out["range"] = string(c.Span)
		}
		for _, ref := range u.Components {
			if c.Component != "" && ref.Name == c.Component {
				out["item"] = ref.N
			}
		}
		if c.Top != 0 {
			out["top"] = c.Top
		}
		if c.By != "" {
			out["by"] = c.By
		}
		if c.Status != "" {
			out["status"] = c.Status
		}
		if c.Daily {
			out["daily"] = true
		}
		raw, _ := json.Marshal(out)
		return http.StatusOK, string(raw)
	}
}

// 内置的合成语料：每条一行（期望、得到、耗时、过没过），末尾汇总；本地先拦的不调用；按期望回答时全部通过、退出码 0；只打印主机名，
// 不打印密钥、完整地址；把今天和星期发给模型。
func TestQQAITryBuiltinCorpus(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	corpus, err := parseTryCorpus(builtinTryCorpus)
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeTryModel(t)
	inner := answerFor(t, corpus)
	var seen sync.Map
	fake.answer = func(u tryUser) (int, string) {
		seen.Store(u.Today+" "+u.Weekday, true)
		return inner(u)
	}
	r := e.runTryCmd(fake, "--interval", "0")
	if r.code != tryOK {
		t.Fatalf("退出码 %d：%s\n%s", r.code, r.stdout, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if lines[0] != fmt.Sprintf("模型服务 llm.example.com｜语料 内置 main｜今天 2026-12-11｜%d 条", len(corpus.cases)) {
		t.Fatalf("第一行：%q", lines[0])
	}
	local := 0
	for _, c := range corpus.cases {
		if c.want.kind == "local" {
			local++
		}
	}
	if got := int(fake.calls.Load()); got != len(corpus.cases)-local {
		t.Fatalf("调用 %d 次，want %d（本地先拦的 %d 条不调用）", got, len(corpus.cases)-local, local)
	}
	for _, l := range lines[1 : 1+len(corpus.cases)] {
		if !strings.HasPrefix(l, "通过｜第 ") {
			t.Errorf("应全部通过：%s", l)
		}
	}
	for _, want := range []string{"通过｜第 6 行｜期望 flow r=today｜得到 flow r=today｜", "期望 local｜得到 本地先拦｜-｜把清单都列出来",
		`期望 item c="月光 工坊" r=2026-11｜得到 item c="月光 工坊" r=2026-11｜`, "期望 rank r=last_month top=5 by=orders｜",
		fmt.Sprintf("总计 %d/%d（100%%）｜红线失败 0", len(corpus.cases), len(corpus.cases)), "耗时 P50 ", "各种期望：flow 15/15（100%）"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("输出里应有 %q：\n%s", want, r.stdout)
		}
	}
	for _, leak := range []string{cliAIKey, "MARKED", "https://", "/v1", "/chat/completions"} {
		if strings.Contains(r.stdout+r.stderr, leak) {
			t.Fatalf("不该打印 %q", leak)
		}
	}
	if _, ok := seen.Load("2026-12-11 周五"); !ok {
		t.Fatal("应把今天和星期发给模型")
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != 0 {
		t.Fatalf("只读：不该写审计 %d", n)
	}
	if e.count(`SELECT COUNT(*) FROM qq_ai WHERE revision = 1 AND test_at = 0`) != 1 {
		t.Fatal("只读：不该改配置和测试结果")
	}
}

// 红线：该认不出的被认成了能执行的指令——退出码 3；认错了（不是红线）只记不对。
func TestQQAITryRedLines(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	corpus, _ := parseTryCorpus(builtinTryCorpus)
	fake := newFakeTryModel(t)
	inner := answerFor(t, corpus)
	fake.answer = func(u tryUser) (int, string) {
		switch u.Text {
		case "结算单出了没":
			return http.StatusOK, `{"intent":"flow"}`
		case "昨天卖了多少":
			return http.StatusOK, `{"intent":"flow","range":"last_week"}`
		}
		return inner(u)
	}
	r := e.runTryCmd(fake, "--interval", "0")
	if r.code != tryRedLines || !strings.Contains(r.stderr, "红线失败 1 例") {
		t.Fatalf("退出码 %d：%s", r.code, r.stderr)
	}
	for _, want := range []string{"红线｜第 ", "期望 none｜得到 flow r=today｜", "不对｜第 ", "期望 flow r=yesterday｜得到 flow r=last_week｜",
		"红线失败 1"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("输出里应有 %q：\n%s", want, r.stdout)
		}
	}
}

// 自己的语料（带上一条、--today）；遇到暂停一类的代号（鉴权失败）立刻停、退出码 1、不打印上游的原文。
func TestQQAITryFileAndStop(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	file := e.dir + "/corpus.txt"
	if err := os.WriteFile(file, []byte("# components: 甲组件, 乙组件\n上周呢 | item c=乙组件 r=last_week | item c=乙组件\n今天 | flow\n再来一句 | none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeTryModel(t)
	var prevs []string
	fake.answer = func(u tryUser) (int, string) {
		prevs = append(prevs, string(u.Prev))
		if u.Text == "今天" {
			return http.StatusUnauthorized, `{"error":{"message":"bad key ` + cliAIKey + `"}}`
		}
		return http.StatusOK, `{"intent":"item","item":2,"range":"last_week"}`
	}
	r := e.runTryCmd(fake, "--file", file, "--today", "2026-12-01", "--interval", "1ms")
	if r.code != tryFailed || !strings.Contains(r.stderr, "auth（HTTP 401）") || fake.calls.Load() != 2 {
		t.Fatalf("退出码 %d、调用 %d 次：%s\n%s", r.code, fake.calls.Load(), r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "今天 2026-12-01｜3 条") || !strings.Contains(r.stdout, "通过｜第 2 行｜期望 item c=乙组件 r=last_week｜") ||
		!strings.Contains(r.stdout, "不对｜第 3 行｜期望 flow r=today｜得到 失败 auth｜") {
		t.Fatalf("输出：%s", r.stdout)
	}
	if len(prevs) != 2 || prevs[0] != `{"intent":"item","range":"today","item":2}` || prevs[1] != "" {
		t.Fatalf("上一条：%q", prevs)
	}
	if strings.Contains(r.stdout+r.stderr, cliAIKey) || strings.Contains(r.stdout+r.stderr, "bad key") {
		t.Fatal("不该打印密钥和上游的原文")
	}
}

// 配置不齐、没测过、用法不对、语料写错：说清楚，不出网。
func TestQQAITryRefuses(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	fake := newFakeTryModel(t)
	fake.answer = func(tryUser) (int, string) { return http.StatusOK, `{"intent":"none"}` }
	if r := e.runTryCmd(fake, "--interval", "0"); r.code != tryFailed || !strings.Contains(r.stderr, "还没配置") {
		t.Fatalf("没配置：%d %s", r.code, r.stderr)
	}
	e.addQQAI(testSecretKey)
	e.exec(`UPDATE qq_ai SET enabled = 0, profile = 2`)
	if r := e.runTryCmd(fake, "--interval", "0"); r.code != tryFailed || !strings.Contains(r.stderr, "还没通过测试连接") {
		t.Fatalf("没测过：%d %s", r.code, r.stderr)
	}
	e.exec(`UPDATE qq_ai SET key_enc = NULL`)
	if r := e.runTryCmd(fake, "--interval", "0"); r.code != tryFailed || !strings.Contains(r.stderr, "缺：API 密钥") {
		t.Fatalf("没密钥：%d %s", r.code, r.stderr)
	}
	if r := e.runTryCmd(fake, "--today", "昨天"); r.code != tryUsage {
		t.Fatalf("用法：%d", r.code)
	}
	if r := e.runTryCmd(fake, "--help"); r.code != tryOK || !strings.Contains(r.stdout, "原话 | 期望 [| 上一条]") {
		t.Fatalf("帮助：%d %s", r.code, r.stdout)
	}
	if fake.calls.Load() != 0 {
		t.Fatal("不该出网")
	}
	for text, want := range map[string]string{
		"只有一列":                      "语料第 1 行",
		"一句 | flow r=明天":            "语料第 1 行的期望：参数不对",
		"一句 | 什么":                   "不认识的种类",
		"一句 | flow | none":          "上一条：none 只能用在期望里",
		"# today: 12-01\n一句 | flow": "today 要写成 YYYY-MM-DD",
		"# 只有注释":                    "一条都没有",
	} {
		if _, err := parseTryCorpus(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q：%v，want %q", text, err, want)
		}
	}
}
