package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
)

// 连网易的设置（出口、请求间隔）与可调的请求间隔。

// 改小、改大请求间隔都立即生效：下一个请求从上一个起按新间隔等；默认 2 秒；登录也算一次请求。
func TestSetMinIntervalAppliesToNextRequest(t *testing.T) {
	h := newHarness(t)
	if gap(h) != 2*time.Second || DefaultMinIntervalMS != 2000 {
		t.Fatalf("默认间隔：%v", gap(h))
	}
	id := h.withCookie("账号 1", "pasted-1")
	list := func() {
		t.Helper()
		if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
			t.Fatal(err)
		}
	}
	list()
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{2 * time.Second}) {
		t.Fatalf("默认等 2 秒：%v", got)
	}
	h.m.SetMinInterval(500 * time.Millisecond)
	list()
	list()
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}) {
		t.Fatalf("改小后等 0.5 秒：%v", got)
	}
	h.m.SetMinInterval(10 * time.Second)
	list()
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{10 * time.Second}) {
		t.Fatalf("改大后等 10 秒：%v", got)
	}
	// 隔得够久了不用等。
	h.clock.Advance(11 * time.Second)
	list()
	if got := h.clock.takeSleeps(); len(got) != 0 {
		t.Fatalf("隔够了不该等：%v", got)
	}
	// 检查登录状态同样按间隔排（登录的每一步也都是，见 login.go 的 throttle）。
	h.m.SetMinInterval(3 * time.Second)
	h.f.reset()
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{3 * time.Second}) {
		t.Fatalf("检查登录状态也按间隔：%v", got)
	}
}

// blockingClock 的 Sleep 一直等到放行（或 ctx 取消）；放行时时钟走过 d。
type blockingClock struct {
	*fakeClock
	asleep  chan time.Duration
	release chan struct{}
}

func (c *blockingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.asleep <- d
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.release:
		c.Advance(d)
		return nil
	}
}

// 正在等间隔的请求在间隔被改时马上按新间隔重算：改小了少等，改大了接着等；排在账号锁后面的轮到时按新间隔。取消等待照旧返回 ctx 的错误。
func TestSetMinIntervalWakesWaitingRequest(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	bc := &blockingClock{fakeClock: h.clock, asleep: make(chan time.Duration, 8), release: make(chan struct{})}
	h.m.Sleep = bc.Sleep
	h.m.SetMinInterval(10 * time.Second)
	h.clock.Advance(time.Minute) // 导入 Cookie 那一个请求早就过去了

	if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil { // 不用等
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { _, err := h.m.ListItems(h.ctx, id, "pe"); done <- err }()
	if d := <-bc.asleep; d != 10*time.Second {
		t.Fatalf("先按 10 秒等：%v", d)
	}
	go func() { _, err := h.m.ListItems(h.ctx, id, "pe"); done <- err }() // 排在账号锁后面
	h.m.SetMinInterval(500 * time.Millisecond)
	if d := <-bc.asleep; d != 500*time.Millisecond {
		t.Fatalf("改小后醒来按 0.5 秒重算：%v", d)
	}
	bc.release <- struct{}{}
	if d := <-bc.asleep; d != 500*time.Millisecond {
		t.Fatalf("排着的那个轮到时按 0.5 秒：%v", d)
	}
	h.m.SetMinInterval(4 * time.Second)
	if d := <-bc.asleep; d != 4*time.Second {
		t.Fatalf("改大后醒来接着等：%v", d)
	}
	bc.release <- struct{}{}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	// 取消等待：返回 ctx 的错误。
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _, err := h.m.ListItems(ctx, id, "pe"); done <- err }()
	<-bc.asleep
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// 并发改间隔、同时有请求在排队：不死锁、请求都完成，最后的间隔是最后一次改的。
func TestSetMinIntervalConcurrent(t *testing.T) {
	h := newHarness(t)
	ids := []int64{h.withCookie("账号 1", "pasted-1"), h.withCookie("账号 2", "pasted-2")}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if _, err := h.m.ListItems(h.ctx, ids[i%2], "pe"); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { h.m.SetMinInterval(time.Duration(500+i*100) * time.Millisecond) })
	}
	wg.Wait()
	h.m.SetMinInterval(700 * time.Millisecond)
	for range 2 {
		h.clock.takeSleeps()
		if _, err := h.m.ListItems(h.ctx, ids[0], "pe"); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{700 * time.Millisecond}) {
		t.Fatalf("%v", got)
	}
}

