package netease

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// 出口的测试：中转地址的检查、走中转的主机名单、经中转时 TLS 不变（假网易收到的请求和直连时逐字节一样、假中转只看到密文、
// 证书主机名不对时失败）、名单外的主机永远直连、不回退直连、切换后旧连接不再复用、探测不带凭据。全在本机，不连外网。

func TestParseRelayAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"10.8.0.1:8443":          "10.8.0.1:8443",
		" 10.8.0.1:8443 ":        "10.8.0.1:8443",
		"172.16.0.5:1":           "172.16.0.5:1",
		"192.168.1.1:443":        "192.168.1.1:443",
		"100.64.0.1:8443":        "100.64.0.1:8443",
		"127.0.0.1:9":            "127.0.0.1:9",
		"[fd00::1]:8443":         "[fd00::1]:8443",
		"[::ffff:10.8.0.1]:8443": "10.8.0.1:8443",
	} {
		got, err := ParseRelayAddr(raw)
		if err != nil || got.String() != want {
			t.Errorf("ParseRelayAddr(%q) = %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "10.8.0.1", "relay.example:8443", "localhost:8443", "8.8.8.8:443", "10.8.0.1:0",
		"10.8.0.1:99999", "[2001:db8::1]:443", "[fe80::1%eth0]:443", "169.254.1.1:443", "0.0.0.0:443", "https://10.8.0.1:8443"} {
		if got, err := ParseRelayAddr(raw); err == nil {
			t.Errorf("ParseRelayAddr(%q) = %v，应报错", raw, got)
		}
	}
}

// 走中转的主机名单（中转那边的放行名单要和它一致）：开发者平台接口、登录服务、登录服务记着的产品主机；文件服务器不在里面。
func TestRelayHosts(t *testing.T) {
	want := []string{"mc-launcher.webapp.163.com", "dl.reg.163.com", "mcdev.webapp.163.com"}
	if got := RelayHosts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RelayHosts = %v", got)
	}
	got := RelayHosts()
	got[0] = "x"
	if RelayHosts()[0] != apiHost {
		t.Fatal("RelayHosts 应返回副本")
	}
	for _, h := range append(ProbeFileHosts, "x19.fp.ps.netease.com", "passport.126.com") {
		if slices.Contains(RelayHosts(), h) {
			t.Fatalf("%s 不该走中转", h)
		}
	}
}

// ───────────────────────── 假网易、假中转 ─────────────────────────

// testPKI 是一个自建的根证书和它签的服务器证书（主机名 names）。
func testPKI(t *testing.T, names ...string) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "测试根证书"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return pool, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// recorder 记下读到的字节。
type recorder struct {
	io.Reader
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *recorder) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.mu.Lock()
	r.buf.Write(p[:n])
	r.mu.Unlock()
	return n, err
}

func (r *recorder) take() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := bytes.Clone(r.buf.Bytes())
	r.buf.Reset()
	return out
}

// fakeNetease 是带 TLS 的假网易：只说 HTTP/1.1，每个请求回 404，记下每个请求的原始字节和建过几条连接。
type fakeNetease struct {
	ln    net.Listener
	mu    sync.Mutex
	raw   [][]byte
	conns int
}

func newFakeNetease(t *testing.T, cert tls.Certificate) *fakeNetease {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNetease{ln: ln}
	t.Cleanup(func() { ln.Close() })
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns++
			f.mu.Unlock()
			go f.serve(tls.Server(c, cfg))
		}
	}()
	return f
}

func (f *fakeNetease) serve(c *tls.Conn) {
	defer c.Close()
	rec := &recorder{Reader: c}
	br := bufio.NewReader(rec)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		f.mu.Lock()
		f.raw = append(f.raw, rec.take())
		f.mu.Unlock()
		if _, err := io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 2\r\n\r\nno"); err != nil {
			return
		}
	}
}

func (f *fakeNetease) last() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.raw) == 0 {
		return nil
	}
	return f.raw[len(f.raw)-1]
}

func (f *fakeNetease) connCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns
}

// swallowWrites 在偷看 ClientHello 时吞掉 crypto/tls 要回的告警（连接要原样转给后面）。
type swallowWrites struct {
	io.Reader
	net.Conn
}

func (s swallowWrites) Read(p []byte) (int, error)  { return s.Reader.Read(p) }
func (s swallowWrites) Write(p []byte) (int, error) { return len(p), nil }

// fakeRelay 是按 SNI 转发、不解密的假中转（同 deploy/relay 的 nginx stream）：只放行 RelayHosts，把连接原样接到 backend。
// 记下看到的 SNI 和客户端发来的全部字节。
type fakeRelay struct {
	ln   net.Listener
	mu   sync.Mutex
	snis []string
	seen bytes.Buffer
}

