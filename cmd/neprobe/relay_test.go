package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

// --via-relay：没设或设错 ARRIS_NETEASE_RELAY 时一个请求都不发；设对了之后每个客户端都经中转（同一个出口），别的设置不动；
// 不带时什么都不变。经中转时 TLS 不变、名单外的主机直连这些在 internal/netease 的出口测试里。
func TestViaRelay(t *testing.T) {
	for _, env := range []string{"", "  ", "8.8.8.8:443", "relay.example:8443", "10.8.0.1"} {
		tr := newTestRun(t)
		tr.app.getenv = func(name string) string {
			if name == relayEnv {
				return env
			}
			return ""
		}
		if code := tr.run(t, "--via-relay"); code != exitUsage {
			t.Fatalf("%q：退出码 %d", env, code)
		}
		if !strings.Contains(tr.stderr.String(), relayEnv) {
			t.Fatalf("%q：%s", env, tr.stderr.String())
		}
		tr.fake.mu.Lock()
		n := len(tr.fake.paths)
		tr.fake.mu.Unlock()
		if n != 0 {
			t.Fatalf("%q：不该发请求", env)
		}
	}

	tr := newTestRun(t)
	tr.app.getenv = func(name string) string {
		if name == relayEnv {
			return " 10.8.0.1:8443 "
		}
		return ""
	}
	before := tr.app.newClient().HTTP.Transport
	args, code, ok := tr.app.takeViaRelay([]string{"login", "-via-relay", "--email", "a@b.c"})
	if !ok || code != exitOK || !slices.Equal(args, []string{"login", "--email", "a@b.c"}) {
		t.Fatalf("%v %d %v", args, code, ok)
	}
	var first *netease.Egress
	for range 2 {
		c := tr.app.newClient()
		eg, isEgress := c.HTTP.Transport.(*netease.Egress)
		if !isEgress || eg.Mode() != netease.EgressRelay || eg.RelayAddr() != "10.8.0.1:8443" {
			t.Fatalf("应经中转：%T", c.HTTP.Transport)
		}
		if first == nil {
			first = eg
		} else if eg != first {
			t.Fatal("同一次运行应共用一个出口")
		}
		if c.HTTP.Timeout != 10*time.Second || c.UserAgent != netease.DefaultUserAgent || c.APIBase == "" {
			t.Fatalf("别的设置不动：%+v", c)
		}
	}
	if !strings.Contains(tr.stderr.String(), "经中转 10.8.0.1:8443") || !strings.Contains(tr.stderr.String(), "mc-launcher.webapp.163.com") {
		t.Fatalf("%s", tr.stderr.String())
	}

	// 不带：参数、客户端都不变。
	tr2 := newTestRun(t)
	args, _, ok = tr2.app.takeViaRelay([]string{"--item", "1"})
	if !ok || !slices.Equal(args, []string{"--item", "1"}) {
		t.Fatalf("%v", args)
	}
	if _, isEgress := tr2.app.newClient().HTTP.Transport.(*netease.Egress); isEgress || before == nil {
		t.Fatal("不带 --via-relay 时直连（客户端照旧）")
	}
	// HTTP 为 nil 的客户端也能接上。
	tr3 := newTestRun(t)
	tr3.app.getenv = tr.app.getenv
	tr3.app.newClient = func() *netease.Client { return &netease.Client{} }
	if _, _, ok := tr3.app.takeViaRelay([]string{"--via-relay"}); !ok {
		t.Fatal("应接受")
	}
	if c := tr3.app.newClient(); c.HTTP == nil || c.HTTP.Transport == nil {
		t.Fatal("应建一个 http.Client")
	}
	var _ http.RoundTripper = first
}
