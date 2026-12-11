package notify

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/flow"
)

// notifyNow 直接写一条马上要发的通知（不经过发现的规则），返回它的编号。
func (e *env) notifyNow(kind string, items ...Item) int64 {
	e.t.Helper()
	var id int64
	err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		var err error
		id, err = e.svc.createNotification(e.ctx, tx, kind, items, e.clock.Now().Unix())
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// releaser 给"让假飞书卡住、等测试放开"用：release 关掉就放开；unblock 可以调多次，并且登记在清理里——测试中途失败时
// 也会放开，免得清理（停服务、关假服务器）一直等着那个卡住的请求。
func releaser(t *testing.T) (release chan struct{}, unblock func()) {
	release = make(chan struct{})
	var once sync.Once
	unblock = func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	return release, unblock
}

func flowEmptyReply() flow.EmptyReply {
	return flow.EmptyReply{AccountID: 1, ListingID: 1, From: "2026-12-01", To: "2026-12-02", Orders: 1}
}

func sessionExpired(accountID int64) accounts.Event {
	return accounts.Event{Kind: accounts.EventSessionExpired, AccountID: accountID, Label: "账号"}
}

// waitFor 等 cond 成立（只等后台 goroutine 做完手上的事，不等时间流逝；最多 10 秒）。
// waitClosed 等 ch 关上，最多等同 waitFor 的 10 秒；等不到就说清在等什么，不把整个包拖到限时。
func waitClosed(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("10 秒内没等到：%s", what)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("10 秒内没等到：%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) status(notificationID, channelID int64) string {
	e.t.Helper()
	var s string
	if err := e.conn.QueryRow(`SELECT status FROM notify_deliveries WHERE notification_id = ? AND channel_id = ?`, notificationID, channelID).
		Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// 发送失败按 1、5、15、30、60 分钟重试，最多发 6 次；时间按服务自己的时钟，测试不真的等。
func TestDeliveryRetriesWithBackoffAndGivesUp(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	e.feishu.reply(http.StatusBadGateway, "bad gateway")
	id := e.notifyNow(KindSyncFailed, Item{ComponentName: "齿轮工坊", Platform: "pe", Failures: 2})
	waits := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}
	for i, wait := range waits {
		e.svc.DeliverDue(e.ctx)
		d := e.delivery(id, ch)
		if d.Status != "pending" || d.Attempts != i+1 || d.NextAttemptAt != e.clock.Now().Add(wait).Unix() ||
			!strings.Contains(d.LastError, "HTTP 502") {
			t.Fatalf("第 %d 次失败之后：%+v", i+1, d)
		}
		e.clock.Advance(wait - time.Second)
		e.svc.DeliverDue(e.ctx) // 还没到时候：不发
		if n := len(e.feishu.received()); n != i+1 {
			t.Fatalf("没到重试时间就发了：%d", n)
		}
		e.clock.Advance(time.Second)
	}
	e.svc.DeliverDue(e.ctx)
	d := e.delivery(id, ch)
	if d.Status != "failed" || d.Attempts != MaxAttempts || d.Note != "发送 6 次未成功，不再自动重试" || d.LastError != "飞书服务出错（HTTP 502）" {
		t.Fatalf("次数用完：%+v", d)
	}
	e.clock.Advance(24 * time.Hour)
	e.svc.DeliverDue(e.ctx)
	if n := len(e.feishu.received()); n != MaxAttempts {
		t.Fatalf("放弃之后不该再发：%d", n)
	}
	if !strings.Contains(e.logs.String(), "通知发送失败") || strings.Contains(e.logs.String(), testToken) {
		t.Fatalf("日志：%s", e.logs.String())
	}
}

// 重试也没用的错误（签名不对）不再自动重试；限频按对方说的等。
func TestPermanentErrorsAreNotRetried(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	e.feishu.reply(http.StatusOK, `{"code":19021,"msg":"sign match fail"}`)
	id := e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 1"})
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, ch); d.Status != "failed" || d.Attempts != 1 || d.LastError != "签名校验未通过（飞书 19021）" ||
		d.Note != "不可重试的错误，不再自动重试" {
		t.Fatalf("%+v", d)
	}
	e.feishu.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	id = e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 2"})
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, ch); d.Status != "pending" || d.NextAttemptAt != e.clock.Now().Add(10*time.Minute).Unix() {
		t.Fatalf("限频时按对方说的 10 分钟后再试：%+v", d)
	}
}

