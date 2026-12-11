package netease

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// 连网易的出口：直连，或者经中转。
//
// 平台的虚拟机在境外，直连开发者平台的接口主机很慢；中转（国内的云主机，和虚拟机之间有 WireGuard 隧道）到同一台主机只要几毫秒。
// 中转那一侧在隧道地址上监听一个端口，按 TLS 的 SNI 把连接原样转发到真实主机的 443，不解密，只放行 RelayHosts 里的主机名。
// 所以这一侧要做的只是：经中转时把这些主机的 TCP 连接拨到中转的地址，TLS 照常和真实主机握手（SNI、证书校验都用真实主机名，
// 由 http.Transport 按请求地址填）——端到端加密不变，中转看不到 Cookie。
//
//   - 名单外的主机永远直连：文件服务器（ProbeFileHosts、读回来的图片所在的主机），登录回复 nextUrls 里别的网易域名；
//   - 经中转时中转连不上就是失败（*RelayError，"经中转连接网易失败"），不偷偷改走直连：出口在两地之间来回跳比失败更糟；
//   - 切换立即生效：换一个新的 http.Transport，旧的空闲连接关掉，旧出口的长连接不会再被用到。

// 出口（设置 netease.connection 的 egress）。取值是对外约定，不能改。
const (
	EgressDirect = "direct"
	EgressRelay  = "relay"
)

// relayHosts 是经中转时改拨到中转的主机：开发者平台接口、登录服务，和登录服务记着的产品主机（登录回复的 nextUrls 可能指到它）。
// 中转那边的放行名单要和它一致。只在这里增删。
var relayHosts = [...]string{apiHost, ursHost, ursProductHost}

// RelayHosts 返回经中转时改拨到中转的主机名（副本）。
func RelayHosts() []string { return slices.Clone(relayHosts[:]) }

// relayed 判断发往 u 的请求经中转时要不要拨到中转：https、默认端口、主机在 relayHosts 里。
func relayed(u *url.URL) bool {
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	return slices.Contains(relayHosts[:], canonicalHost(u))
}

// cgnat 是运营商级 NAT 的网段（100.64.0.0/10）：Tailscale、一些隧道用它。
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// ParseRelayAddr 检查中转地址（环境变量 ARRIS_NETEASE_RELAY）：IP:端口，不能是主机名；IP 只能是内网或隧道地址（10/8、
// 172.16/12、192.168/16、100.64/10、IPv6 的 fc00::/7、回环）。这条连接上跑的是带 Cookie 的 TLS，虽然端到端加密，也不该
// 指到公网上的别人那里。
func ParseRelayAddr(raw string) (netip.AddrPort, error) {
	raw = strings.TrimSpace(raw)
	ap, err := netip.ParseAddrPort(raw)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("中转地址要写成 IP:端口（如 10.8.0.1:8443），不能是主机名：%q", raw)
	}
	addr := ap.Addr().Unmap()
	if ap.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("中转地址的端口不对：%q", raw)
	}
	if addr.Zone() != "" || !(addr.IsPrivate() || addr.IsLoopback() || cgnat.Contains(addr)) {
		return netip.AddrPort{}, fmt.Errorf("中转地址只能是内网或隧道地址（10/8、172.16/12、192.168/16、100.64/10、fc00::/7、回环）：%q", raw)
	}
	return netip.AddrPortFrom(addr, ap.Port()), nil
}

// ErrRelayNotConfigured：没有配置中转地址，不能改成经中转。
var ErrRelayNotConfigured = errors.New("没有配置中转地址（ARRIS_NETEASE_RELAY）")

// RelayError 是经中转连接网易失败（中转连不上、中转那边没放行、经中转的 TLS 握手失败……）。不回退直连。
type RelayError struct{ Err error }

func (e *RelayError) Error() string { return "经中转连接网易失败：" + e.Err.Error() }
func (e *RelayError) Unwrap() error { return e.Err }

