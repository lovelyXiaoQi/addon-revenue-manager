package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestAnswerOf(t *testing.T) {
	for line, want := range map[string]answer{
		"y": answerYes, "Y": answerYes, " y ": answerYes, "y\r": answerYes, "\ufeffy": answerYes, "ｙ": answerYes, "Ｙ": answerYes,
		"yes": answerYes, "YES": answerYes, "Yes": answerYes, "ｙｅｓ": answerYes, "y\u200b": answerYes, "\u200dy\u2060": answerYes,
		"\u3000y\t": answerYes, "\x00y\x1b": answerYes,
		"n": answerNo, "N": answerNo, "no": answerNo, "NO": answerNo, " n\r": answerNo, "ｎ": answerNo, "\ufeffno": answerNo,
		"": answerOther, " ": answerOther, "\r": answerOther, "\ufeff": answerOther, "是": answerOther, "不是": answerOther,
		"\xca\xc7": answerOther, "\xff\xfe\xfd": answerOther, "y\xff": answerOther, "yy": answerOther, "y n": answerOther,
		"ye": answerOther, "nope": answerOther, "确认": answerOther, "ｙ是": answerOther,
	} {
		if got := answerOf(line); got != want {
			t.Errorf("%q：%d，应为 %d", line, got, want)
		}
	}
	if !isYes(" Ｙｅｓ\r") || isYes("n") {
		t.Error("isYes")
	}
}

// 读终端：\n、\r\n、单独的 \r 都算行尾（\r\n 被拆在两次读里也一样），空行照样交出；不合法的 UTF-8 原样交出、不出错；
// 超长的行只留前 maxLine 字节，余下的到行尾丢掉，之后的行照常读。
func TestReadLines(t *testing.T) {
	long := strings.Repeat("a", 5000)
	input := "y\r\nn\rfoo\n\n\xca\xc7\r\n" + long + "\r\nafter\r" + long + "x\nlast"
	want := []string{"y", "n", "foo", "", "\xca\xc7", long[:maxLine], "after", long[:maxLine], "last"}
	for name, r := range map[string]io.Reader{
		"整块":    strings.NewReader(input),
		"一次一字节": iotest.OneByteReader(strings.NewReader(input)),
		"一次半块":  iotest.HalfReader(strings.NewReader(input)),
	} {
		done := make(chan struct{})
		var got []string
		for l := range readLines(r, done) {
			got = append(got, l)
		}
		close(done)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s：%q", name, got)
		}
	}
	// 读出错（比如控制台关了）：通道关闭，不 panic
	done := make(chan struct{})
	defer close(done)
	for range readLines(iotest.ErrReader(io.ErrUnexpectedEOF), done) {
		t.Error("不该有行")
	}
}

// 候选确认：空行、乱码都不作废，说一声“没认出”（只给长度）再问；y（全角加 \r 也行）才绑定，一共问三遍；n 作废；
// 一直认不出就等到口令过期。
func TestBindConfirmationAsksAgain(t *testing.T) {
	t.Run("空行、乱码、再 y", func(t *testing.T) {
		p := newProbeRun(t)
		h := &human{t: t, p: p}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p.act(func() {
			_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() &&
				h.on("等待中", func() { p.f.at("A1", "探测 "+h.code, "", 0) }) &&
				h.on(askBind, func() { h.say("") }) &&
				h.on(askBind, func() { h.say("\xca\xc7\x00") }) &&
				h.on(askBind, func() { h.say("ｙ\r") }) &&
				h.on("已绑定", cancel)
		})
		p.run(ctx)
		term := p.term.String()
		if n := strings.Count(term, "是你刚发的那条吗"); n != 3 {
			t.Errorf("问了 %d 遍：\n%s", n, term)
		}
		for _, want := range []string{"没认出这次输入（0 字节）", "没认出这次输入（3 字节）", "已绑定"} {
			if !strings.Contains(term, want) {
				t.Errorf("终端里缺“%s”：\n%s", want, term)
			}
		}
		if strings.Contains(term, "\xca\xc7") {
			t.Error("回显了输入的内容")
		}
		if text := p.report(t); !strings.Contains(text, "| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 已绑定 |") {
			t.Errorf("%s", text)
		}
	})
	for _, tc := range []struct {
		name, reply, want string
		ttl               time.Duration
	}{
		{"n", " N\r", "未确认（操作的人没有确认候选）", humanWait},
		// 要等到过期：口令的有效期只需容得下两轮“问—答”，答过三遍之后人就不答了
		{"一直认不出", "是", "口令过期", 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			p.timing.codeTTL = tc.ttl
			h := &human{t: t, p: p}
			p.act(func() {
				if h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() { p.f.at("A1", "探测 "+h.code, "", 0) }) {
					for i := 0; i < 3 && h.on(askBind, func() { h.say(tc.reply) }); i++ {
					}
				}
			})
			if code := p.run(context.Background()); code != exitIncomplete {
				t.Errorf("退出码 %d", code)
			}
			if sends, _ := p.f.snapshot(); len(sends) != 0 {
				t.Fatalf("发了 %d 条", len(sends))
			}
			if text := p.report(t); !strings.Contains(text, "| P01 P05 P09 | "+tc.want+" |") {
				t.Errorf("报告里缺“%s”：\n%s", tc.want, text)
			}
			if n := strings.Count(p.term.String(), "是你刚发的那条吗"); tc.name == "n" && n != 1 || tc.name != "n" && n < 2 {
				t.Errorf("问了 %d 遍", n)
			}
		})
	}
}
