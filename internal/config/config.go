// Package config 从环境变量读取运行配置。默认值都按"部署到线上"取，
// 本地调试脚本再显式放宽（例如 ARRIS_COOKIE_SECURE=0）。
package config

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"arris/internal/netease"
)

type Config struct {
	// DataDir 存放数据库、自动生成的密钥文件和备份。
	DataDir string
	// Listen 是 HTTP 监听地址。默认只听本机，由前面的 Caddy 提供 HTTPS。
	Listen string
	// FrontendDist 非空时从这个目录读前端文件，而不是用编译进程序的那份（开发、联调用）。这个模式下每个请求都从盘上读，
	// 重新构建前端之后刷新页面就是新的，不用重启服务。
	FrontendDist string
	// SecretKey 用来加密两步验证密钥、网易密码和 Cookie；为空时用 DataDir 下的 secret.key。
	SecretKey string
	// PublicOrigin 形如 https://arris.example.com；设置后，写请求的 Origin 必须与它一致。
	PublicOrigin string
	// CookieSecure 为真时会话 Cookie 带 Secure 标记和 __Host- 前缀。只有本地 HTTP 调试才关。
	CookieSecure bool
	// EnableDocs 为真时开放 /api/docs 和 /api/openapi.json。
	EnableDocs bool
	// TrustedProxies 是可以信任其 X-Forwarded-For 的反向代理地址。登录防爆破按来访 IP 计数，
	// 所以只有来自这些地址的请求才采用头里的 IP，否则任何人都能伪造来源。默认只信本机。
	TrustedProxies []netip.Prefix

	SessionIdle time.Duration // 无操作多久退出
	SessionMax  time.Duration // 一次登录最长有效期

	PasswordMinLength int
	// HashConcurrency 限制同时计算的密码哈希个数（每个要占 64 MiB 内存）。
	HashConcurrency int

	// 防爆破：窗口内的失败次数上限（见 internal/auth 的 Throttle）。
	LoginWindow             time.Duration
	LoginMaxFailuresPerUser int // 陌生设备，按用户名
	LoginMaxFailuresPerIP   int // 陌生设备，按来访地址（IPv6 按 /64）
	// LoginMaxFailuresPerDevice：带着"已识别设备"标记的登录只按这个标记自己的失败次数限制。
	LoginMaxFailuresPerDevice int
	// ReauthMaxFailures：已登录后的重新验证（改密码、两步验证的绑定、换绑、关闭等）按账号单独计数的上限。
	ReauthMaxFailures int
	// DeviceTTL：已识别设备的标记多久没用来成功登录就失效（每次成功登录顺延）。
	DeviceTTL time.Duration

	// FeishuTestBase 只用于测试：不为空时，通知发往飞书的请求改发到这个本机地址（如 http://127.0.0.1:18080），
	// 好在本机用假的飞书服务器走通整条路。serve 启动时检查它只能是本机地址（notify.CheckTestBase），并醒目地告警。
	FeishuTestBase string

	// NeteaseRelay 是连网易的中转地址（ARRIS_NETEASE_RELAY，IP:端口，如 10.8.0.1:8443；IP 只能是内网或隧道地址，见
	// netease.ParseRelayAddr）。没配置时是零值（IsValid 为假）：设置里改不成"经中转"。
	NeteaseRelay netip.AddrPort

	// ClientsDir 是平台带的命令行客户端所在的目录（ARRIS_CLIENTS_DIR）；空 = 平台自己的可执行文件所在目录下的 clients/
	// （发布包装在 /opt/arris/releases/<版本>/，客户端在它的 clients/，跟着版本目录走）。
	ClientsDir string
}