// Egress 是连网易的出口，实现 http.RoundTripper：交给 Client.HTTP 的 Transport。可以被多个 goroutine 同时使用；Dial、TLSConfig、
// Now 在第一次使用前设好。
type Egress struct {
	// Dial 实际拨号（测试里换成拨到本机的假服务器）；nil 时用 net.Dialer（同 http.DefaultTransport 的超时）。
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLSConfig 是握手的设置（测试里换 RootCAs）；nil 时用系统的。不要设 ServerName：每个请求按真实主机名填。
	TLSConfig *tls.Config
	Now       func() time.Time
	// RelayDialTimeout 是经中转时拨中转最多等多久；0 = 10 秒。比客户端的总超时（30 秒）短：隧道断了时先在这里失败，错误还是
	// *RelayError（"经中转连接网易失败：请求超时"），不会变成 http.Client 自己的"请求超时"、看不出是经中转。
	RelayDialTimeout time.Duration

	relay netip.AddrPort // 无效 = 没配置中转

	mu         sync.Mutex
	mode       string
	transport  *http.Transport // 当前出口的；nil 时第一次用到再建
	switchedAt time.Time
	health     map[string]*egressHealth // 各出口最近的成败（只在内存里）
}

type egressHealth struct {
	okAt, failAt time.Time
	reason       string
}

// NewEgress 返回直连的出口；relay 是中转地址（ParseRelayAddr 的结果），无效时没有"经中转"这个选项。
func NewEgress(relay netip.AddrPort) *Egress {
	return &Egress{relay: relay, mode: EgressDirect, health: map[string]*egressHealth{}}
}

func (e *Egress) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// RelayConfigured 判断配置了中转地址。
func (e *Egress) RelayConfigured() bool { return e.relay.IsValid() }

// RelayAddr 是中转地址（IP:端口）；没配置时为空串。
func (e *Egress) RelayAddr() string {
	if !e.relay.IsValid() {
		return ""
	}
	return e.relay.String()
}

// Mode 是现在的出口（EgressDirect 或 EgressRelay）。
func (e *Egress) Mode() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mode
}

// SetMode 切换出口，立即生效：之后的请求按新出口建连接，旧出口的空闲连接关掉（正在用的那几个用完就扔，不会再被取用），
// 记下切换的时刻（SwitchedAt）。没配置中转时改成 EgressRelay 回答 ErrRelayNotConfigured；不认识的取值报错。和现在一样时
// 什么都不做。
func (e *Egress) SetMode(mode string) error { return e.setMode(mode, true) }

// InitMode 同 SetMode，但不算切换（不记 SwitchedAt）：启动时按存着的设置设定出口用它——重启不是换出口。
func (e *Egress) InitMode(mode string) error { return e.setMode(mode, false) }

func (e *Egress) setMode(mode string, mark bool) error {
	switch mode {
	case EgressDirect:
	case EgressRelay:
		if !e.RelayConfigured() {
			return ErrRelayNotConfigured
		}
	default:
		return fmt.Errorf("不认识的出口 %q", mode)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if mode == e.mode {
		return nil
	}
	old := e.transport
	e.mode, e.transport = mode, nil
	if mark {
		e.switchedAt = e.now()
	}
	if old != nil {
		old.CloseIdleConnections()
	}
	return nil
}

// SwitchedAt 是最近一次切换出口的时刻；启动以来没切换过时为零值。
func (e *Egress) SwitchedAt() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.switchedAt
}

// SwitchedWithin 判断最近 d 以内切换过出口（切换后登录失效的日志、审计带个标记）。
func (e *Egress) SwitchedWithin(d time.Duration) bool {
	at := e.SwitchedAt()
	return !at.IsZero() && e.now().Sub(at) < d
}

// EgressStatus 是出口的现状：现在的出口、中转配没配置，以及最近一次经现在的出口连网易接口、登录服务成功 / 失败的时刻和简短原因
// （只在内存里，重启清零；连得上、拿到 HTTP 回复就算成功，不管状态码）。
type EgressStatus struct {
	Mode            string
	RelayConfigured bool
	RelayAddr       string
	SwitchedAt      time.Time
	LastOKAt        time.Time
	LastFailAt      time.Time
	LastFailReason  string
}

// Status 返回出口的现状。
func (e *Egress) Status() EgressStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := EgressStatus{Mode: e.mode, RelayConfigured: e.relay.IsValid(), RelayAddr: e.RelayAddr(), SwitchedAt: e.switchedAt}
	if h := e.health[e.mode]; h != nil {
		st.LastOKAt, st.LastFailAt, st.LastFailReason = h.okAt, h.failAt, h.reason
	}
	return st
}

func (e *Egress) note(mode string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	h := e.health[mode]
	if h == nil {
		h = &egressHealth{}
		e.health[mode] = h
	}
	if err == nil {
		h.okAt = e.now()
		return
	}
	h.failAt, h.reason = e.now(), truncateRunes(netReason(err), 200)
}

