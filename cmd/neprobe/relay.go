package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"arris/internal/netease"
)

// relayEnv 是中转地址的环境变量（和平台 serve 读的是同一个）。
const relayEnv = "ARRIS_NETEASE_RELAY"

// viaRelayFlag 让这次运行经中转连网易（平台"连网易的设置"里的 relay）：开发者平台接口、登录服务这几台主机
// （netease.RelayHosts）的连接拨到中转地址，TLS 照常和真实主机握手；文件服务器照样直连。默认直连。所有模式（Cookie、登录、
// 订单号重复、作品、收益、写探测）都认它，同一次运行里的请求都走同一个出口。
const viaRelayFlag = "--via-relay"

// takeViaRelay 从参数里取出 --via-relay（也认 -via-relay，可以放在任何位置）：有的话把 a.newClient 换成经中转的。
// 没设 ARRIS_NETEASE_RELAY、或者它的值不对时说明原因、返回 exitUsage，一个请求都不发。
func (a *app) takeViaRelay(args []string) ([]string, int, bool) {
	via := false
	args = slices.DeleteFunc(slices.Clone(args), func(s string) bool {
		if s == viaRelayFlag || s == "-via-relay" {
			via = true
			return true
		}
		return false
	})
	if !via {
		return args, exitOK, true
	}
	raw := strings.TrimSpace(a.getenv(relayEnv))
	if raw == "" {
		fmt.Fprintln(a.stderr, viaRelayFlag+" 要先设环境变量 "+relayEnv+"（中转地址，IP:端口，如 10.8.0.1:8443）。")
		return nil, exitUsage, false
	}
	addr, err := netease.ParseRelayAddr(raw)
	if err != nil {
		fmt.Fprintln(a.stderr, "环境变量 "+relayEnv+" 不对："+err.Error())
		return nil, exitUsage, false
	}
	eg := netease.NewEgress(addr)
	if err := eg.SetMode(netease.EgressRelay); err != nil {
		fmt.Fprintln(a.stderr, err.Error())
		return nil, exitUsage, false
	}
	base := a.newClient
	a.newClient = func() *netease.Client {
		c := base()
		hc := http.Client{}
		if c.HTTP != nil {
			hc = *c.HTTP
		}
		hc.Transport = eg
		c.HTTP = &hc
		return c
	}
	fmt.Fprintf(a.stderr, "经中转 %s 连网易（%s；文件服务器照样直连）。\n", eg.RelayAddr(), strings.Join(netease.RelayHosts(), "、"))
	return args, exitOK, true
}