// 一个渠道失败不影响另一个：各记各的。
func TestChannelsAreIndependent(t *testing.T) {
	e := newEnv(t)
	good := e.channel("好群")
	bad := e.channel("坏群")
	// 坏群换一个令牌，假飞书按路径分别回答。
	if _, err := e.svc.UpdateChannel(e.ctx, bad, ChannelPatch{WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/bad-hook-0001"}); err != nil {
		t.Fatal(err)
	}
	e.feishu.setHandler(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if strings.HasSuffix(r.URL.Path, "bad-hook-0001") {
			_, _ = io.WriteString(w, `{"code":19024,"msg":"Key Words Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"success"}`)
	})
	id := e.notifyNow(KindSharesMissing, Item{ComponentName: "齿轮工坊", AccountLabel: "账号 1"})
	e.svc.DeliverDue(e.ctx)
	if g, b := e.delivery(id, good), e.delivery(id, bad); g.Status != "sent" || g.SentAt == 0 || b.Status != "failed" ||
		!strings.Contains(b.LastError, "关键词") {
		t.Fatalf("好群 %+v\n坏群 %+v", g, b)
	}
}

// 慢的渠道不卡住别的：一个渠道的发送卡着，另一个渠道照常发完；拉取的调度器、HTTP 请求更是碰不到它（只是排队）。
func TestASlowChannelDoesNotBlockOthers(t *testing.T) {
	e := newEnv(t)
	slow := e.channel("慢群")
	fast := e.channel("快群")
	if _, err := e.svc.UpdateChannel(e.ctx, slow, ChannelPatch{WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/slow-hook-0001"}); err != nil {
		t.Fatal(err)
	}
	release, unblock := releaser(t)
	var slowHits atomic.Int64
	e.feishu.setHandler(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if strings.HasSuffix(r.URL.Path, "slow-hook-0001") {
			slowHits.Add(1)
			<-release
		}
		_, _ = io.WriteString(w, `{"code":0}`)
	})
	first := e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
	second := e.notifyNow(KindSyncFailed, Item{ComponentName: "二"})
	done := e.svc.dispatchDue(e.ctx)
	// 两个渠道各自的 goroutine 谁先拿到库的写锁不一定：等慢群那一条真的发出去（卡在对方那里）、快群两条都发完。
	waitFor(t, "慢群的第一条卡在对方那里、快群发完两条", func() bool {
		return slowHits.Load() == 1 && e.status(first, fast) == "sent" && e.status(second, fast) == "sent"
	})
	if e.status(first, slow) != "sending" || e.status(second, slow) != "pending" || slowHits.Load() != 1 {
		t.Fatalf("慢群：%s %s %d", e.status(first, slow), e.status(second, slow), slowHits.Load())
	}
	// 报事不会被发送卡住。
	reported := make(chan struct{})
	go func() {
		e.svc.EmptyReply(flowEmptyReply())
		e.svc.AccountEvent(sessionExpired(1))
		close(reported)
	}()
	select {
	case <-reported:
	case <-time.After(5 * time.Second):
		t.Fatal("报事被发送卡住了")
	}
	unblock()
	for _, d := range done {
		waitClosed(t, "放开慢群之后各渠道的发送 goroutine 结束", d)
	}
	if e.status(first, slow) != "sent" || e.status(second, slow) != "sent" {
		t.Fatal("慢群放开后应发完")
	}
}

// 服务退出：正在发的那一条发完、记下结果；还没轮到的留在库里，下次启动接着发。
func TestStopFinishesTheSendInFlightAndKeepsTheRest(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	release, unblock := releaser(t)
	var hits atomic.Int64
	e.feishu.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if hits.Add(1) == 1 {
			<-release
		}
		_, _ = io.WriteString(w, `{"code":0}`)
	})
	first := e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
	second := e.notifyNow(KindSyncFailed, Item{ComponentName: "二"})
	e.svc.WatchEvery, e.svc.DispatchEvery = time.Hour, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.svc.Start(ctx)
	waitFor(t, "第一条开始发", func() bool { return hits.Load() == 1 })
	stopped := make(chan struct{})
	go func() {
		e.svc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("正在发的还没发完，Stop 不该返回")
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop 没有返回")
	}
	if e.status(first, ch) != "sent" || e.status(second, ch) != "pending" || hits.Load() != 1 {
		t.Fatalf("退出后：%s %s，发了 %d 次", e.status(first, ch), e.status(second, ch), hits.Load())
	}
	// 下次启动接着发。
	next := New(e.conn, e.box, e.svc.Finder)
	next.Now, next.SendGap, next.FeishuTestBase = e.clock.Now, -1, e.svc.FeishuTestBase
	next.DeliverDue(e.ctx)
	if e.status(second, ch) != "sent" {
		t.Fatal("重启后应接着发")
	}
}

