package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/netease"
)

// 后台处理某一件时 panic 了：接住、记一行 ERROR（带堆栈，不带 panic 的值——里面可能有消息标题、审核意见），那一件按
// "取不到"算，别的照常，服务不退出、下一轮也不会再崩一次。

const secretText = "机密的审核意见和标题"

func wantPanicLogged(t *testing.T, logs, where string) {
	t.Helper()
	for _, want := range []string{"level=ERROR", "后台处理出了程序错误", "where=通知：" + where, "stack="} {
		if !strings.Contains(logs, want) {
			t.Fatalf("日志里应有 %q：\n%s", want, logs)
		}
	}
	if strings.Contains(logs, secretText) {
		t.Fatalf("panic 的值（可能是外部文字）不该进日志：\n%s", logs)
	}
}

// 取某一件的审核原因时 panic：那一件不带原因发出去，别的件照常取到原因；以前会让 plainText 越界的输入现在正常处理。
func TestReasonPanicsAreContained(t *testing.T) {
	e, r := inboxEnv(t)
	acct := e.addAccount("账号 1")
	ids := []string{"4600000000000001201", "4600000000000001202", "4600000000000001203"}
	for i, id := range ids {
		e.addComponent(acct, id, fmt.Sprintf("作品%d", i), "reviewing", catalog.PlatformPE)
	}
	e.eval()
	bigA := strings.Repeat(string(rune(0x23a)), 10)
	r.set(func(f *fakeReader) {
		f.feedback[ids[0]] = func(context.Context) ([]netease.ReviewNote, error) { panic("意见原文：" + secretText) }
		f.feedback[ids[1]] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{HTML: "<script>" + bigA + "</script>图标不清晰"}}, nil
		}
		f.feedback[ids[2]] = func(context.Context) ([]netease.ReviewNote, error) {
			var notes []netease.ReviewNote
			return notes[:3], nil // 运行时错误：越界
		}
	})
	for i, id := range ids {
		e.addComponent(acct, id, fmt.Sprintf("作品%d", i), "reject", catalog.PlatformPE)
	}
	e.eval()
	e.svc.fillReasons(e.ctx) // panic 不会冒出来
	e.eval()
	e.wantKinds("review_rejected×3")
	text := rendered(e.last())
	wantContains(t, text, "作品0（手机版，账号 1）：审核中 → 审核未通过\n",
		"作品1（手机版，账号 1）：审核中 → 审核未通过。原因：图标不清晰\n",
		"作品2（手机版，账号 1）：审核中 → 审核未通过\n")
	logs := e.logs.String()
	wantPanicLogged(t, logs, "取一件作品的审核原因")
	wantContains(t, logs, "string（值可能带外部文字，不记）", "slice bounds out of range")
	// 那两件已经发出去了：再取一轮不会再碰它们（不会每一轮再崩一次）
	r.take()
	e.svc.fillReasons(e.ctx)
	if calls := r.take(); len(calls) != 0 {
		t.Fatalf("%v", calls)
	}
}

