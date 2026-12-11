package netease

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

func TestCaptchaFrame(t *testing.T) {
	inline := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	const id = "0123456789abcdef0123456789abcdef"
	hashes := map[string]bool{}
	for _, kind := range []string{CaptchaSlide, CaptchaClick, CaptchaSmart} {
		html, csp, err := CaptchaFrame(kind, id)
		if err != nil {
			t.Fatal(err)
		}
		page := string(html)
		directives := map[string]string{}
		for _, d := range strings.Split(csp, "; ") {
			name, value, _ := strings.Cut(d, " ")
			directives[name] = value
		}
		scriptSrc := directives["script-src"]
		if strings.Contains(scriptSrc, "'unsafe-inline'") || !strings.Contains(scriptSrc, "'unsafe-eval'") {
			t.Fatalf("%s: script-src = %s", kind, scriptSrc)
		}
		scripts := inline.FindAllStringSubmatch(page, -1)
		if len(scripts) != 2 {
			t.Fatalf("%s: 应有两段内联脚本，实际 %d", kind, len(scripts))
		}
		for _, s := range scripts {
			sum := sha256.Sum256([]byte(s[1]))
			hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
			if !strings.Contains(scriptSrc, hash) {
				t.Fatalf("%s: 内联脚本的 hash 不在 CSP 里", kind)
			}
			hashes[hash] = true
		}
		for name, want := range map[string]string{
			"default-src":     "'none'",
			"sandbox":         "allow-scripts",
			"frame-ancestors": "'self'",
			"base-uri":        "'none'",
			"form-action":     "'none'",
			"connect-src":     "https://webzjcaptcha.reg.163.com https://c.dun.163yun.com https://webzjac.reg.163.com",
			"style-src":       "'unsafe-inline' https://cstaticdun.126.net https://cstaticdun1.126.net",
			"img-src":         "data: https://necaptcha.nosdn.127.net https://cstaticdun.126.net https://cstaticdun1.126.net",
			"font-src":        "https://cstaticdun.126.net https://cstaticdun1.126.net",
		} {
			if directives[name] != want {
				t.Errorf("%s: %s = %q", kind, name, directives[name])
			}
		}
		if !strings.Contains(page, `<script src="https://cstaticdun.126.net/load.min.js"></script>`) {
			t.Fatalf("%s: 缺易盾的脚本", kind)
		}
		// kind 和 id 直接写在脚本里，不再读地址栏
		if !strings.Contains(page, "const kind = '"+kind+"'") || !strings.Contains(page, "captchaId: '"+id+"'") ||
			strings.Contains(page, "location.search") {
			t.Fatalf("%s: 初始化脚本不对", kind)
		}
		if !strings.Contains(page, "source: 'netease-captcha'") || !strings.Contains(page, "Object.defineProperty(document, 'cookie'") {
			t.Fatalf("%s: 页面内容不对", kind)
		}
	}
	// 三种验证码共用 shim，初始化脚本各不相同
	if len(hashes) != 4 {
		t.Fatalf("应有 4 个不同的 hash，实际 %d", len(hashes))
	}
}

func TestCaptchaFrameRejectsBadInput(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for _, kind := range []string{"", "SMART", "puzzle", "smart'"} {
		if _, _, err := CaptchaFrame(kind, id); err == nil {
			t.Errorf("kind %q 应被拒绝", kind)
		}
	}
	for _, bad := range []string{
		"", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcde", "0123456789abcdef0123456789abcdef0",
		"0123456789abcdef0123456789abcdeg", "0123456789abcdef012345678'+alert", "not-hex",
	} {
		if _, _, err := CaptchaFrame(CaptchaSmart, bad); err == nil {
			t.Errorf("id %q 应被拒绝", bad)
		}
	}
	// 登录流程给出的 id 都能用
	if _, _, err := CaptchaFrame(CaptchaSlide, captchaProductKey); err != nil {
		t.Fatal(err)
	}
}

// 挑战不在了时的那一页：固定的内容，只有一段内联脚本（按哈希放行），用验证码页同样的消息格式告诉父页面 expired；
// CSP 什么外部资源都不许，只能被本站嵌入，单独打开也是不透明来源。
func TestCaptchaExpiredFrame(t *testing.T) {
	html, csp := CaptchaExpiredFrame()
	again, csp2 := CaptchaExpiredFrame()
	if string(html) != string(again) || csp != csp2 {
		t.Fatal("每次都应一字不差")
	}
	page := string(html)
	scripts := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(page, -1)
	if len(scripts) != 1 || strings.Count(page, "<script") != 1 {
		t.Fatalf("应只有一段内联脚本：%s", page)
	}
	sum := sha256.Sum256([]byte(scripts[0][1]))
	hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	want := "default-src 'none'; script-src " + hash + "; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts"
	if csp != want {
		t.Fatalf("CSP：%s\nwant %s", csp, want)
	}
	if !strings.Contains(scripts[0][1], "source: 'netease-captcha', type: 'expired'") || !strings.Contains(scripts[0][1], "parent.postMessage(") {
		t.Fatalf("消息：%s", scripts[0][1])
	}
	for _, bad := range []string{"src=", "href=", "<style", "<link", "<img", "http"} {
		if strings.Contains(page, bad) {
			t.Fatalf("不该引用任何外部资源（%s）：%s", bad, page)
		}
	}
	if !strings.Contains(page, "<p>安全验证已过期</p>") {
		t.Fatalf("文案：%s", page)
	}
}