// Load 读取环境变量。格式不对的值直接报错，而不是悄悄用默认值。
func Load() (Config, error) {
	c := Config{
		DataDir:                   envStr("ARRIS_DATA_DIR", "data"),
		Listen:                    envStr("ARRIS_LISTEN", "127.0.0.1:8000"),
		FrontendDist:              envStr("ARRIS_FRONTEND_DIST", ""),
		SecretKey:                 os.Getenv("ARRIS_SECRET_KEY"),
		PublicOrigin:              strings.TrimRight(strings.TrimSpace(os.Getenv("ARRIS_PUBLIC_ORIGIN")), "/"),
		FeishuTestBase:            strings.TrimSpace(os.Getenv("ARRIS_FEISHU_TEST_BASE")),
		ClientsDir:                strings.TrimSpace(os.Getenv("ARRIS_CLIENTS_DIR")),
		LoginWindow:               15 * time.Minute,
		LoginMaxFailuresPerUser:   5,
		LoginMaxFailuresPerIP:     20,
		LoginMaxFailuresPerDevice: 5,
		ReauthMaxFailures:         5,
		DeviceTTL:                 60 * 24 * time.Hour,
	}
	var err error
	if c.CookieSecure, err = envBool("ARRIS_COOKIE_SECURE", true); err != nil {
		return c, err
	}
	if c.EnableDocs, err = envBool("ARRIS_ENABLE_DOCS", false); err != nil {
		return c, err
	}
	idleMinutes, err := envInt("ARRIS_SESSION_IDLE_MINUTES", 120, 1)
	if err != nil {
		return c, err
	}
	maxHours, err := envInt("ARRIS_SESSION_MAX_HOURS", 12, 1)
	if err != nil {
		return c, err
	}
	c.SessionIdle = time.Duration(idleMinutes) * time.Minute
	c.SessionMax = time.Duration(maxHours) * time.Hour
	if c.PasswordMinLength, err = envInt("ARRIS_PASSWORD_MIN_LENGTH", 12, 8); err != nil {
		return c, err
	}
	if c.HashConcurrency, err = envInt("ARRIS_HASH_CONCURRENCY", 2, 1); err != nil {
		return c, err
	}
	if c.DataDir, err = filepath.Abs(c.DataDir); err != nil {
		return c, err
	}
	if c.TrustedProxies, err = envPrefixes("ARRIS_TRUSTED_PROXIES", "127.0.0.1/32,::1/128"); err != nil {
		return c, err
	}
	if raw := strings.TrimSpace(os.Getenv("ARRIS_NETEASE_RELAY")); raw != "" {
		if c.NeteaseRelay, err = netease.ParseRelayAddr(raw); err != nil {
			return c, fmt.Errorf("环境变量 ARRIS_NETEASE_RELAY：%w", err)
		}
	}
	return c, nil
}

// IsTrustedProxy 判断直连过来的地址是不是受信任的反向代理。
func (c Config) IsTrustedProxy(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range c.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (c Config) DBPath() string        { return filepath.Join(c.DataDir, "arris.db") }
func (c Config) SecretKeyFile() string { return filepath.Join(c.DataDir, "secret.key") }

// SessionCookieName：__Host- 前缀要求 Cookie 带 Secure、Path=/ 且不设 Domain，
// 这样子域名和明文 HTTP 页面都无法覆盖它。
func (c Config) SessionCookieName() string {
	if c.CookieSecure {
		return "__Host-arris_session"
	}
	return "arris_session"
}

// DeviceCookieName 是"已识别设备"标记的 Cookie，前缀规则同会话 Cookie。
func (c Config) DeviceCookieName() string {
	if c.CookieSecure {
		return "__Host-arris_device"
	}
	return "arris_device"
}

func envStr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

func envBool(name string, def bool) (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	switch raw {
	case "":
		return def, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return def, fmt.Errorf("环境变量 %s 应为 1 或 0，实际是 %q", name, raw)
}

// envPrefixes 解析逗号分隔的 IP 或网段列表，例如 "127.0.0.1,10.8.0.0/24"。
func envPrefixes(name, def string) ([]netip.Prefix, error) {
	raw := envStr(name, def)
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(part); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("环境变量 %s 里的 %q 不是 IP 或网段", name, part)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func envInt(name string, def, min int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min {
		return def, fmt.Errorf("环境变量 %s 应为不小于 %d 的整数，实际是 %q", name, min, raw)
	}
	return n, nil
}