func newFakeRelay(t *testing.T, backend string) *fakeRelay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRelay{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go r.handle(c, backend)
		}
	}()
	return r
}

func (r *fakeRelay) handle(c net.Conn, backend string) {
	defer c.Close()
	rec := &recorder{Reader: c}
	var sni string
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = tls.Server(swallowWrites{Reader: rec, Conn: c}, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		sni = h.ServerName
		return nil, errors.New("只偷看 SNI")
	}}).Handshake()
	_ = c.SetReadDeadline(time.Time{})
	hello := rec.take()
	r.mu.Lock()
	r.snis = append(r.snis, sni)
	r.seen.Write(hello)
	r.mu.Unlock()
	if !slices.Contains(RelayHosts(), sni) {
		return
	}
	b, err := net.Dial("tcp", backend)
	if err != nil {
		return
	}
	defer b.Close()
	if _, err := b.Write(hello); err != nil {
		return
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := c.Read(buf)
			if n > 0 {
				r.mu.Lock()
				r.seen.Write(buf[:n])
				r.mu.Unlock()
				if _, werr := b.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				b.Close()
				return
			}
		}
	}()
	_, _ = io.Copy(c, b)
}

func (r *fakeRelay) state() ([]string, []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.snis), bytes.Clone(r.seen.Bytes())
}

// testEgress 组一个出口：真实主机名（接口、登录、产品主机、文件服务器）的 443 拨到假网易，中转地址拨到假中转，别的一律拒绝
// （不连外网）。记下每次拨的地址。
type dialLog struct {
	mu    sync.Mutex
	addrs []string
}

func (d *dialLog) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.addrs)
}

func testEgress(t *testing.T, relay netip.AddrPort, roots *x509.CertPool, backend string) (*Egress, *dialLog) {
	t.Helper()
	e := NewEgress(relay)
	log := &dialLog{}
	e.TLSConfig = &tls.Config{RootCAs: roots}
	e.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		log.mu.Lock()
		log.addrs = append(log.addrs, addr)
		log.mu.Unlock()
		var d net.Dialer
		switch {
		case relay.IsValid() && addr == relay.String():
			return d.DialContext(ctx, network, addr)
		case strings.HasSuffix(addr, ":443"):
			return d.DialContext(ctx, network, backend)
		}
		return nil, errors.New("测试里不连外网：" + addr)
	}
	return e, log
}

func get(t *testing.T, rt http.RoundTripper, rawURL string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "NTES_SESS=secret-cookie-value")
	req.Header.Set("User-Agent", DefaultUserAgent)
	resp, err := (&http.Client{Transport: rt, Timeout: 10 * time.Second}).Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return resp, err
}

// ───────────────────────── 测试 ─────────────────────────

// 经中转时：假网易收到的请求和直连时逐字节一样；假中转只看到 SNI 和密文（看不到路径、Cookie）；拨的是中转的地址。名单外的主机
// （文件服务器）照样直连。证书的主机名不对时连接失败（*RelayError，不回退直连）。最近的成败记在 Status 里。
func TestEgressRelayKeepsTLS(t *testing.T) {
	roots, cert := testPKI(t, apiHost, ursProductHost, "fp.ps.netease.com") // 故意不含 dl.reg.163.com
	ne := newFakeNetease(t, cert)
	relay := newFakeRelay(t, ne.ln.Addr().String())
	relayAddr := netip.MustParseAddrPort(relay.ln.Addr().String())
	e, log := testEgress(t, relayAddr, roots, ne.ln.Addr().String())
	target := "https://" + apiHost + "/users/me?x=1"

	if resp, err := get(t, e, target); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("直连：%v %v", resp, err)
	}
	direct := ne.last()
	if !bytes.Contains(direct, []byte("GET /users/me?x=1 HTTP/1.1")) || !bytes.Contains(direct, []byte("secret-cookie-value")) {
		t.Fatalf("直连时假网易收到的：%q", direct)
	}
	if got := log.list(); !reflect.DeepEqual(got, []string{apiHost + ":443"}) {
		t.Fatalf("直连拨的：%v", got)
	}

	if err := e.SetMode(EgressRelay); err != nil {
		t.Fatal(err)
	}
	if resp, err := get(t, e, target); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("经中转：%v %v", resp, err)
	}
	if via := ne.last(); !bytes.Equal(via, direct) {
		t.Fatalf("经中转时假网易收到的和直连时不一样：\n%q\n%q", via, direct)
	}
	snis, seen := relay.state()
	if !reflect.DeepEqual(snis, []string{apiHost}) || len(seen) == 0 {
		t.Fatalf("中转看到的 SNI：%v", snis)
	}
	for _, plain := range []string{"secret-cookie-value", "/users/me", "NTES_SESS", "HTTP/1.1"} {
		if bytes.Contains(seen, []byte(plain)) {
			t.Fatalf("中转看到了明文 %q", plain)
		}
	}
	if got := log.list(); got[len(got)-1] != relayAddr.String() {
		t.Fatalf("经中转拨的：%v", got)
	}
	if st := e.Status(); st.Mode != EgressRelay || st.LastOKAt.IsZero() || !st.LastFailAt.IsZero() || st.RelayAddr != relayAddr.String() {
		t.Fatalf("现状：%+v", st)
	}

	// 名单外的主机（文件服务器）经中转时照样直连。
	if _, err := get(t, e, "https://fp.ps.netease.com/file/a.png"); err != nil {
		t.Fatalf("文件服务器：%v", err)
	}
	if got := log.list(); got[len(got)-1] != "fp.ps.netease.com:443" {
		t.Fatalf("文件服务器拨的：%v", got)
	}
	if snis, _ := relay.state(); len(snis) != 1 {
		t.Fatalf("文件服务器不该经中转：%v", snis)
	}

	// 证书的主机名不对（假网易的证书里没有 dl.reg.163.com）：握手失败，错误说明经中转，没有回退直连。
	before := len(log.list())
	_, err := get(t, e, "https://"+ursHost+"/dl/zj/mail/ini")
	var re *RelayError
	var certErr *tls.CertificateVerificationError
	if !errors.As(err, &re) || !errors.As(err, &certErr) || !strings.Contains(err.Error(), "经中转连接网易失败") {
		t.Fatalf("证书不对：%v", err)
	}
	if got := log.list()[before:]; len(got) != 1 || got[0] != relayAddr.String() {
		t.Fatalf("不该回退直连：%v", got)
	}
	if st := e.Status(); st.LastFailAt.IsZero() || !strings.Contains(st.LastFailReason, "经中转连接网易失败") {
		t.Fatalf("失败没记下：%+v", st)
	}
}