func (e *Egress) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if e.Dial != nil {
		return e.Dial(ctx, network, addr)
	}
	d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, network, addr)
}

// newTransport 建一个按出口 mode 拨号的 Transport（其余同 http.DefaultTransport）。经中转的：RelayHosts 的 443 拨到中转的地址，
// 别的照常；不用环境变量里的代理（中转就是代理）。TLS 由 Transport 按请求地址的主机名握手。
func (e *Egress) newTransport(mode string) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if mode == EgressRelay {
		t.Proxy = nil
		relay := e.relay.String()
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, port, err := net.SplitHostPort(addr); err == nil && port == "443" &&
				slices.Contains(relayHosts[:], strings.ToLower(strings.TrimSuffix(host, "."))) {
				timeout := e.RelayDialTimeout
				if timeout <= 0 {
					timeout = 10 * time.Second
				}
				dctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel() // 连上以后 ctx 到期不影响连接（net.Dialer 的约定）
				return e.dial(dctx, network, relay)
			}
			return e.dial(ctx, network, addr)
		}
	} else {
		t.DialContext = e.dial
	}
	if e.TLSConfig != nil {
		t.TLSClientConfig = e.TLSConfig.Clone()
	}
	return t
}

func (e *Egress) current() (*http.Transport, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.transport == nil {
		e.transport = e.newTransport(e.mode)
	}
	return e.transport, e.mode
}

// RoundTrip 按现在的出口发出请求。发往 RelayHosts 的请求记下成败（Status）；经中转失败的包成 *RelayError。
func (e *Egress) RoundTrip(req *http.Request) (*http.Response, error) {
	t, mode := e.current()
	resp, err := t.RoundTrip(req)
	if !relayed(req.URL) {
		return resp, err
	}
	if err != nil && mode == EgressRelay {
		err = &RelayError{Err: err}
	}
	e.note(mode, err)
	return resp, err
}

// CloseIdleConnections 关掉现在这个出口的空闲连接。
func (e *Egress) CloseIdleConnections() {
	e.mu.Lock()
	t := e.transport
	e.mu.Unlock()
	if t != nil {
		t.CloseIdleConnections()
	}
}

// ProbeResult 是测一条出口的结果。
type ProbeResult struct {
	Egress string // EgressDirect 或 EgressRelay
	OK     bool   // 连上了、拿到了 HTTP 回复（不管状态码：探测的路径本来就不存在）
	Status int    // HTTP 状态码；没拿到回复时为 0
	Millis int64  // 从发起到拿到回复头（含新建 TCP 和 TLS 握手）
	Error  string // 失败的简短原因
}

// probePath 是探测时取的路径：开发者平台接口上不存在的公开路径（回 404 也算连通）。
const probePath = "/arris-egress-probe"

// EgressProbeURL 是 Probe 取的地址。
const EgressProbeURL = "https://" + apiHost + probePath

// Probe 分别经直连和经中转（配置了的话）各发一个 GET 到开发者平台接口主机上一个不存在的路径，量从发起到拿到回复头的耗时，
// 给管理员切换出口前后对比。每条都用新建的连接（含 TCP 和 TLS 握手，同切换后第一次请求的情形）；不带任何凭据（没有 Cookie、
// 不经账号的队列），只带 User-Agent。每条最多等 timeout。
func (e *Egress) Probe(ctx context.Context, timeout time.Duration) []ProbeResult {
	modes := []string{EgressDirect}
	if e.RelayConfigured() {
		modes = append(modes, EgressRelay)
	}
	out := make([]ProbeResult, 0, len(modes))
	for _, mode := range modes {
		out = append(out, e.probeOne(ctx, mode, timeout))
	}
	return out
}

func (e *Egress) probeOne(ctx context.Context, mode string, timeout time.Duration) ProbeResult {
	r := ProbeResult{Egress: mode}
	t := e.newTransport(mode)
	defer t.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, EgressProbeURL, nil)
	if err != nil {
		r.Error = "请求地址无效"
		return r
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Accept", "*/*")
	start := time.Now()
	resp, err := t.RoundTrip(req)
	r.Millis = time.Since(start).Milliseconds()
	if err != nil {
		if mode == EgressRelay {
			err = &RelayError{Err: err}
		}
		r.Error = truncateRunes(netReason(err), 200)
		return r
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	r.OK, r.Status = true, resp.StatusCode
	return r
}