// 出口刚切换过时，会话失效的事件带 egress_switched（写进审计详情和日志）；没切换过不带。
func TestEventsFlagRecentEgressSwitch(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	switched := false
	h.m.EgressSwitched = func() bool { return switched }
	h.f.revokeAll()
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err == nil {
		t.Fatal("会话失效应报错")
	}
	events := h.takeEvents()
	if len(events) != 1 || events[0].Kind != EventSessionExpired || events[0].EgressSwitched {
		t.Fatalf("%+v", events)
	}
	if raw, _ := json.Marshal(events[0]); containsKey(raw, "egress_switched") {
		t.Fatalf("没切换过不带这个键：%s", raw)
	}

	id2 := h.withCookie("账号 2", "pasted-2")
	switched = true
	h.f.revokeAll()
	if _, err := h.m.ListItems(h.ctx, id2, "pe"); err == nil {
		t.Fatal("会话失效应报错")
	}
	events = h.takeEvents()
	if len(events) != 1 || events[0].Kind != EventSessionExpired || !events[0].EgressSwitched {
		t.Fatalf("%+v", events)
	}
	if raw, _ := json.Marshal(events[0]); !containsKey(raw, "egress_switched") {
		t.Fatalf("%s", raw)
	}
}

// gap 是账号管理器现在的请求间隔。
func gap(h *harness) time.Duration {
	d, _ := h.m.interval()
	return d
}

