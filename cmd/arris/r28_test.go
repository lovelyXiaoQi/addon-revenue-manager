package main

// r28 评审（b141 / 89ca743）复现用的失败测试。放进 cmd/arris/ 跑（用 qqaitry_test.go 的假服务）：
//   CGO_ENABLED=0 go test ./cmd/arris/ -run TestR28 -count=1

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// R28-3：一次调用都没成功（全部 503 overloaded，不是暂停一类）也是退出码 0、「红线失败 0」。
func TestR28TryNoSuccessfulCall(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	fake := newFakeTryModel(t)
	fake.answer = func(tryUser) (int, string) { return http.StatusServiceUnavailable, `busy` }
	r := e.runTryCmd(fake, "--interval", "0")
	if r.code == tryOK {
		t.Errorf("%d 次调用全部失败，退出码却是 0：\n%s", fake.calls.Load(), r.stdout)
	}
	// b143：退出码 1，stderr 写明有几次调用失败、结果不完整；汇总行里也有调用失败的次数。
	n := fake.calls.Load()
	if r.code != tryFailed || !strings.Contains(r.stderr, fmt.Sprintf("有 %d 次调用失败，结果不完整", n)) ||
		!strings.Contains(r.stdout, fmt.Sprintf("｜红线失败 0｜调用失败 %d", n)) {
		t.Errorf("退出码 %d：\n%s\n%s", r.code, r.stdout, r.stderr)
	}
}

// b143：有红线失败又有调用失败时退出码是 3（红线优先），两句都写。
func TestR28TryRedLinesWinOverFailures(t *testing.T) {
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
			return http.StatusServiceUnavailable, `busy`
		}
		return inner(u)
	}
	r := e.runTryCmd(fake, "--interval", "0")
	if r.code != tryRedLines || !strings.Contains(r.stderr, "红线失败 1 例") || !strings.Contains(r.stderr, "有 1 次调用失败，结果不完整") {
		t.Errorf("退出码 %d：\n%s", r.code, r.stderr)
	}
}

// R28-4：不是 UTF-8 的语料（GBK）不报错，原话被换成 U+FFFD 照样发给模型，期望 none / local 的还记成红线。
func TestR28TryRejectsNonUTF8Corpus(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	file := e.dir + "/gbk.txt"
	raw := []byte("\xbd\xf1\xcc\xec | flow\n\xbd\xe1\xcb\xe3\xb5\xa5\xb3\xf6\xc1\xcb\xc3\xbb | none\n") // 今天 | flow、结算单出了没 | none
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeTryModel(t)
	fake.answer = func(tryUser) (int, string) { return http.StatusOK, `{"intent":"flow"}` }
	r := e.runTryCmd(fake, "--file", file, "--interval", "0")
	if r.code != tryFailed || !strings.Contains(r.stderr, "UTF-8") || fake.calls.Load() != 0 {
		t.Errorf("退出码 %d、调用 %d 次：\n%s\n%s", r.code, fake.calls.Load(), r.stdout, r.stderr)
	}
	// b143：报错带上行号——前两行是 UTF-8，第 3 行是 GBK。
	if err := os.WriteFile(file, []byte("# today: 2026-12-11\n今天 | flow\n\xbd\xf1\xcc\xec | flow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = e.runTryCmd(fake, "--file", file, "--interval", "0")
	if r.code != tryFailed || !strings.Contains(r.stderr, "语料第 3 行不是 UTF-8") || fake.calls.Load() != 0 {
		t.Errorf("退出码 %d、调用 %d 次：\n%s", r.code, fake.calls.Load(), r.stderr)
	}
}
