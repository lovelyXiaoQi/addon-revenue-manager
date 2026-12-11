package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"arris/internal/config"
	"arris/internal/iam"
)

func TestClientIP(t *testing.T) {
	local := config.Config{TrustedProxies: []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128"),
	}}
	tunnel := config.Config{TrustedProxies: []netip.Prefix{
		netip.MustParsePrefix("10.8.0.1/32"), netip.MustParsePrefix("192.168.1.0/24"),
	}}
	for _, tc := range []struct {
		name   string
		cfg    config.Config
		remote string
		xff    []string
		want   string
	}{
		{"直连，没有头", local, "203.0.113.5:4000", nil, "203.0.113.5"},
		{"直连方不是受信代理：伪造的头不采信", local, "203.0.113.5:4000", []string{"1.2.3.4"}, "203.0.113.5"},
		{"受信代理转来", local, "127.0.0.1:4000", []string{"198.51.100.9"}, "198.51.100.9"},
		{"客户端自己塞了一段：取最右边不受信的", local, "127.0.0.1:4000", []string{"1.2.3.4, 198.51.100.9"}, "198.51.100.9"},
		{"多个头按顺序拼起来", local, "127.0.0.1:4000", []string{"1.2.3.4", "198.51.100.9"}, "198.51.100.9"},
		{"右边混进了不是 IP 的东西：不再往左信", local, "127.0.0.1:4000", []string{"1.2.3.4, garbage"}, "127.0.0.1"},
		{"受信代理但没带头", local, "127.0.0.1:4000", nil, "127.0.0.1"},
		{"IPv6 本机代理", local, "[::1]:4000", []string{"2001:db8::7"}, "2001:db8::7"},
		{"IPv4 映射的 IPv6 地址按 IPv4 算", local, "[::ffff:127.0.0.1]:4000", []string{"198.51.100.9"}, "198.51.100.9"},
		{"头里的映射地址也化简", local, "127.0.0.1:4000", []string{"::ffff:198.51.100.9"}, "198.51.100.9"},
		{"带接口名的地址去掉接口名再比", local, "[fe80::1%eth0]:4000", []string{"198.51.100.9"}, "fe80::1"},
		{"隧道：经过两层受信代理", tunnel, "10.8.0.1:4000", []string{"198.51.100.9, 192.168.1.20"}, "198.51.100.9"},
		{"隧道：来访者本身也在受信网段里，取最左边的", tunnel, "10.8.0.1:4000", []string{"192.168.1.30, 192.168.1.20"}, "192.168.1.30"},
		{"隧道：不在名单里的直连方", tunnel, "10.8.0.2:4000", []string{"198.51.100.9"}, "10.8.0.2"},
		{"RemoteAddr 不带端口", local, "203.0.113.5", nil, "203.0.113.5"},
		{"RemoteAddr 解析不了", local, "@", nil, "unknown"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		for _, v := range tc.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientIP(r, tc.cfg); got != tc.want {
			t.Errorf("%s：clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// 来访 IP 一路传到 iam：会话里记下的、防爆破按的都是它。
func TestClientIPIsWhatIAMSees(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})

	viaProxy := h.client()
	viaProxy.remoteAddr = "127.0.0.1:5000"
	viaProxy.header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.7")
	viaProxy.login(u)

	direct := h.client()
	direct.remoteAddr = "198.51.100.1:5000"
	direct.header.Set("X-Forwarded-For", "203.0.113.99")
	direct.login(u)

	var list []iam.SessionView
	direct.get("/api/auth/sessions").wantStatus(http.StatusOK).decode(&list)
	ips := map[string]bool{}
	for _, s := range list {
		ips[s.IP] = true
	}
	if len(ips) != 2 || !ips["203.0.113.7"] || !ips["198.51.100.1"] {
		t.Fatalf("会话里的 IP：%+v", list)
	}

	// 伪造 X-Forwarded-For 躲不过按 IP 的封禁。
	attacker := h.client()
	attacker.remoteAddr = "198.51.100.66:5000"
	for i := range 20 {
		attacker.header.Set("X-Forwarded-For", "10.0.0."+itoa(int64(i)))
		attacker.post("/api/auth/login", map[string]string{"username": "x" + itoa(int64(i)), "password": "nope"})
	}
	attacker.header.Set("X-Forwarded-For", "10.9.9.9")
	attacker.post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
	if n := h.count(`SELECT COUNT(*) FROM login_attempts WHERE ip = '198.51.100.66' AND outcome = 0`); n != 20 {
		t.Fatalf("失败应按真实 IP 计：%d", n)
	}
}

func TestOriginAllowed(t *testing.T) {
	for _, tc := range []struct {
		origin, host, public string
		secure               bool
		want                 bool
	}{
		{"", "arris.test", "", true, true}, // 不是浏览器
		{"https://arris.test", "arris.test", "", true, true},
		// 没设对外地址时：走 HTTPS 的只认 https（以前不看协议，同主机明文页面发来的也能过）；本地 HTTP 调试两样都认。
		{"http://arris.test", "arris.test", "", true, false},
		{"http://arris.test", "arris.test", "", false, true},
		{"https://arris.test", "arris.test", "", false, true},
		{"ftp://arris.test", "arris.test", "", false, false},
		{"https://arris.test:8443", "arris.test:8443", "", true, true},
		{"https://arris.test:8443", "arris.test", "", true, false},
		{"https://evil.example", "arris.test", "", true, false},
		{"https://arris.test.evil.example", "arris.test", "", true, false},
		{"null", "arris.test", "", true, false},
		{"https://", "arris.test", "", true, false},
		{"https://arris.example.com", "10.8.0.2:8000", "https://arris.example.com", true, true},
		{"https://arris.example.com:443", "10.8.0.2:8000", "https://arris.example.com", true, false},
		{"https://ARRIS.example.com", "10.8.0.2:8000", "https://arris.example.com", true, false},
		{"https://10.8.0.2:8000", "10.8.0.2:8000", "https://arris.example.com", true, false}, // 设了对外地址就只认它
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/x", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := originAllowed(r, tc.public, tc.secure); got != tc.want {
			t.Errorf("Origin %q Host %q 对外地址 %q secure %v：%v, want %v", tc.origin, tc.host, tc.public, tc.secure, got, tc.want)
		}
	}
}

func TestUnsafeMethods(t *testing.T) {
	for m, want := range map[string]bool{
		"GET": false, "HEAD": false, "OPTIONS": false,
		"POST": true, "PUT": true, "PATCH": true, "DELETE": true, "PROPFIND": true, "TRACE": true,
	} {
		if isUnsafeMethod(m) != want {
			t.Errorf("%s：%v", m, !want)
		}
	}
}

// 处理函数先 Flush、或者什么都不写，响应也要带上安全头。
func TestSecurityHeadersSurviveFlushAndEmptyResponses(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"先刷新": func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).Flush()
			_, _ = w.Write([]byte("x"))
		},
		"什么都不写": func(http.ResponseWriter, *http.Request) {},
		"自己设了 CSP": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			w.Header().Set("Cache-Control", "max-age=60")
		},
	} {
		rec := httptest.NewRecorder()
		securityHeaders(handler, true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
		if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s：%v", name, rec.Header())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s：接口响应一律 no-store：%v", name, rec.Header())
		}
		if name == "自己设了 CSP" && rec.Header().Get("Content-Security-Policy") != "default-src 'none'" {
			t.Fatalf("处理函数自己的 CSP 不该被覆盖：%v", rec.Header())
		}
	}
}
