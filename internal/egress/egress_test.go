package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// 底线：内网、本机、链路本地、CGNAT、组播、未指定，以及 IPv6 里嵌着这些 IPv4 的，都不连；公网地址放行。
// （飞书的测试 internal/notify 里还有一份同样的清单，钉着飞书的行为没变。）
func TestGuardDialBaseline(t *testing.T) {
	for _, addr := range []string{"10.1.2.3:443", "192.168.1.10:443", "172.16.0.1:443", "127.0.0.1:443", "[::1]:443", "169.254.169.254:80",
		"100.64.0.1:443", "100.100.100.200:80", "0.0.0.0:443", "[fd00::1]:443", "[fd00:ec2::254]:80", "[fe80::1]:443", "224.0.0.1:443",
		"[::ffff:10.0.0.1]:443", "not-an-ip:443", "1.1.1.1", "[64:ff9b::10.0.0.1]:443", "[64:ff9b:1::1.1.1.1]:443",
		"[2002:0a00:0001::1]:443", "[2001:0:0a00:1::1:1]:443", "[2001:0:0101:0101::f5ff:fffe]:443", "[::10.0.0.1]:443",
		"[::ffff:0:127.0.0.1]:443"} {
		if err := GuardDial("tcp", addr, nil); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s 应拒绝：%v", addr, err)
		}
	}
	for _, addr := range []string{"1.1.1.1:443", "203.0.113.10:443", "[2606:4700::1111]:443", "[64:ff9b::1.1.1.1]:443",
		"[2002:0101:0101::1]:443"} {
		if err := GuardDial("tcp", addr, nil); err != nil {
			t.Errorf("%s 应放行：%v", addr, err)
		}
	}
}

// Policy 在底线之上多挡的网段：映射成 IPv6 的 IPv4 也挡；零值的 Policy 等于底线。
func TestPolicyExtra(t *testing.T) {
	p := Policy{Extra: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}}
	for _, s := range []string{"203.0.113.10", "::ffff:203.0.113.10", "2001:db8::1", "10.0.0.1"} {
		if p.Allowed(netip.MustParseAddr(s)) {
			t.Errorf("%s 应拒绝", s)
		}
	}
	if !p.Allowed(netip.MustParseAddr("1.1.1.1")) || !(Policy{}).Allowed(netip.MustParseAddr("203.0.113.10")) {
		t.Fatal("公网地址应放行")
	}
	if err := p.Control("tcp", "203.0.113.9:443", nil); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Control：%v", err)
	}
}

// 装在拨号器上真的挡得住：连本机的服务连不上，对方一个连接都收不到。
func TestControlStopsTheConnection(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	d := &net.Dialer{Timeout: time.Second, Control: Policy{}.Control}
	conn, err := d.DialContext(context.Background(), "tcp", srv.Listener.Addr().String())
	if err == nil {
		conn.Close()
		t.Fatal("不该连上")
	}
	if !errors.Is(err, ErrBlocked) || hits.Load() != 0 {
		t.Fatalf("%v，收到 %d 个请求", err, hits.Load())
	}
}