// 进程被强杀时正在发的那一条（库里还是 sending）：下次启动改回等着发，重新发（宁可重复一条，也不丢）。
func TestSendingLeftoversAreResentAfterACrash(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	id := e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
	e.exec(`UPDATE notify_deliveries SET status = 'sending' WHERE notification_id = ?`, id)
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "sending" {
		t.Fatal("没启动时不该动它")
	}
	e.svc.WatchEvery, e.svc.DispatchEvery = time.Hour, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.svc.Start(ctx)
	waitFor(t, "重发", func() bool { return e.status(id, ch) == "sent" })
	e.svc.Stop()
	if d := e.delivery(id, ch); d.Attempts != 1 || len(e.feishu.received()) != 1 {
		t.Fatalf("%+v", d)
	}
}

// 加固：标成 sending 之后、真正发出去之前出了问题的记录不能一直停在 sending——处理时 panic 了的记成失败、不再自动重试
// （别的照常发）；没能记下结果的（放回去时库出错）下次取这个渠道的记录时改回 pending 重发。
func TestDeliveriesNeverStayInSending(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	broken := e.notifyNow(KindSyncFailed, Item{ComponentName: "坏"})
	good := e.notifyNow(KindSyncFailed, Item{ComponentName: "好"})
	var calls atomic.Int64
	e.svc.senderFor = func(c *channelRow) (Sender, error) {
		if calls.Add(1) == 1 {
			var m map[string]int
			m["x"]++ // 运行时错误：在发送之前（造 Sender 时）panic
		}
		return e.svc.configSender(c)
	}
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(broken, ch); d.Status != "failed" || d.Attempts != 1 || d.LastError != "程序错误（见服务日志）" ||
		d.Note != "不可重试的错误，不再自动重试" {
		t.Fatalf("panic 了的那一条：%+v", d)
	}
	if e.status(good, ch) != "sent" {
		t.Fatal("别的照常发")
	}
	wantPanicLogged(t, e.logs.String(), "处理一条送达记录")

	// 没能记下结果、还停在 sending 的：同一个渠道取下一条时改回 pending，一起发出去。
	stale := e.notifyNow(KindSyncFailed, Item{ComponentName: "停在发送中"})
	next := e.notifyNow(KindSyncFailed, Item{ComponentName: "下一条"})
	e.exec(`UPDATE notify_deliveries SET status = 'sending' WHERE notification_id = ?`, stale)
	e.svc.DeliverDue(e.ctx)
	if e.status(stale, ch) != "sent" || e.status(next, ch) != "sent" {
		t.Fatalf("%s %s", e.status(stale, ch), e.status(next, ch))
	}
}

