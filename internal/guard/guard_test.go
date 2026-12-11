package guard

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
)

type buffer struct{ strings.Builder }

func newLogger(b *buffer) *slog.Logger { return slog.New(slog.NewTextHandler(b, nil)) }

// panic 被接住、返回 false；日志里有 where、运行时错误的说明和堆栈，没有 panic 的值本身；同样的一小时只记一次。
func TestRun(t *testing.T) {
	var g Guard
	var b buffer
	log := newLogger(&b)
	if !g.Run(log, "某处", func() {}) {
		t.Fatal("没 panic 应返回 true")
	}
	secret := "Cookie: NTES_SESS=abc; someone@example.com"
	for range 3 {
		if g.Run(log, "某处", func() { panic(secret) }) {
			t.Fatal("panic 了应返回 false")
		}
		if g.Run(log, "某处", func() { panic(errors.New(secret)) }) {
			t.Fatal("panic 了应返回 false")
		}
	}
	if g.Run(log, "另一处", func() {
		var s []int
		_ = s[3]
	}) {
		t.Fatal("运行时错误也接住")
	}
	out := b.String()
	if strings.Contains(out, "NTES_SESS") || strings.Contains(out, "someone") {
		t.Fatalf("panic 的值不该进日志：\n%s", out)
	}
	for _, want := range []string{"level=ERROR", "where=某处", "string（值可能带外部文字，不记）", "*errors.errorString（值可能带外部文字，不记）",
		"where=另一处", "index out of range [3] with length 0", "stack=", "guard_test.go"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志里应有 %q：\n%s", want, out)
		}
	}
	if n := strings.Count(out, "where=某处"); n != 2 {
		t.Fatalf("同一处、同样的说明只记一次（两种值各一次）：%d\n%s", n, out)
	}
	// log 为 nil：照样接住
	if g.Run(nil, "某处", func() { panic(1) }) {
		t.Fatal()
	}
}
