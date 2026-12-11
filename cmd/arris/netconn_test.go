package main

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/config"
	"arris/internal/db/dbtest"
	"arris/internal/netease"
)

// 启动时给账号管理器的客户端接上出口、应用存着的连网易的设置；存的是经中转、这次没配置中转时按直连并记错误日志（不拒绝启动）；
// 出口刚切换过时会话失效的事件带标记。
func TestStartNeteaseConnection(t *testing.T) {
	conn := dbtest.New(t)
	ctx := context.Background()
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	if _, err := conn.Exec(`INSERT INTO settings (key, value, updated_at) VALUES ('netease.connection', '{"egress":"relay","min_interval_ms":1500}', 0)`); err != nil {
		t.Fatal(err)
	}

	// 没配置中转：按直连，间隔照常应用，记一条错误日志。
	mgr := accounts.New(conn, nil, netease.NewClient())
	c, err := startNeteaseConnection(ctx, conn, config.Config{}, mgr, log)
	if err != nil {
		t.Fatal(err)
	}
	eg, ok := mgr.Client.HTTP.Transport.(*netease.Egress)
	if !ok || eg != c.Egress || eg.Mode() != netease.EgressDirect || mgr.MinInterval != 1500*time.Millisecond {
		t.Fatalf("%T %v", mgr.Client.HTTP.Transport, mgr.MinInterval)
	}
	if out := logs.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "ARRIS_NETEASE_RELAY") {
		t.Fatalf("%s", out)
	}
	if mgr.EgressSwitched == nil || mgr.EgressSwitched() {
		t.Fatal("启动时不算切换过")
	}

	// 配置了中转：经中转。
	mgr2 := accounts.New(conn, nil, netease.NewClient())
	cfg := config.Config{NeteaseRelay: netip.MustParseAddrPort("10.8.0.1:8443")}
	c2, err := startNeteaseConnection(ctx, conn, cfg, mgr2, log)
	if err != nil || c2.Egress.Mode() != netease.EgressRelay || c2.Egress.RelayAddr() != "10.8.0.1:8443" {
		t.Fatalf("%v", err)
	}
	if mgr2.EgressSwitched() {
		t.Fatal("启动时按存着的设置设成经中转，不算切换（重启不是换出口）")
	}
	if _, _, err := c2.Update(ctx, func(s *accounts.ConnectionSettings) { s.Egress = netease.EgressDirect }, nil); err != nil {
		t.Fatal(err)
	}
	if !mgr2.EgressSwitched() || c2.Egress.Mode() != netease.EgressDirect {
		t.Fatal("改了出口算刚切换过")
	}
	if !strings.Contains(logs.String(), "egress=relay") {
		t.Fatalf("%s", logs.String())
	}
}

// 带 egress_switched 的事件：日志行带 egress_switched=true，审计详情里有这个键；不带的照旧。
func TestEventAuditMarksEgressSwitch(t *testing.T) {
	a, conn, logs := newTestEvents(t)
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 1, Label: "账号 1", Message: "网易登录已失效", At: 1_800_000_000,
		EgressSwitched: true})
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 2, Label: "账号 2", Message: "网易登录已失效", At: 1_800_000_001})
	a.stop()
	got := eventRows(t, conn)
	if len(got) != 2 || !strings.Contains(got[0], `"egress_switched":true`) || strings.Contains(got[1], "egress_switched") {
		t.Fatalf("%v", got)
	}
	if out := logs.String(); strings.Count(out, "egress_switched=true") != 1 {
		t.Fatalf("%s", out)
	}
}
