package netease

import (
	"context"
	"strings"
	"testing"
)

func TestRedactEmails(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "",
		"没有邮箱":                             "没有邮箱",
		"someone@example.com":              "so***@example.com",
		"您的帐号abc@163.com存在风险":              "您的帐号a***@163.com存在风险",
		"a@b.cn 和 Mod.Maker+x@Example.NET": "a***@b.cn 和 Mo***@Example.NET",
		"https://x/?un=someone%40example.com&pd=1": "https://x/?un=so***%40example.com&pd=1",
		"un=someone%40Example.com":                 "un=so***%40Example.com",
		// 不像邮箱的 @ 不动。
		"@ 某人、a@b、价格 3@5": "@ 某人、a@b、价格 3@5",
	} {
		if got := RedactEmails(in); got != want {
			t.Errorf("RedactEmails(%q) = %q, want %q", in, got, want)
		}
	}
	// 正则不分大小写时，开尔文符号（3 字节，小写是 ASCII 的 k）也算字母。以前在小写之后的文字上找 %40、拿下标去切原文，
	// 位置对不上：切出来的 "@ 前面"变短，本该打码的部分漏到了后面。
	kelvin := string(rune(0x212a))
	in := kelvin + kelvin + kelvin + kelvin + "secret%40example.com"
	if got, want := RedactEmails(in), kelvin+kelvin+"***%40example.com"; got != want {
		t.Errorf("RedactEmails(%q) = %q, want %q", in, got, want)
	}
}

// 补审 C：以前漏掉的写法——两个地址首尾相接（第二个的本地部分被当成第一个的域名吞掉）、全角 ＠ 和全角字母、﹫、
// HTML 实体、夹着零宽字符的。先归一再匹配，替换到不再变化；别处的全角标点、中文原样不动。
func TestRedactEmailsVariants(t *testing.T) {
	zw := string(rune(0x200b))
	for in, want := range map[string]string{
		"someone@example.comother@example.org":      "so***@ex***@example.org",
		"联系 someone@example.com，other@example.org。": "联系 so***@example.com，ot***@example.org。",
		"someone＠example.com":                       "so***@example.com",
		"ｓｏｍｅｏｎｅ＠ｅｘａｍｐｌｅ．ｃｏｍ":                       "so***@example.com",
		"someone﹫example.com":                       "so***@example.com",
		"someone&#64;example.com":                   "so***@example.com",
		"someone&#x40;example&#46;com":              "so***@example.com",
		"someone&commat;example&period;com":         "so***@example.com",
		"some" + zw + "one@exa" + zw + "mple.com":   "so***@example.com",
		"someone@example。com 之后":                    "so***@example.com 之后",
		"价格：１００元（含税）":                               "价格：１００元（含税）",
		"&amp; 与 &#60; 不动":                          "&amp; 与 &#60; 不动",
	} {
		got := RedactEmails(in)
		if got != want {
			t.Errorf("RedactEmails(%q) = %q, want %q", in, got, want)
		}
		if LooksLikeEmail(got) {
			t.Errorf("RedactEmails(%q) = %q：打完码还认得出邮箱", in, got)
		}
	}
}

// 第 13 条：网易的风控说明、接口的 msg 里带着邮箱时，进错误信息（之后进 last_error、审计、日志）之前就打码。
func TestNetEaseMessagesHaveEmailsMasked(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"421","mode":{"txt0":"您的帐号 `+testEmail+` 存在风险<br>请处理"}}`))
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	le := asLoginError(t, err)
	if strings.Contains(le.Message, testEmail) || le.Message != "网易：您的帐号 so***@example.com 存在风险 请处理" {
		t.Fatalf("风控说明：%q", le.Message)
	}

	f, c, _ = newFakeNetEase(t)
	f.on("/users/me", reply(`{"status":"error","msg":"账号 `+testEmail+` 没有权限"}`))
	_, err = c.UserInfo(context.Background(), loggedIn(t))
	ae := asAPIError(t, err)
	if strings.Contains(ae.Error(), testEmail) || ae.Error() != "网易开发者平台返回错误（status=error）：账号 so***@example.com 没有权限" {
		t.Fatalf("接口说明：%q", ae.Error())
	}
	f, c, _ = newFakeNetEase(t)
	f.on("/users/me", reply(`{"msg":"`+testEmail+`"}`))
	_, err = c.UserInfo(context.Background(), loggedIn(t))
	if ae := asAPIError(t, err); strings.Contains(ae.Error(), testEmail) {
		t.Fatalf("缺 status 时的说明：%q", ae.Error())
	}
}
