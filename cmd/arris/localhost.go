package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

// localHostGuard 是本机运行（arris local）才加的一层：只放行 Host 是本机的请求，别的回 421 bad_host。
//
// 本机运行前面没有 Caddy，平台自己直接对浏览器。没有对外地址时来源检查只看 Origin 和 Host 一致：DNS 重绑定的页面
// （attacker.example 先解析到攻击者、再解析到 127.0.0.1）发来的请求同源、连接从本机来，照样能过。核对 Host 就挡住它：
// 那种请求的 Host 是攻击者的域名。认的写法：IP 字面量（v4、v6，可以带端口；IP 由不得攻击者改解析）、localhost、
// 本机的主机名（os.Hostname，不分大小写）和它加 .local 的写法。serve 不加这一层：那边前面有 Caddy，只转发自己的站点名。
func localHostGuard(names map[string]bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHostAllowed(r.Host, names) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusMisdirectedRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code":   "bad_host",
				"detail": "本机运行只认本机的地址：用 IP、localhost 或这台电脑的主机名打开",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localHostNames 是本机的名字（小写）：主机名，和它加 .local 的写法（局域网里的 mDNS 名）。取不到主机名时只有空表。
func localHostNames() map[string]bool {
	names := map[string]bool{}
	h, err := os.Hostname()
	h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
	if err != nil || h == "" {
		return names
	}
	names[h] = true
	if !strings.HasSuffix(h, ".local") {
		names[h+".local"] = true
	}
	return names
}

// localHostAllowed 判断请求的 Host（可以带端口）是不是本机的写法。
func localHostAllowed(host string, names map[string]bool) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	} else if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if h == "" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	h = strings.ToLower(h)
	return h == "localhost" || names[h]
}