func containsKey(raw []byte, key string) bool {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

type auditRow struct {
	action string
	detail map[string]any
}

func newConnection(h *harness, relay netip.AddrPort) (*Connection, *[]auditRow) {
	rows := &[]auditRow{}
	c := &Connection{DB: h.conn, Egress: netease.NewEgress(relay), Limits: h.m, Now: h.clock.Now,
		Audit: func(_ context.Context, _ db.Querier, action, target string, detail any) error {
			raw, _ := json.Marshal(detail)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			*rows = append(*rows, auditRow{action, m})
			return nil
		}}
	return c, rows
}

func codeIs(err error, status int, code string) bool {
	e, ok := apperr.As(err)
	return ok && e.Status == status && e.Code == code
}

// 设置的默认值、范围检查、没配置中转时改成经中转 409、改了立即应用到出口和账号管理器、审计带前后值、没改不记审计。
func TestConnectionUpdate(t *testing.T) {
	h := newHarness(t)
	c, rows := newConnection(h, netip.AddrPort{})
	if st, err := c.Start(h.ctx); err != nil || st != DefaultConnectionSettings() || st.Egress != "direct" || st.MinIntervalMS != 2000 {
		t.Fatalf("默认：%+v %v", st, err)
	}
	for _, tc := range []struct {
		change func(*ConnectionSettings)
		status int
		code   string
	}{
		{func(s *ConnectionSettings) { s.Egress = "proxy" }, 400, "bad_egress"},
		{func(s *ConnectionSettings) { s.Egress = "" }, 400, "bad_egress"},
		{func(s *ConnectionSettings) { s.MinIntervalMS = 499 }, 400, "bad_min_interval_ms"},
		{func(s *ConnectionSettings) { s.MinIntervalMS = 10001 }, 400, "bad_min_interval_ms"},
		{func(s *ConnectionSettings) { s.MinIntervalMS = 0 }, 400, "bad_min_interval_ms"},
		{func(s *ConnectionSettings) { s.Egress = "relay" }, 409, "relay_not_configured"},
	} {
		if _, _, err := c.Update(h.ctx, tc.change, nil); !codeIs(err, tc.status, tc.code) {
			t.Fatalf("%s：%v", tc.code, err)
		}
	}
	if len(*rows) != 0 {
		t.Fatalf("被拒的不记审计：%+v", *rows)
	}
	for _, ms := range []int{500, 10000} {
		if _, cur, err := c.Update(h.ctx, func(s *ConnectionSettings) { s.MinIntervalMS = ms }, nil); err != nil || cur.MinIntervalMS != ms {
			t.Fatalf("边界 %d：%v", ms, err)
		}
		if gap(h) != time.Duration(ms)*time.Millisecond {
			t.Fatalf("应用到账号管理器：%v", gap(h))
		}
	}
	if len(*rows) != 2 || (*rows)[1].action != ActionConnectionUpdated {
		t.Fatalf("%+v", *rows)
	}
	if got := (*rows)[1].detail["min_interval_ms"].(map[string]any); got["from"] != float64(500) || got["to"] != float64(10000) {
		t.Fatalf("审计详情：%+v", (*rows)[1].detail)
	}
	if _, ok := (*rows)[1].detail["egress"]; ok {
		t.Fatal("没改的项不进详情")
	}
	if _, _, err := c.Update(h.ctx, func(s *ConnectionSettings) { s.MinIntervalMS = 10000 }, nil); err != nil || len(*rows) != 2 {
		t.Fatalf("没改不记审计：%v %d", err, len(*rows))
	}
	if st, _ := LoadConnectionIn(h.ctx, h.conn); st.MinIntervalMS != 10000 {
		t.Fatalf("存下：%+v", st)
	}

	// 配置了中转：可以改成经中转，出口立即切换；审计带前后值和中转地址。
	relay := netip.MustParseAddrPort("10.8.0.1:8443")
	c2, rows2 := newConnection(h, relay)
	if _, err := c2.Start(h.ctx); err != nil || c2.Egress.Mode() != "direct" {
		t.Fatal(err)
	}
	prev, cur, err := c2.Update(h.ctx, func(s *ConnectionSettings) { s.Egress = "relay"; s.MinIntervalMS = 1500 }, nil)
	if err != nil || prev.Egress != "direct" || cur.Egress != "relay" || c2.Egress.Mode() != "relay" || gap(h) != 1500*time.Millisecond {
		t.Fatalf("%+v %+v %v", prev, cur, err)
	}
	d := (*rows2)[0].detail
	if e := d["egress"].(map[string]any); e["from"] != "direct" || e["to"] != "relay" || d["relay"] != "10.8.0.1:8443" {
		t.Fatalf("审计详情：%+v", d)
	}
	if cur, err := c2.Current(h.ctx); err != nil || cur.Egress != "relay" || cur.MinIntervalMS != 1500 {
		t.Fatalf("%+v %v", cur, err)
	}

	// 重启后没配置中转：按直连跑、告诉调用方；存着的设置不动；再改间隔时出口按直连算（不 409）。
	c3, rows3 := newConnection(h, netip.AddrPort{})
	st, err := c3.Start(h.ctx)
	if !errors.Is(err, netease.ErrRelayNotConfigured) || st.Egress != "direct" || c3.Egress.Mode() != "direct" || gap(h) != 1500*time.Millisecond {
		t.Fatalf("%+v %v", st, err)
	}
	if stored, _ := LoadConnectionIn(h.ctx, h.conn); stored.Egress != "relay" {
		t.Fatalf("存着的不动：%+v", stored)
	}
	if _, cur, err := c3.Update(h.ctx, func(s *ConnectionSettings) { s.MinIntervalMS = 1000 }, nil); err != nil || cur.Egress != "direct" {
		t.Fatalf("%+v %v", cur, err)
	}
	if e := (*rows3)[0].detail["egress"]; e != nil {
		t.Fatalf("生效的出口没变，不进详情：%+v", (*rows3)[0].detail)
	}

	// 存的读不懂时按默认。
	if _, err := h.conn.Exec(`UPDATE settings SET value = '{"egress":"tor","min_interval_ms":1}' WHERE key = ?`, ConnectionKey); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadConnectionIn(h.ctx, h.conn); st != DefaultConnectionSettings() {
		t.Fatalf("%+v", st)
	}
	// 没接审计回调的拒绝改。
	if _, _, err := (&Connection{DB: h.conn, Egress: netease.NewEgress(netip.AddrPort{})}).Update(h.ctx, func(*ConnectionSettings) {}, nil); err == nil {
		t.Fatal("没接审计回调应报错")
	}
}

// 几个人同时改：运行中的出口、间隔和库里最后写下的一致。
func TestConnectionConcurrentUpdates(t *testing.T) {
	h := newHarness(t)
	c, _ := newConnection(h, netip.MustParseAddrPort("10.8.0.1:8443"))
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			egress := netease.EgressDirect
			if i%2 == 1 {
				egress = netease.EgressRelay
			}
			if _, _, err := c.Update(h.ctx, func(s *ConnectionSettings) { s.Egress = egress; s.MinIntervalMS = 500 + i*100 }, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	stored, err := LoadConnectionIn(h.ctx, h.conn)
	if err != nil {
		t.Fatal(err)
	}
	if c.Egress.Mode() != stored.Egress || gap(h) != stored.MinInterval() {
		t.Fatalf("运行中 %s %v，库里 %+v", c.Egress.Mode(), gap(h), stored)
	}
}