// 读某个账号的信箱时 panic：这个账号这一轮算读取失败，别的账号照常；整理某一封时 panic：那一封只记下、不发，
// 下一轮也不会再整理它。
func TestMailPanicsAreContained(t *testing.T) {
	e, r := inboxEnv(t)
	a1, a2 := e.addAccount("账号 1"), e.addAccount("账号 2")
	e.pollMail() // 两个账号第一次看：空信箱
	var mu sync.Mutex
	prepared := map[string]int{}
	e.svc.mailPrepFor = func(m netease.Mail) mailPrep {
		mu.Lock()
		prepared[m.Title]++
		mu.Unlock()
		if strings.Contains(m.Title, secretText) {
			panic("整理不了：" + m.Title)
		}
		return prepareMail(m)
	}
	panicky := &panickyReader{fakeReader: r}
	panicky.mailPanicFor.Store(a1)
	e.svc.Netease = panicky
	r.deliver(a1, newMail("important_notice", "账号 1 的消息", e.clock.Now()))
	r.deliver(a2, newMail("important_notice", "标题里有"+secretText, e.clock.Now()), newMail("issue_feedback", "正常的消息", e.clock.Now()))
	e.pollMail()
	e.wantKinds("mail_new×1")
	if items := e.last().Items; len(items) != 1 || items[0].MailTitle != "正常的消息" {
		t.Fatalf("%+v", items)
	}
	if n := e.count(`SELECT failures FROM notify_mail_accounts WHERE account_id = ? AND last_error = ?`, a1, errMailProgram.Error()); n != 1 {
		t.Fatalf("账号 1 这一轮算读取失败：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ? AND announced = 0`, a2); n != 1 {
		t.Fatalf("整理出错的那封只记下：%d", n)
	}
	logs := e.logs.String()
	wantPanicLogged(t, logs, "读一个账号的站内消息")
	wantPanicLogged(t, logs, "整理一封站内消息")

	// 下一轮：账号 1 好了，它的消息照发；出错的那封已经记下，不再整理、不发
	panicky.mailPanicFor.Store(0)
	e.pollMail()
	e.wantKinds("mail_new×1 mail_new×1")
	if items := e.last().Items; len(items) != 1 || items[0].MailTitle != "账号 1 的消息" {
		t.Fatalf("%+v", items)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := prepared["标题里有"+secretText]; n != 1 {
		t.Fatalf("出错的那封只整理过一次：%d", n)
	}
}

// panickyReader 在读某个账号的信箱、取首页新闻时 panic。
type panickyReader struct {
	*fakeReader
	mailPanicFor atomic.Int64 // 读这个账号的信箱时 panic；0 = 不 panic
	newsPanics   atomic.Bool
}

func (p *panickyReader) ListMail(ctx context.Context, accountID int64, q netease.MailQuery) (*netease.MailPage, error) {
	if accountID == p.mailPanicFor.Load() {
		var m map[string]int
		m["x"]++ // 运行时错误：写 nil map
	}
	return p.fakeReader.ListMail(ctx, accountID, q)
}

func (p *panickyReader) DeveloperNews(ctx context.Context, accountID int64) (*netease.NewsList, error) {
	if p.newsPanics.Load() {
		panic(secretText)
	}
	return p.fakeReader.DeveloperNews(ctx, accountID)
}

// 发送某一条时 panic（排版或渠道的 bug）：这一条在这个渠道上记成失败、不再自动重试，别的照常发出去。
func TestSendPanicsAreContained(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	ch := e.channel("团队群")
	e.svc.senderFor = func(*channelRow) (Sender, error) { return panickySender{}, nil }
	bad := e.notifyNow(KindAccountExpired, Item{AccountLabel: secretText})
	good := e.notifyNow(KindSharesMissing, Item{ComponentName: "齿轮工坊"})
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(bad, ch); d.Status != "failed" || !strings.Contains(d.LastError, "程序错误") {
		t.Fatalf("%+v", d)
	}
	if d := e.delivery(good, ch); d.Status != "sent" {
		t.Fatalf("%+v", d)
	}
	wantPanicLogged(t, e.logs.String(), "发送一条通知")
}

type panickySender struct{}

func (panickySender) Send(_ context.Context, msg Message, _ string) error {
	for _, l := range msg.Lines {
		if strings.Contains(l, secretText) {
			panic(l)
		}
	}
	return nil
}

func (panickySender) Supports(audience string) bool { return audience == AudienceGroup }

// 加固：同一处兜底连续接住 3 次 panic，算一件 program_fault（发一次、每日汇总里列出、Faults 给总览）；中间成功一次就从零
// 数起；好了不发恢复，悄悄结束。
func TestRepeatedPanicsBecomeVisible(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	ch := e.channel("团队群")
	var panics atomic.Bool
	panics.Store(true)
	e.svc.senderFor = func(c *channelRow) (Sender, error) {
		if panics.Load() {
			var m map[string]int
			m["x"]++
		}
		return e.svc.configSender(c)
	}
	deliverOne := func() {
		t.Helper()
		e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
		e.svc.DeliverDue(e.ctx)
	}
	deliverOne()
	deliverOne()
	if f := e.svc.Faults(); len(f) != 0 {
		t.Fatalf("才 2 次：%+v", f)
	}
	panics.Store(false)
	deliverOne() // 成功一次：从零数起
	panics.Store(true)
	deliverOne()
	deliverOne()
	if f := e.svc.Faults(); len(f) != 0 {
		t.Fatalf("中间成功过，又才 2 次：%+v", f)
	}
	deliverOne()
	f := e.svc.Faults()
	if len(f) != 1 || f[0].Where != "处理一条送达记录" || f[0].Count != 3 || f[0].Since != e.clock.Now().Unix() {
		t.Fatalf("%+v", f)
	}
	e.eval()
	e.evalAfter(time.Minute)
	if !strings.Contains(e.kinds(), "program_fault×1") {
		t.Fatalf("%s", e.kinds())
	}
	n := e.last()
	if n.Category != CategorySystem || n.Items[0].Reason != "处理一条送达记录" || n.Items[0].Failures != 3 {
		t.Fatalf("%+v", n)
	}
	wantContains(t, rendered(n), "通知后台处理程序错误", "处理一条送达记录：连续 3 次（从 ")
	// 一直出错：不再发；好了：悄悄结束，不发恢复
	deliverOne()
	e.evalAfter(time.Hour)
	if got := strings.Count(e.kinds(), "program_fault"); got != 1 {
		t.Fatalf("%s", e.kinds())
	}
	panics.Store(false)
	deliverOne()
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	if got := strings.Count(e.kinds(), "program_fault"); got != 1 || e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind = ?`, KindProgramFault) != 0 {
		t.Fatalf("%s", e.kinds())
	}
	_ = ch
}

// 后台读网易的 goroutine 里 panic：服务不退出，循环接着跑（下一轮照常看站内消息），Stop 照常停下。
func TestInboxLoopSurvivesPanics(t *testing.T) {
	e, r := inboxEnv(t)
	e.svc.Now = time.Now
	e.svc.InboxEvery, e.svc.MailEvery, e.svc.NewsEvery, e.svc.WatchEvery, e.svc.DispatchEvery =
		10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
	a1 := e.addAccount("账号 1")
	panicky := &panickyReader{fakeReader: r}
	panicky.mailPanicFor.Store(a1)
	panicky.newsPanics.Store(true)
	e.svc.Netease = panicky
	e.svc.Start(e.ctx)
	waitFor(t, "读信箱时 panic 被接住", func() bool {
		return e.count(`SELECT COUNT(*) FROM notify_mail_accounts WHERE account_id = ? AND failures >= 2`, a1) == 1
	})
	panicky.mailPanicFor.Store(0)
	waitFor(t, "好了以后第一次看（只记下）", func() bool {
		return e.count(`SELECT COUNT(*) FROM notify_mail_accounts WHERE account_id = ? AND baseline_at IS NOT NULL`, a1) == 1
	})
	r.deliver(a1, newMail("important_notice", "之后来的消息", time.Now()))
	waitFor(t, "之后来的消息照常发", func() bool { return strings.Contains(e.kinds(), "mail_new×1") })
	logs := e.logs.String()
	wantPanicLogged(t, logs, "读一个账号的站内消息")
	wantPanicLogged(t, logs, "取首页新闻")
	done := make(chan struct{})
	go func() {
		e.svc.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop 没有停下")
	}
}