// 安静时段（默认 23 点到 8 点）：攒到时段结束再发；手动重发的不等。
func TestQuietHoursDeferDelivery(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	e.clock.Set(time.Date(2027, 1, 15, 23, 30, 0, 0, bjtime.Zone))
	id := e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 1"})
	e.svc.DeliverDue(e.ctx)
	d := e.delivery(id, ch)
	morning := time.Date(2027, 1, 16, 8, 0, 0, 0, bjtime.Zone)
	if d.Status != "pending" || d.NextAttemptAt != morning.Unix() || d.Note != "安静时段 23:00–08:00，01-16 08:00 发送" ||
		len(e.feishu.received()) != 0 {
		t.Fatalf("%+v", d)
	}
	e.clock.Set(morning.Add(-time.Minute))
	e.svc.DeliverDue(e.ctx)
	if len(e.feishu.received()) != 0 {
		t.Fatal("还在安静时段")
	}
	e.clock.Set(morning)
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "sent" {
		t.Fatal("时段结束应发出")
	}

	// 手动重发不等安静时段。
	e.feishu.reply(http.StatusOK, `{"code":19024,"msg":"Key Words Not Found"}`)
	e.clock.Set(time.Date(2027, 1, 16, 23, 10, 0, 0, bjtime.Zone))
	id = e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 2"})
	e.clock.Set(time.Date(2027, 1, 17, 8, 0, 0, 0, bjtime.Zone))
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "failed" {
		t.Fatal("关键词不对：失败")
	}
	e.feishu.setHandler(nil)
	e.clock.Set(time.Date(2027, 1, 17, 23, 30, 0, 0, bjtime.Zone))
	if _, err := e.svc.Resend(e.ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, ch); d.Status != "sent" || d.Manual {
		t.Fatalf("手动重发应马上发：%+v", d)
	}
	// 安静时段关掉了就不等。
	st := DefaultSettings()
	st.QuietEnabled = false
	if err := e.svc.SaveSettings(e.ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	id = e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 3"})
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "sent" {
		t.Fatal("关掉安静时段后马上发")
	}
}

// 24 小时还没发出去的过期，不再发（渠道一直坏着、停用着）；手动重发重新算 24 小时。
func TestUndeliveredNotificationsExpire(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	if _, err := e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{IsActive: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	// 停用的渠道不建送达记录；先建一条再停用，模拟"排着队的时候被停用"。
	if _, err := e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{IsActive: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	id := e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
	if _, err := e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{IsActive: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "pending" || len(e.feishu.received()) != 0 {
		t.Fatal("停用的渠道不发、留着")
	}
	e.clock.Advance(DeliveryTTL)
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, ch); d.Status != "expired" || d.Note != "超过 24 小时未发出" {
		t.Fatalf("%+v", d)
	}
	if _, err := e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{IsActive: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Resend(e.ctx, id, ch); err != nil {
		t.Fatal(err)
	}
	e.svc.DeliverDue(e.ctx)
	if e.status(id, ch) != "sent" {
		t.Fatal("手动重发过期的：发出")
	}
}

// 以后的 QQ 渠道：发不出去时说"先存着"，记录停在 held；有人 @机器人 时取出这些带出去，再记成已送达。
func TestHeldDeliveriesCanBeCarriedLater(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("QQ 群（假装）")
	held := &holdingSender{}
	e.svc.senderFor = func(*channelRow) (Sender, error) { return held, nil }
	first := e.notifyNow(KindAccountExpired, Item{AccountLabel: "账号 1"})
	second := e.notifyNow(KindSharesMissing, Item{ComponentName: "齿轮工坊"})
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(first, ch); d.Status != "held" || !strings.Contains(d.LastError, "群主没有打开主动发言") {
		t.Fatalf("%+v", d)
	}
	list, err := e.svc.HeldFor(e.ctx, ch, 10)
	if err != nil || len(list) != 2 || list[0].ID != first || list[1].ID != second {
		t.Fatalf("先存着的：%+v %v", list, err)
	}
	e.svc.DeliverDue(e.ctx)
	if held.calls.Load() != 2 {
		t.Fatalf("存着的不该再自动发：%d", held.calls.Load())
	}
	if err := e.svc.MarkDelivered(e.ctx, ch, []int64{first}); err != nil {
		t.Fatal(err)
	}
	if d := e.delivery(first, ch); d.Status != "sent" || d.SentAt == 0 {
		t.Fatalf("%+v", d)
	}
	if list, _ := e.svc.HeldFor(e.ctx, ch, 10); len(list) != 1 || list[0].ID != second {
		t.Fatalf("%+v", list)
	}
	e.clock.Advance(DeliveryTTL)
	e.svc.DeliverDue(e.ctx)
	if e.status(second, ch) != "expired" {
		t.Fatal("存着的也会过期")
	}
}

type holdingSender struct{ calls atomic.Int64 }

func (h *holdingSender) Send(context.Context, Message, string) error {
	h.calls.Add(1)
	return &SendError{Code: "rejected", Reason: "群主没有打开主动发言，先存着", Hold: true}
}

func (h *holdingSender) Supports(audience string) bool { return audience == AudienceGroup }

// 发现和发送接在一起：后台的 goroutine 跑起来后，新冒出来的事不用等下一轮就发出去；退出时停下。
func TestBackgroundLoopsDetectAndDeliver(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	ch := e.channel("团队群")
	a := e.addAccount("账号 1")
	e.svc.Gather, e.svc.WatchEvery, e.svc.DispatchEvery = -1, 10*time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.svc.Start(ctx)
	e.setAccount(a, "session_state = 'expired', last_error = '网易登录已失效'")
	e.svc.AccountEvent(sessionExpired(a))
	waitFor(t, "发出账号失效的通知", func() bool {
		return e.count(`SELECT COUNT(*) FROM notify_deliveries WHERE channel_id = ? AND status = 'sent'`, ch) == 1
	})
	wantContains(t, parseFeishu(t, e.feishu.received()[0]).text(), "组件管理平台｜网易账号登录已失效", "账号 1：网易登录已失效")
	e.svc.Stop()
	before := len(e.feishu.received())
	e.setAccount(a, "session_state = 'ok', last_error = NULL")
	time.Sleep(50 * time.Millisecond)
	if len(e.feishu.received()) != before || e.count(`SELECT COUNT(*) FROM notifications`) != 1 {
		t.Fatal("停下以后不该再对照、再发")
	}
}

func ptr[T any](v T) *T { return &v }
