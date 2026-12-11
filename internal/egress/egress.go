// Package egress 是平台替管理员往外发请求时的地址检查：只连公网地址，内网、本机、链路本地这类地址一律不连。
//
// 用在两处：飞书群机器人的 webhook（internal/notify），QQ 机器人的模糊指令识别要调的模型服务（internal/qqai）。
// 两处都是"管理员填一个地址，平台拿着凭据往那里发"：地址被人填错、DNS 被篡改时，不能变成从平台所在的网络里打内网。
//
// 检查在连接前做（net.Dialer.Control 拿到的是解析好的"IP:端口"），IPv4 映射的 IPv6 先还原；IPv6 地址里嵌着 IPv4 的
// （NAT64、6to4、Teredo、IPv4 兼容和转换地址）嵌着的那个也要是公网地址。PublicAddress 是两处共用的底线；模型服务另外
// 再挡文档、基准测试、保留这几段（Policy.Extra），飞书沿用底线（行为不变）。
package egress

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
)

// ErrBlocked：要连的地址是内网、本机这类地址（或者看不懂），没有连。
var ErrBlocked = errors.New("目标地址是内网或本机地址，未连接")

// PublicAddress 判断 ip 是不是能连的公网地址：不是本机、内网、链路本地、组播、未指定地址，也不是运营商级 NAT（100.64/10）
// 和"本网络"（0/8）这类不会是公网服务的地址。IPv6 地址里嵌着 IPv4 的（NAT64、6to4、Teredo、IPv4 兼容和转换地址），
// 嵌着的 IPv4 也要是公网地址：64:ff9b::10.0.0.1 经过 NAT64 连的就是内网的 10.0.0.1。
func PublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	for _, v4 := range embeddedIPv4(ip) {
		if !PublicAddress(v4) {
			return false
		}
	}
	return true
}

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("fec0::/10"),
	// 本地自用的 NAT64 前缀（RFC 8215）：前缀长度由各网络自定，嵌着的 IPv4 在哪几位说不准，整段不连。
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

var (
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")    // RFC 6052 众所周知的 NAT64 前缀：末 32 位是 IPv4
	sixToFourPrefix  = netip.MustParsePrefix("2002::/16")       // 6to4（RFC 3056）：第 16–47 位是 IPv4
	teredoPrefix     = netip.MustParsePrefix("2001::/32")       // Teredo（RFC 4380）：第 32–63 位是服务器，末 32 位取反是客户端
	compatPrefix     = netip.MustParsePrefix("::/96")           // IPv4 兼容地址（已废弃）：末 32 位是 IPv4
	translatedPrefix = netip.MustParsePrefix("::ffff:0:0:0/96") // IPv4 转换地址（SIIT）：末 32 位是 IPv4
)

// embeddedIPv4 是 IPv6 地址 ip 里嵌着的 IPv4 地址（没有时为空）。
func embeddedIPv4(ip netip.Addr) []netip.Addr {
	if !ip.Is6() {
		return nil
	}
	b := ip.As16()
	v4 := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{b[i], b[i+1], b[i+2], b[i+3]}) }
	switch {
	case nat64Prefix.Contains(ip), compatPrefix.Contains(ip), translatedPrefix.Contains(ip):
		return []netip.Addr{v4(12)}
	case sixToFourPrefix.Contains(ip):
		return []netip.Addr{v4(2)}
	case teredoPrefix.Contains(ip):
		client := netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return []netip.Addr{v4(4), client}
	}
	return nil
}

// GuardDial 是连接前的检查（net.Dialer.Control），只用底线（PublicAddress）：address 是解析好的"IP:端口"。
func GuardDial(_, address string, _ syscall.RawConn) error {
	return Policy{}.check(address)
}

// Policy 是在底线之上再多挡几段的检查。零值就是底线。
type Policy struct {
	Extra []netip.Prefix // 底线之外再挡的网段（IPv4 映射的 IPv6 先还原再比）
}

// Allowed 判断 ip 能不能连：过底线，并且不在 Extra 里。
func (p Policy) Allowed(ip netip.Addr) bool {
	if !PublicAddress(ip) {
		return false
	}
	ip = ip.Unmap()
	for _, x := range p.Extra {
		if x.Contains(ip) {
			return false
		}
	}
	return true
}

// Control 是 net.Dialer.Control：实际的套接字要连的"IP:端口"再检查一遍。
func (p Policy) Control(_, address string, _ syscall.RawConn) error {
	return p.check(address)
}

func (p Policy) check(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlocked
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !p.Allowed(ip) {
		return ErrBlocked
	}
	return nil
}