// 经中转时中转连不上：失败（可区分），不回退直连；netReason 带上"经中转"。
func TestEgressRelayDownDoesNotFallBack(t *testing.T) {
	roots, cert := testPKI(t, apiHost)
	ne := newFakeNetease(t, cert)
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayAddr := netip.MustParseAddrPort(dead.Addr().String())
	dead.Close()
	e, log := testEgress(t, relayAddr, roots, ne.ln.Addr().String())
	if err := e.SetMode(EgressRelay); err != nil {
		t.Fatal(err)
	}
	_, err = get(t, e, "https://"+apiHost+"/x")
	var re *RelayError
	if !errors.As(err, &re) {
		t.Fatalf("应是经中转的失败：%v", err)
	}
	if !strings.HasPrefix(netReason(re), "经中转连接网易失败：") {
		t.Fatalf("netReason：%s", netReason(re))
	}
	for _, a := range log.list() {
		if a != relayAddr.String() {
			t.Fatalf("回退了直连：%v", log.list())
		}
	}
	if ne.connCount() != 0 {
		t.Fatal("假网易不该收到连接")
	}
	if got := netReason(&RelayError{Err: context.DeadlineExceeded}); got != "经中转连接网易失败：请求超时" {
		t.Fatalf("超时：%s", got)
	}

	// 中转不回话（隧道断了，拨号一直挂着）：在拨中转的超时上失败，错误还是经中转的（不等到客户端的总超时、变成看不出来的"请求超时"）。
	hang := NewEgress(relayAddr)
	hang.RelayDialTimeout = 50 * time.Millisecond
	hang.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := hang.SetMode(EgressRelay); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://"+apiHost+"/x", nil)
	start := time.Now()
	_, err = (&http.Client{Transport: hang, Timeout: 5 * time.Second}).Do(req)
	if !errors.As(err, &re) || netReason(re) != "经中转连接网易失败：请求超时" || time.Since(start) > 3*time.Second {
		t.Fatalf("拨中转超时：%v（%v）", err, time.Since(start))
	}
}

