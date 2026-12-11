package api

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/iam"
	"arris/internal/netease"
)

// 连网易的设置（出口、请求间隔）与测出口的接口：读写的权限、身份确认、取值检查、审计详情、立即应用、令牌不能用；测出口不带凭据、
// 两条出口各一次、按人限速。全在本机，不连外网（出口的拨号换成本机的假服务器）。

const connPath = "/api/netease/connection"

// intervalRecorder 记下账号管理器被设成的请求间隔。
type intervalRecorder struct {
	mu  sync.Mutex
	set []time.Duration
}

func (r *intervalRecorder) SetMinInterval(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.set = append(r.set, d)
}

func (r *intervalRecorder) all() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.set)
}

// fakeEgressTarget 是假的网易接口主机（TLS，回 404），记下收到的请求头和拨号的地址。
type fakeEgressTarget struct {
	srv     *httptest.Server
	mu      sync.Mutex
	headers []http.Header
	paths   []string
	dials   []string
}

func newFakeEgressTarget(t *testing.T) *fakeEgressTarget {
	f := &fakeEgressTarget{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.headers = append(f.headers, r.Header.Clone())
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// egress 是拨到假服务器的出口：relay 有效时配置了中转；relayDown 时拨中转一律失败。证书是 httptest 的（主机名对不上），
// 测试里跳过校验——TLS 不变的断言在 internal/netease 的出口测试里。
func (f *fakeEgressTarget) egress(relay netip.AddrPort, relayDown bool) *netease.Egress {
	eg := netease.NewEgress(relay)
	eg.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 只连本机的假服务器
	eg.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		f.mu.Lock()
		f.dials = append(f.dials, addr)
		f.mu.Unlock()
		if relayDown && relay.IsValid() && addr == relay.String() {
			return nil, errors.New("connect: connection refused")
		}
		var d net.Dialer
		return d.DialContext(ctx, network, f.srv.Listener.Addr().String())
	}
	return eg
}

type connEnv struct {
	*adminEnv
	limits *intervalRecorder
}

func newConnEnv(t *testing.T) *connEnv {
	e := &connEnv{adminEnv: newAdminEnv(t), limits: &intervalRecorder{}}
	e.srv.deps.Connection.Limits = e.limits
	return e
}

func (e *connEnv) view(c *client) neteaseConnectionView {
	e.t.Helper()
	var v neteaseConnectionView
	c.get(connPath).wantStatus(http.StatusOK).decode(&v)
	return v
}

// 读：默认直连、2000 毫秒、范围；改：取值不对 400、没配置中转改成经中转 409（这几项不用身份确认就先回），要身份确认，改了立即
// 应用、记审计（带前后值）、和现在一样不记；权限：能看拉取计划的能读不能改，什么都没有的读不了；令牌一律 403。
func TestNeteaseConnectionSettings(t *testing.T) {
	e := newConnEnv(t)
	v := e.view(e.c)
	if v.Egress != "direct" || v.RelayConfigured || v.RelayAddr != "" || v.SwitchedAt != 0 || v.LastOKAt != 0 || v.LastFailAt != 0 ||
		v.MinIntervalMS != 2000 || v.MinIntervalDefaultMS != 2000 || v.MinIntervalMinMS != 500 || v.MinIntervalMaxMS != 10000 ||
		!slices.Equal(v.RelayHosts, []string{"mc-launcher.webapp.163.com", "dl.reg.163.com", "mcdev.webapp.163.com"}) {
		t.Fatalf("默认：%+v", v)
	}

	fresh := e.loggedIn(e.admin) // 没做身份确认
	for _, tc := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{"egress": "proxy"}, 400, "bad_egress"},
		{map[string]any{"egress": ""}, 400, "bad_egress"},
		{map[string]any{"min_interval_ms": 499}, 400, "bad_min_interval_ms"},
		{map[string]any{"min_interval_ms": 10001}, 400, "bad_min_interval_ms"},
		{map[string]any{"min_interval_ms": 1500.5}, 400, "invalid_input"},
		{map[string]any{"min_interval_ms": "1000"}, 400, "invalid_input"},
		{map[string]any{"egress": "relay"}, 409, "relay_not_configured"},
	} {
		fresh.do(http.MethodPut, connPath, tc.body).wantError(tc.status, tc.code)
	}
	fresh.do(http.MethodPut, connPath, map[string]any{"min_interval_ms": 800}).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM settings WHERE key = 'netease.connection'`); n != 0 || len(e.limits.all()) != 0 {
		t.Fatalf("被拒的什么都不改：%d %v", n, e.limits.all())
	}

	var got neteaseConnectionView
	e.c.do(http.MethodPut, connPath, map[string]any{"min_interval_ms": 800}).wantStatus(http.StatusOK).decode(&got)
	if got.MinIntervalMS != 800 || got.Egress != "direct" || !slices.Equal(e.limits.all(), []time.Duration{800 * time.Millisecond}) {
		t.Fatalf("改了立即应用：%+v %v", got, e.limits.all())
	}
	if d := e.lastAuditDetail("settings.netease_connection_updated"); d != `{"min_interval_ms":{"from":2000,"to":800}}` {
		t.Fatalf("审计：%s", d)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'settings.netease_connection_updated' AND username = 'frank'`); n != 1 {
		t.Fatalf("审计的操作人：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM settings WHERE key = 'netease.connection' AND updated_by = ?`, e.admin.ID); n != 1 {
		t.Fatal("updated_by")
	}
	e.c.do(http.MethodPut, connPath, map[string]any{"min_interval_ms": 800, "egress": "direct"}).wantStatus(http.StatusOK)
	e.c.do(http.MethodPut, connPath, map[string]any{}).wantStatus(http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'settings.netease_connection_updated'`); n != 1 {
		t.Fatalf("一样时不记：%d", n)
	}
	if v := e.view(e.c); v.MinIntervalMS != 800 {
		t.Fatalf("%+v", v)
	}

	// 权限：只能看拉取计划的能读、不能改、不能测；什么都没有的读不了。
	e.makeRole("syncer", "sync.manage")
	syncer := e.loggedIn(e.makeUser("syncer", userOpts{roles: []string{"syncer"}, totp: true}))
	if v := e.view(syncer); v.MinIntervalMS != 800 {
		t.Fatalf("%+v", v)
	}
	syncer.do(http.MethodPut, connPath, map[string]any{"min_interval_ms": 900}).wantError(http.StatusForbidden, "forbidden")
	syncer.post(connPath+"/test", nil).wantError(http.StatusForbidden, "forbidden")
	nobody := e.loggedIn(e.makeUser("nobody", userOpts{roles: []string{"member"}, member: memberWalter}))
	nobody.get(connPath).wantError(http.StatusForbidden, "forbidden")

	// 令牌一律不能用（不在白名单里）。
	secret, _ := e.issueToken(e.admin, "脚本", iam.ScopeUploadsWrite)
	b := e.bearer(secret)
	b.get(connPath).wantError(http.StatusForbidden, "token_not_allowed")
	b.do(http.MethodPut, connPath, map[string]any{"min_interval_ms": 900}).wantError(http.StatusForbidden, "token_not_allowed")
	b.post(connPath+"/test", nil).wantError(http.StatusForbidden, "token_not_allowed")
	for _, route := range []string{"GET " + connPath, "PUT " + connPath, "POST " + connPath + "/test"} {
		for _, routes := range tokenWhitelist {
			if slices.Contains(routes, route) {
				t.Fatalf("%s 不该在令牌白名单里", route)
			}
		}
	}
}

// 配置了中转：改成经中转立即切换（审计带前后值和中转地址，GET 回切换时刻），改回直连；经中转连不上时 GET 回最近的失败
// （「经中转连接网易失败」开头）、不回退直连。
func TestNeteaseConnectionRelaySwitch(t *testing.T) {
	e := newConnEnv(t)
	target := newFakeEgressTarget(t)
	relay := netip.MustParseAddrPort("10.8.0.1:8443")
	eg := target.egress(relay, true)
	e.srv.deps.Connection.Egress = eg

	if v := e.view(e.c); !v.RelayConfigured || v.RelayAddr != "10.8.0.1:8443" || v.Egress != "direct" {
		t.Fatalf("%+v", v)
	}
	var v neteaseConnectionView
	e.c.do(http.MethodPut, connPath, map[string]any{"egress": "relay"}).wantStatus(http.StatusOK).decode(&v)
	if v.Egress != "relay" || eg.Mode() != "relay" || v.SwitchedAt == 0 {
		t.Fatalf("%+v", v)
	}
	if d := e.lastAuditDetail("settings.netease_connection_updated"); d != `{"egress":{"from":"direct","to":"relay"},"relay":"10.8.0.1:8443"}` {
		t.Fatalf("审计：%s", d)
	}
	if len(e.limits.all()) != 1 || e.limits.all()[0] != 2*time.Second {
		t.Fatalf("间隔照旧应用：%v", e.limits.all())
	}

	// 中转连不上：请求失败（*RelayError），只拨了中转，GET 看得到。
	req, _ := http.NewRequest(http.MethodGet, "https://mc-launcher.webapp.163.com/users/me", nil)
	var re *netease.RelayError
	if _, err := eg.RoundTrip(req); !errors.As(err, &re) {
		t.Fatalf("%v", err)
	}
	target.mu.Lock()
	dials := slices.Clone(target.dials)
	target.mu.Unlock()
	if got := dials; len(got) != 1 || got[0] != "10.8.0.1:8443" {
		t.Fatalf("不回退直连：%v", got)
	}
	v = e.view(e.c)
	if v.LastFailAt == 0 || !strings.HasPrefix(v.LastFailReason, "经中转连接网易失败") || v.LastOKAt != 0 {
		t.Fatalf("%+v", v)
	}

	e.c.do(http.MethodPut, connPath, map[string]any{"egress": "direct", "min_interval_ms": 3000}).wantStatus(http.StatusOK).decode(&v)
	if v.Egress != "direct" || eg.Mode() != "direct" || v.MinIntervalMS != 3000 || v.LastFailAt != 0 {
		t.Fatalf("切回直连（现在的出口没有失败记录）：%+v", v)
	}
	if d := e.lastAuditDetail("settings.netease_connection_updated"); d != `{"egress":{"from":"relay","to":"direct"},"min_interval_ms":{"from":2000,"to":3000}}` {
		t.Fatalf("审计：%s", d)
	}
}

// 测出口：不要身份确认；直连、经中转各发一个不带凭据的请求（不带 Cookie），回各自的结果和耗时；中转不通的那条失败、带原因；
// 每人每分钟 3 次，超了 429；不改出口。
func TestNeteaseConnectionTest(t *testing.T) {
	e := newConnEnv(t)
	target := newFakeEgressTarget(t)
	relay := netip.MustParseAddrPort("10.8.0.1:8443")
	e.srv.deps.Connection.Egress = target.egress(relay, false)

	fresh := e.loggedIn(e.admin) // 没做身份确认也能测
	var res egressTestView
	fresh.post(connPath+"/test", nil).wantStatus(http.StatusOK).decode(&res)
	if res.Target != "https://mc-launcher.webapp.163.com/arris-egress-probe" || res.TestedAt != e.clock.Now().Unix() || len(res.Results) != 2 {
		t.Fatalf("%+v", res)
	}
	for i, want := range []string{"direct", "relay"} {
		r := res.Results[i]
		if r.Egress != want || !r.OK || r.Status != http.StatusNotFound || r.ElapsedMS < 0 || r.Error != "" {
			t.Fatalf("%s：%+v", want, r)
		}
	}
	target.mu.Lock()
	headers, paths, dials := slices.Clone(target.headers), slices.Clone(target.paths), slices.Clone(target.dials)
	target.mu.Unlock()
	if len(headers) != 2 || !slices.Equal(paths, []string{"/arris-egress-probe", "/arris-egress-probe"}) ||
		!slices.Equal(dials, []string{"mc-launcher.webapp.163.com:443", "10.8.0.1:8443"}) {
		t.Fatalf("%v %v", paths, dials)
	}
	for _, h := range headers {
		if h.Get("Cookie") != "" || h.Get("Authorization") != "" {
			t.Fatalf("不该带凭据：%v", h)
		}
	}
	if e.srv.deps.Connection.Egress.Mode() != "direct" {
		t.Fatal("测出口不改出口")
	}

	// 每人每分钟 3 次（同一个人换会话也算）；过 20 秒补 1 次。
	e.c.post(connPath+"/test", nil).wantStatus(http.StatusOK)
	e.c.post(connPath+"/test", nil).wantStatus(http.StatusOK)
	e.c.post(connPath+"/test", nil).wantError(http.StatusTooManyRequests, "rate_limited")
	e.clock.Advance(20 * time.Second)
	fresh.post(connPath+"/test", nil).wantStatus(http.StatusOK)

	// 中转不通：那条失败，原因说明经中转；直连照常。
	e.srv.deps.Connection.Egress = target.egress(relay, true)
	e.clock.Advance(time.Minute)
	e.c.post(connPath+"/test", nil).wantStatus(http.StatusOK).decode(&res)
	if !res.Results[0].OK || res.Results[1].OK || res.Results[1].Status != 0 || !strings.HasPrefix(res.Results[1].Error, "经中转连接网易失败") {
		t.Fatalf("%+v", res)
	}
	// 没配置中转：只测直连。
	e.srv.deps.Connection.Egress = target.egress(netip.AddrPort{}, false)
	e.clock.Advance(time.Minute)
	e.c.post(connPath+"/test", nil).wantStatus(http.StatusOK).decode(&res)
	if len(res.Results) != 1 || res.Results[0].Egress != "direct" {
		t.Fatalf("%+v", res)
	}
}
