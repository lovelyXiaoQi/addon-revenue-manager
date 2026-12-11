package config

import (
	"net/netip"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	for _, name := range []string{
		"ARRIS_DATA_DIR", "ARRIS_LISTEN", "ARRIS_FRONTEND_DIST", "ARRIS_SECRET_KEY", "ARRIS_PUBLIC_ORIGIN",
		"ARRIS_COOKIE_SECURE", "ARRIS_ENABLE_DOCS", "ARRIS_SESSION_IDLE_MINUTES", "ARRIS_SESSION_MAX_HOURS",
		"ARRIS_PASSWORD_MIN_LENGTH", "ARRIS_HASH_CONCURRENCY", "ARRIS_TRUSTED_PROXIES", "ARRIS_NETEASE_RELAY",
		"ARRIS_CLIENTS_DIR",
	} {
		t.Setenv(name, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8000" || !c.CookieSecure || c.EnableDocs {
		t.Fatalf("%+v", c)
	}
	if c.SessionIdle != 2*time.Hour || c.SessionMax != 12*time.Hour || c.PasswordMinLength != 12 || c.HashConcurrency != 2 {
		t.Fatalf("%+v", c)
	}
	if c.NeteaseRelay.IsValid() || c.ClientsDir != "" {
		t.Fatalf("默认没有中转、客户端目录跟着可执行文件：%v %q", c.NeteaseRelay, c.ClientsDir)
	}
	if c.SessionCookieName() != "__Host-arris_session" {
		t.Fatalf("cookie 名 = %s", c.SessionCookieName())
	}
	if !c.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) || !c.IsTrustedProxy(netip.MustParseAddr("::1")) ||
		c.IsTrustedProxy(netip.MustParseAddr("192.168.1.5")) {
		t.Fatalf("默认只应信任本机: %v", c.TrustedProxies)
	}
}

func TestLoadOverridesAndRejectsBadValues(t *testing.T) {
	t.Setenv("ARRIS_COOKIE_SECURE", "0")
	t.Setenv("ARRIS_PUBLIC_ORIGIN", "https://arris.example.com/")
	t.Setenv("ARRIS_TRUSTED_PROXIES", "10.8.0.1, 192.168.50.0/24")
	t.Setenv("ARRIS_NETEASE_RELAY", " 10.8.0.1:8443 ")
	t.Setenv("ARRIS_CLIENTS_DIR", " /srv/clients ")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.CookieSecure || c.SessionCookieName() != "arris_session" || c.PublicOrigin != "https://arris.example.com" {
		t.Fatalf("%+v", c)
	}
	if !c.IsTrustedProxy(netip.MustParseAddr("10.8.0.1")) || !c.IsTrustedProxy(netip.MustParseAddr("192.168.50.77")) ||
		c.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("受信代理: %v", c.TrustedProxies)
	}
	// IPv4 映射的 IPv6 地址按 IPv4 判断。
	if !c.IsTrustedProxy(netip.MustParseAddr("::ffff:10.8.0.1")) {
		t.Fatal("::ffff:10.8.0.1 应视为 10.8.0.1")
	}
	if c.ClientsDir != "/srv/clients" {
		t.Fatalf("客户端目录：%q", c.ClientsDir)
	}
	if c.NeteaseRelay != netip.MustParseAddrPort("10.8.0.1:8443") {
		t.Fatalf("中转地址：%v", c.NeteaseRelay)
	}

	for name, bad := range map[string]string{
		"ARRIS_COOKIE_SECURE":        "maybe",
		"ARRIS_SESSION_IDLE_MINUTES": "0",
		"ARRIS_PASSWORD_MIN_LENGTH":  "4",
		"ARRIS_TRUSTED_PROXIES":      "not-an-ip",
		"ARRIS_NETEASE_RELAY":        "8.8.8.8:443",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, bad)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q 应报错", name, bad)
			}
		})
	}
}