// 切换出口立即生效，旧出口的连接不再复用：直连两次只建一条连接；切到中转之后新建（经中转）；再切回直连又新建（原来那条空闲的
// 直连已经关掉）。没配置中转时改不成 relay；不认识的取值报错。
func TestEgressSwitchDropsOldConnections(t *testing.T) {
	roots, cert := testPKI(t, apiHost)
	ne := newFakeNetease(t, cert)
	relay := newFakeRelay(t, ne.ln.Addr().String())
	relayAddr := netip.MustParseAddrPort(relay.ln.Addr().String())
	clock := time.Unix(1_800_000_000, 0)
	e, log := testEgress(t, relayAddr, roots, ne.ln.Addr().String())
	e.Now = func() time.Time { return clock }
	target := "https://" + apiHost + "/x"
	for range 2 {
		if _, err := get(t, e, target); err != nil {
			t.Fatal(err)
		}
	}
	if ne.connCount() != 1 || len(log.list()) != 1 {
		t.Fatalf("直连应复用同一条连接：%d 条，拨了 %v", ne.connCount(), log.list())
	}
	if !e.SwitchedAt().IsZero() || e.SwitchedWithin(time.Hour) {
		t.Fatal("还没切换过")
	}
	if err := e.SetMode(EgressRelay); err != nil {
		t.Fatal(err)
	}
	if !e.SwitchedWithin(10*time.Minute) || !e.SwitchedAt().Equal(clock) {
		t.Fatal("刚切换过")
	}
	if _, err := get(t, e, target); err != nil {
		t.Fatal(err)
	}
	if ne.connCount() != 2 || log.list()[1] != relayAddr.String() {
		t.Fatalf("切到中转应新建连接：%d 条，拨了 %v", ne.connCount(), log.list())
	}
	if err := e.SetMode(EgressDirect); err != nil {
		t.Fatal(err)
	}
	if _, err := get(t, e, target); err != nil {
		t.Fatal(err)
	}
	if ne.connCount() != 3 || log.list()[2] != apiHost+":443" {
		t.Fatalf("切回直连应新建连接：%d 条，拨了 %v", ne.connCount(), log.list())
	}
	clock = clock.Add(11 * time.Minute)
	if e.SwitchedWithin(10 * time.Minute) {
		t.Fatal("切换已经过了 10 分钟")
	}
	if err := e.SetMode("tor"); err == nil {
		t.Fatal("不认识的出口应报错")
	}
	// 启动时按存着的设置设定出口不算切换。
	boot := NewEgress(relayAddr)
	if err := boot.InitMode(EgressRelay); err != nil || boot.Mode() != EgressRelay || !boot.SwitchedAt().IsZero() {
		t.Fatalf("InitMode：%v", err)
	}
	plain := NewEgress(netip.AddrPort{})
	if err := plain.InitMode(EgressRelay); !errors.Is(err, ErrRelayNotConfigured) {
		t.Fatalf("没配置中转：%v", err)
	}
	if err := plain.SetMode(EgressRelay); !errors.Is(err, ErrRelayNotConfigured) || plain.Mode() != EgressDirect || plain.RelayConfigured() {
		t.Fatalf("没配置中转：%v", err)
	}
}

// 探测：直连、经中转各发一个不带任何凭据的请求（没有 Cookie），量出耗时；没配置中转时只测直连；中转不通时那一条失败、带原因。
func TestEgressProbe(t *testing.T) {
	roots, cert := testPKI(t, apiHost)
	ne := newFakeNetease(t, cert)
	relay := newFakeRelay(t, ne.ln.Addr().String())
	relayAddr := netip.MustParseAddrPort(relay.ln.Addr().String())
	e, _ := testEgress(t, relayAddr, roots, ne.ln.Addr().String())
	res := e.Probe(context.Background(), 5*time.Second)
	if len(res) != 2 || res[0].Egress != EgressDirect || res[1].Egress != EgressRelay {
		t.Fatalf("探测：%+v", res)
	}
	for _, r := range res {
		if !r.OK || r.Status != http.StatusNotFound || r.Millis < 0 || r.Error != "" {
			t.Fatalf("%s：%+v", r.Egress, r)
		}
	}
	ne.mu.Lock()
	raws := slices.Clone(ne.raw)
	ne.mu.Unlock()
	if len(raws) != 2 {
		t.Fatalf("假网易收到 %d 个请求", len(raws))
	}
	for _, raw := range raws {
		if bytes.Contains(bytes.ToLower(raw), []byte("cookie")) || !bytes.HasPrefix(raw, []byte("GET "+probePath+" HTTP/1.1")) {
			t.Fatalf("探测请求：%q", raw)
		}
	}
	if e.Mode() != EgressDirect || !e.Status().LastOKAt.IsZero() {
		t.Fatal("探测不改出口、不记成败")
	}
	// 没配置中转：只测直连。
	solo, _ := testEgress(t, netip.AddrPort{}, roots, ne.ln.Addr().String())
	if res := solo.Probe(context.Background(), 5*time.Second); len(res) != 1 || res[0].Egress != EgressDirect || !res[0].OK {
		t.Fatalf("没配置中转只测直连：%+v", res)
	}

	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := netip.MustParseAddrPort(dead.Addr().String())
	dead.Close()
	e2, _ := testEgress(t, deadAddr, roots, ne.ln.Addr().String())
	res = e2.Probe(context.Background(), 5*time.Second)
	if !res[0].OK || res[1].OK || !strings.HasPrefix(res[1].Error, "经中转连接网易失败") {
		t.Fatalf("中转不通：%+v", res)
	}
}
