package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 作品审核结果、站内消息、首页新闻的测试。网易是假的（fakeReader），不访问外网。

// fakeReader 是假的"从网易读"：每个账号一个信箱（新的在前），首页新闻，各作品的审核反馈；记下每一次调用。
type fakeReader struct {
	mu       sync.Mutex
	boxes    map[int64][]netease.Mail
	mailErr  map[int64]error
	news     []netease.NewsItem
	newsErr  map[int64]error
	feedback map[string]func(ctx context.Context) ([]netease.ReviewNote, error) // 作品 ID → 回答
	calls    []string
}

func newFakeReader() *fakeReader {
	return &fakeReader{boxes: map[int64][]netease.Mail{}, mailErr: map[int64]error{}, newsErr: map[int64]error{},
		feedback: map[string]func(ctx context.Context) ([]netease.ReviewNote, error){}}
}

func (f *fakeReader) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeReader) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeReader) ReviewFeedback(ctx context.Context, accountID int64, platform, itemID string) ([]netease.ReviewNote, error) {
	f.record(fmt.Sprintf("feedback %d %s %s", accountID, platform, itemID))
	f.mu.Lock()
	answer := f.feedback[itemID]
	f.mu.Unlock()
	if answer == nil {
		return []netease.ReviewNote{}, nil
	}
	return answer(ctx)
}

func (f *fakeReader) ListMail(_ context.Context, accountID int64, q netease.MailQuery) (*netease.MailPage, error) {
	f.record(fmt.Sprintf("mail %d start=%d span=%d", accountID, q.Start, q.Span))
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.mailErr[accountID]; err != nil {
		return nil, err
	}
	box := f.boxes[accountID]
	page := &netease.MailPage{Mails: []netease.Mail{}, Total: int64(len(box)), HasTotal: true}
	if q.Start < len(box) {
		page.Mails = append(page.Mails, box[q.Start:min(q.Start+q.Span, len(box))]...)
	}
	return page, nil
}

func (f *fakeReader) DeveloperNews(_ context.Context, accountID int64) (*netease.NewsList, error) {
	f.record(fmt.Sprintf("news %d", accountID))
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.newsErr[accountID]; err != nil {
		return nil, err
	}
	return &netease.NewsList{Items: append([]netease.NewsItem(nil), f.news...), Total: int64(len(f.news)), HasTotal: true}, nil
}

// deliver 让账号收到几封新消息（排在最前面，第一个参数最新）。
func (f *fakeReader) deliver(accountID int64, mails ...netease.Mail) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxes[accountID] = append(append([]netease.Mail(nil), mails...), f.boxes[accountID]...)
}

func (f *fakeReader) set(fn func(f *fakeReader)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

var mailSeq int

// newMail 是一封站内消息，编号是新的（24 位十六进制，同网易）。
func newMail(typ, title string, at time.Time) netease.Mail {
	mailSeq++
	return netease.Mail{ID: fmt.Sprintf("6750%020x", mailSeq), Title: title, Type: typ,
		TimeRaw: at.UTC().Format("2006-01-02T15:04:05.000000+00:00"), Time: at, TimeOK: true}
}

// unavailable 是账号管理器在账号不可用时给的错误（包着 flow.ErrAccountUnavailable）。
var unavailable = fmt.Errorf("网易账号「账号」登录已失效：%w", flow.ErrAccountUnavailable)

// inboxEnv 是带假网易的测试环境：合并、间隔都关掉（测的是发不发、发什么）。
func inboxEnv(t *testing.T) (*env, *fakeReader) {
	t.Helper()
	e := newEnv(t)
	e.noDigest()
	r := newFakeReader()
	e.svc.Netease = r
	e.svc.Gather, e.svc.Cooldown = -1, -1
	return e, r
}

func (e *env) pollMail() {
	e.t.Helper()
	e.svc.PollMail(e.ctx)
	e.eval()
}

// ───────────────────────── 作品审核 ─────────────────────────

// 审核结果单独成类：变成审核通过、未通过、系统下架的各发一种（归「作品审核」），别的变化照旧是 listing_status；
// 第一次对照时已经是"审核未通过"的不发；同一次变化只发一次，重启后也不重发。
func TestReviewResultsHaveTheirOwnCategory(t *testing.T) {
	e, _ := inboxEnv(t)
	e.svc.Netease = nil // 这里不取原因：马上发、不带原因
	acct := e.addAccount("账号 1")
	gear := e.addComponent(acct, "4600000000000000901", "齿轮工坊", "reviewing", catalog.PlatformPE)
	e.addComponent(acct, "4600000000000000902", "旅行背包", "online", catalog.PlatformPE)
	e.addComponent(acct, "4600000000000000903", "老作品", "reject", catalog.PlatformPE)
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("") // 第一次对照时已有的状态只记下

	mirror := func(itemID, name, status string) {
		t.Helper()
		e.addComponent(acct, itemID, name, status, catalog.PlatformPE)
	}
	mirror("4600000000000000901", "齿轮工坊", "accept")
	mirror("4600000000000000902", "旅行背包", "system_offline")
	mirror("4600000000000000903", "老作品", "reviewing")
	e.eval()
	e.wantKinds("review_system_offline×1 review_approved×1 listing_status×1")
	notes := e.notes()
	for i, want := range []struct{ category, text string }{
		{CategoryReview, "作品被网易系统下架\n旅行背包（手机版，账号 1）：已上架 → 系统下架\n"},
		{CategoryReview, "作品审核通过\n齿轮工坊（手机版，账号 1）：审核中 → 审核通过，待上架\n"},
		{CategoryListing, "作品状态变化\n老作品（手机版，账号 1）：提交了审核（审核未通过 → 审核中）\n"},
	} {
		if notes[i].Category != want.category || !strings.Contains(rendered(notes[i]), want.text) {
			t.Fatalf("第 %d 条（%s）：\n%s", i, notes[i].Category, rendered(notes[i]))
		}
	}
	if it := notes[1].Items[0]; it.ComponentID != gear || it.StatusFrom != "reviewing" || it.Status != "accept" || it.ItemID != "4600000000000000901" {
		t.Fatalf("%+v", it)
	}

	// 一直是这个状态：不再发；重启后也不重发
	e.evalAfter(time.Hour)
	e.svc.Stop()
	restarted := New(e.conn, e.box, e.svc.Finder)
	restarted.Now, restarted.SendGap, restarted.Gather, restarted.Cooldown = e.clock.Now, -1, -1, -1
	e.svc = restarted
	t.Cleanup(restarted.Stop)
	e.evalAfter(time.Hour)
	e.wantKinds("review_system_offline×1 review_approved×1 listing_status×1")

	// 已上架的作品提交更新被驳回：作品列表里也是 reject，同样算审核未通过
	mirror("4600000000000000901", "齿轮工坊", "online")
	e.evalAfter(time.Minute)
	mirror("4600000000000000901", "齿轮工坊", "reviewing")
	e.evalAfter(time.Minute)
	mirror("4600000000000000901", "齿轮工坊", "reject")
	e.evalAfter(time.Minute)
	e.wantKinds("review_system_offline×1 review_approved×1 listing_status×1 listing_status×1 listing_status×1 review_rejected×1")
	text := rendered(e.last())
	wantContains(t, text, "作品审核未通过\n齿轮工坊（手机版，账号 1）：审核中 → 审核未通过\n")
	if strings.Contains(text, "不受影响") || strings.Contains(text, "请") {
		t.Fatalf("只写事实：\n%s", text)
	}
}

// 被驳回、系统下架时取原因：先不发，等读网易的 goroutine 取（fillReasons）；取到了带上（去掉 HTML、最多 200 字），
// 取不到（出错、超时、格式不对、账号不可用）就不带原因发；读网易的 goroutine 一直没来，过了 ReasonWait 也照样不带原因发。
// 意见原文不进日志。
func TestReviewReasons(t *testing.T) {
	e, r := inboxEnv(t)
	e.svc.ReasonTimeout = 50 * time.Millisecond
	acct := e.addAccount("账号 1")
	ids := []string{"4600000000000001001", "4600000000000001002", "4600000000000001003", "4600000000000001004",
		"4600000000000001005", "4600000000000001006"}
	for i, id := range ids {
		e.addComponent(acct, id, fmt.Sprintf("作品%d", i), "reviewing", catalog.PlatformPE)
	}
	e.eval()
	at := time.Date(2027, 1, 15, 15, 30, 0, 0, time.UTC)
	long := strings.Repeat("长", 1200)
	r.set(func(f *fakeReader) {
		f.feedback[ids[0]] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{
				{HTML: "<p>旧的意见</p>", OpTime: at.Add(-48 * time.Hour), OpTimeOK: true},
				{HTML: "<p>图标<b>不清晰</b></p><p>请修改后重新提交</p>", OpTime: at, OpTimeOK: true, PackErrorCode: 41},
			}, nil
		}
		f.feedback[ids[1]] = func(context.Context) ([]netease.ReviewNote, error) {
			return nil, &netease.APIError{HTTPStatus: http.StatusBadGateway, Message: "网易开发者平台请求失败（HTTP 502）"}
		}
		f.feedback[ids[2]] = func(ctx context.Context) ([]netease.ReviewNote, error) { // 一直不回：超时
			<-ctx.Done()
			return nil, ctx.Err()
		}
		f.feedback[ids[3]] = func(context.Context) ([]netease.ReviewNote, error) {
			return nil, &netease.APIError{HTTPStatus: http.StatusOK, Message: "网易返回的审核反馈格式不对"}
		}
		f.feedback[ids[4]] = func(context.Context) ([]netease.ReviewNote, error) { return nil, unavailable }
		f.feedback[ids[5]] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{Text: long}}, nil
		}
	})
	for i, id := range ids {
		status := "reject"
		if i == 5 {
			status = "system_offline"
		}
		e.addComponent(acct, id, fmt.Sprintf("作品%d", i), status, catalog.PlatformPE)
	}
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("") // 等着取原因

	e.svc.fillReasons(e.ctx)
	if calls := r.take(); len(calls) != 6 || calls[0] != fmt.Sprintf("feedback %d pe %s", acct, ids[0]) {
		t.Fatalf("%v", calls)
	}
	e.eval()
	e.wantKinds("review_rejected×5 review_system_offline×1")
	rejected := rendered(e.notes()[0])
	wantContains(t, rejected, "作品审核未通过（共 5 件）",
		"作品0（手机版，账号 1）：审核中 → 审核未通过。原因（01-15 23:30）：图标不清晰 请修改后重新提交（打包错误码 41）\n",
		"作品1（手机版，账号 1）：审核中 → 审核未通过\n",
		"作品2（手机版，账号 1）：审核中 → 审核未通过\n",
		"作品3（手机版，账号 1）：审核中 → 审核未通过\n",
		"作品4（手机版，账号 1）：审核中 → 审核未通过\n")
	if strings.Contains(rejected, "旧的意见") || strings.Contains(rejected, "<") {
		t.Fatalf("取最近的一条、去掉标签：\n%s", rejected)
	}
	if it := e.notes()[0].Items[0]; it.Reason != "图标不清晰 请修改后重新提交" || it.ReviewCode != 41 || it.ReasonAt != at.Unix() {
		t.Fatalf("%+v", it)
	}
	offline := rendered(e.notes()[1])
	wantContains(t, offline, "作品5（手机版，账号 1）：审核中 → 系统下架。原因："+strings.Repeat("长", 199)+"…\n")
	if n := len([]rune(e.notes()[1].Items[0].Reason)); n != maxStoredReason {
		t.Fatalf("存进通知的意见最多 %d 字：%d", maxStoredReason, n)
	}
	logs := e.logs.String()
	if strings.Contains(logs, "不清晰") || strings.Contains(logs, "长长") || strings.Contains(logs, "旧的意见") {
		t.Fatalf("意见原文不进日志：\n%s", logs)
	}
	for _, want := range []string{"取作品的审核反馈失败", "HTTP 502", "deadline exceeded", "格式不对"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("日志里应有 %q：\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "登录已失效") {
		t.Fatalf("账号不可用不记日志（账号那边有通知）：\n%s", logs)
	}

	// 读网易的 goroutine 一直没来取：过了 ReasonWait 不带原因发
	e.addComponent(acct, ids[0], "作品0", "reviewing", catalog.PlatformPE)
	e.eval()
	e.addComponent(acct, ids[0], "作品0", "reject", catalog.PlatformPE)
	e.eval()
	e.evalAfter(DefaultReasonWait - time.Minute)
	if got := e.kinds(); strings.Count(got, "review_rejected") != 1 {
		t.Fatalf("还在等原因：%s", got)
	}
	e.evalAfter(time.Minute)
	if got := e.kinds(); strings.Count(got, "review_rejected") != 2 {
		t.Fatalf("等够了应不带原因发：%s", got)
	}
	wantContains(t, rendered(e.last()), "作品0（手机版，账号 1）：审核中 → 审核未通过\n")
	if len(r.take()) != 0 {
		t.Fatal("没调 fillReasons 就不该取")
	}
}

// ───────────────────────── 站内消息 ─────────────────────────

// 第一次看（这时已有的只记下、不发，只翻第一页）；之后新来的按 mailRoutes 发：重要通知、问题反馈、收益通知（带标题）、
// 不认识的类别发成 mail_new，系统通知发成 announcement_new；提醒、审核通知不发但记成看过的；再看、重启后都不重发。
// 只取列表（fakeReader 根本没有取正文的办法，accounts、serve 的测试钉住真实的请求路径）。
func TestMailboxRoutesAndBaseline(t *testing.T) {
	e, r := inboxEnv(t)
	a1 := e.addAccount("账号 1")
	now := e.clock.Now()
	var old []netease.Mail
	for i := range 30 {
		typ := []string{"notify", "review_notice", "system_notice", "important_notice", "income_notice", "issue_feedback"}[i%6]
		old = append(old, newMail(typ, fmt.Sprintf("以前的消息%d", i), now.Add(-time.Duration(i+1)*time.Hour)))
	}
	r.deliver(a1, old...)
	e.pollMail()
	e.evalAfter(time.Minute)
	e.wantKinds("")
	if calls := r.take(); !slices.Equal(calls, []string{fmt.Sprintf("mail %d start=0 span=20", a1)}) {
		t.Fatalf("第一次看只翻第一页：%v", calls)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ? AND announced = 0`, a1); n != 20 {
		t.Fatalf("第一页的 20 封都记下：%d", n)
	}

	at := now.Add(-10 * time.Minute)
	r.deliver(a1,
		newMail("important_notice", "关于开发者协议更新的通知", at),
		newMail("income_notice", "发票信息有误，请重新提交", at),
		newMail("issue_feedback", "你的反馈有了回复", at),
		newMail("notify", "推广位申请结果", at),
		newMail("review_notice", "作品审核通过", at),
		newMail("brand_new_type", "网易新加的类别", at),
		newMail("system_notice", "开发者平台维护公告", at),
	)
	e.pollMail()
	e.wantKinds("mail_new×4 announcement_new×1")
	mail := rendered(e.notes()[0])
	wantContains(t, mail, "网易站内消息（共 4 件）", "账号 1：【重要通知】关于开发者协议更新的通知（01-15 15:50）",
		"账号 1：【收益通知】发票信息有误，请重新提交", "账号 1：【问题反馈】你的反馈有了回复",
		"账号 1：【brand_new_type（未识别）】网易新加的类别")
	if strings.Contains(mail, "推广位") || strings.Contains(mail, "作品审核通过") {
		t.Fatalf("提醒、审核通知不推：\n%s", mail)
	}
	if n := e.notes()[0]; n.Category != CategoryMailbox || e.notes()[1].Category != CategoryAnnouncement {
		t.Fatalf("%s %s", n.Category, e.notes()[1].Category)
	}
	wantContains(t, rendered(e.notes()[1]), "网易平台公告", "【系统通知（公告）】开发者平台维护公告（账号 1，01-15 15:50）")
	if calls := r.take(); len(calls) != 1 {
		t.Fatalf("第一页里有见过的，不往后翻：%v", calls)
	}
	// 不推的也记成看过的（没记成通知）
	if n := e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ?`, a1); n != 27 {
		t.Fatalf("%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ? AND announced = 1`, a1); n != 5 {
		t.Fatalf("%d", n)
	}

	// 再看、过很久再看、重启后再看：都不重发（不推的那两类也不会因为"没发过"再发）
	e.pollMail()
	e.clock.Advance(24 * time.Hour)
	e.pollMail()
	e.svc.Stop()
	restarted := New(e.conn, e.box, e.svc.Finder)
	restarted.Now, restarted.SendGap, restarted.Gather, restarted.Cooldown, restarted.Netease = e.clock.Now, -1, -1, -1, r
	e.svc = restarted
	t.Cleanup(restarted.Stop)
	e.pollMail()
	e.wantKinds("mail_new×4 announcement_new×1")
	if logs := e.logs.String(); strings.Contains(logs, "发票") || strings.Contains(logs, "维护公告") || strings.Contains(logs, "协议更新") {
		t.Fatalf("标题不进日志：\n%s", logs)
	}
}

// 新加一个账号：它信箱里已有的消息不发；只翻第一页。早就在的账号这一轮照常发新消息。网易给的时间早于 7 天前的新消息
// （账号很久没看、补回来的）只记下。
func TestMailboxNewAccountsAndOldMail(t *testing.T) {
	e, r := inboxEnv(t)
	a1 := e.addAccount("账号 1")
	e.pollMail() // 账号 1 第一次看：空信箱
	now := e.clock.Now()
	a2 := e.addAccount("账号 2")
	for i := range 25 {
		r.deliver(a2, newMail("important_notice", fmt.Sprintf("账号 2 的历史消息 %d", i), now.Add(-time.Hour)))
	}
	r.deliver(a1, newMail("important_notice", "七天前的消息", now.Add(-8*24*time.Hour)),
		newMail("issue_feedback", "新回复", now.Add(-time.Minute)))
	r.take()
	e.pollMail()
	e.wantKinds("mail_new×1")
	if items := e.last().Items; len(items) != 1 || items[0].MailTitle != "新回复" || items[0].AccountID != a1 {
		t.Fatalf("%+v", items)
	}
	if calls := r.take(); !slices.Equal(calls, []string{fmt.Sprintf("mail %d start=0 span=20", a1), fmt.Sprintf("mail %d start=0 span=20", a2)}) {
		t.Fatalf("%v", calls)
	}
	// 头一回启用的账号同样只记下
	a3 := e.addAccount("账号 3")
	e.setAccount(a3, "is_active = 0")
	r.deliver(a3, newMail("important_notice", "停用期间的消息", now))
	e.pollMail()
	if calls := r.take(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, fmt.Sprintf("mail %d ", a3)) }) {
		t.Fatalf("停用的账号不看：%v", calls)
	}
	e.setAccount(a3, "is_active = 1")
	e.pollMail()
	e.wantKinds("mail_new×1")
}

// 一轮来了好几封：合成一条消息。一轮里没见过的有整整一页（20 封）那么多，算反常（加固：网易的消息编号不稳定时，
// 看过的换了编号又出现）：这一轮的只记下、不发，另发一条 mailbox_flood；整页都是新的才往后翻，最多 5 页。
// 一直这样时 7 天内不再提醒。
func TestMailboxManyAtOnce(t *testing.T) {
	e, r := inboxEnv(t)
	a1 := e.addAccount("账号 1")
	r.deliver(a1, newMail("issue_feedback", "以前的", e.clock.Now().Add(-time.Hour)))
	e.pollMail()
	r.take()
	for i := range 19 {
		r.deliver(a1, newMail("issue_feedback", fmt.Sprintf("回复%02d", i), e.clock.Now().Add(-time.Minute)))
	}
	e.pollMail()
	e.wantKinds("mail_new×19")
	if m := Render(e.last(), ""); m.Title != "网易站内消息（共 19 件）" || len(m.Lines) != 19 {
		t.Fatalf("%+v", m)
	}
	r.take()

	for i := range 45 {
		r.deliver(a1, newMail("issue_feedback", fmt.Sprintf("一批%02d", i), e.clock.Now().Add(-time.Minute)))
	}
	e.pollMail()
	if calls := r.take(); !slices.Equal(calls, []string{fmt.Sprintf("mail %d start=0 span=20", a1), fmt.Sprintf("mail %d start=20 span=20", a1),
		fmt.Sprintf("mail %d start=40 span=20", a1)}) {
		t.Fatalf("%v", calls)
	}
	e.wantKinds("mail_new×19 mailbox_flood×1")
	n := e.last()
	if n.Category != CategorySystem || n.Items[0].AccountID != a1 || n.Items[0].MailCount != 45 {
		t.Fatalf("%+v", n)
	}
	wantContains(t, rendered(n), "站内消息数量异常\n账号 1：一轮读到 45 封未见过的消息，未逐条发送\n")
	if all, announced := e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ?`, a1),
		e.count(`SELECT COUNT(*) FROM notify_mail_seen WHERE account_id = ? AND announced = 1`, a1); all != 1+19+45 || announced != 19 {
		t.Fatalf("这一轮的 45 封都记成看过的、没记成通知：%d %d", all, announced)
	}

	for i := range 150 {
		r.deliver(a1, newMail("issue_feedback", fmt.Sprintf("又一批%03d", i), e.clock.Now().Add(-time.Minute)))
	}
	e.clock.Advance(30 * time.Minute)
	e.pollMail()
	if calls := r.take(); len(calls) != mailMaxPages {
		t.Fatalf("最多翻 %d 页：%v", mailMaxPages, calls)
	}
	e.wantKinds("mail_new×19 mailbox_flood×1") // 7 天之内不再提醒
	// 之后正常的一封照常发。
	e.clock.Advance(30 * time.Minute)
	r.deliver(a1, newMail("issue_feedback", "正常的一封", e.clock.Now()))
	e.pollMail()
	e.wantKinds("mail_new×19 mailbox_flood×1 mail_new×1")
}

// 加固：网易的消息编号变了——上一次看时列表里有的消息这一轮一封都认不出来、又有没见过的——哪怕只有几封也算反常，
// 只记下、不发，另发一条 mailbox_flood（写明上一轮的几封都不在）。信箱原来是空的、来了第一封不算。
func TestMailboxUnstableIDs(t *testing.T) {
	e, r := inboxEnv(t)
	a1, a2 := e.addAccount("账号 1"), e.addAccount("账号 2")
	at := e.clock.Now().Add(-time.Hour)
	old := []netease.Mail{newMail("important_notice", "甲", at), newMail("issue_feedback", "乙", at), newMail("income_notice", "丙", at)}
	r.deliver(a1, old...)
	e.pollMail() // 第一次看：只记下；账号 2 是空信箱
	e.clock.Advance(30 * time.Minute)
	renumbered := make([]netease.Mail, len(old))
	for i, m := range old {
		renumbered[i] = newMail(m.Type, m.Title, m.Time)
	}
	r.set(func(f *fakeReader) { f.boxes[a1] = renumbered })
	r.deliver(a2, newMail("issue_feedback", "账号 2 的第一封", e.clock.Now()))
	e.pollMail()
	e.wantKinds("mailbox_flood×1 mail_new×1")
	if it := e.notes()[1].Items[0]; it.AccountID != a2 {
		t.Fatalf("账号 2 的第一封照常发：%+v", it)
	}
	wantContains(t, rendered(e.notes()[0]), "账号 1：一轮读到 3 封未见过的消息，未逐条发送（上一轮的 3 封都不在列表里）")
}

// 补审 A、B：站内消息标题、新闻标题和摘要、审核意见里的邮箱、带货币记号的金额，存进通知之前就打了码（库里、接口里、
// 发出去的都没有原文）；类别大小写、首尾空白不同的照样认（Review_Notice 不推，IMPORTANT_NOTICE 照常推）。
func TestExternalTextIsScrubbedBeforeStoring(t *testing.T) {
	e, r := inboxEnv(t)
	e.channel("团队群")
	a1 := e.addAccount("账号 1")
	gear := e.addComponent(a1, "4600000000000003201", "齿轮工坊", "reviewing", catalog.PlatformPE)
	_ = gear
	r.set(func(f *fakeReader) {
		f.news = []netease.NewsItem{{Title: "以前的新闻", Link: "https://mc.163.com/news/0.html"}}
	})
	e.pollMail()
	e.svc.PollNews(e.ctx)
	e.eval()
	now := e.clock.Now()
	r.deliver(a1,
		newMail("Review_Notice", "作品审核通过", now),
		newMail(" notify ", "推广位结果", now),
		newMail("IMPORTANT_NOTICE", "请 someone@example.com 核对 11 月收益 ¥1,234.56", now),
		newMail("income_notice", "收益３０００元已到账，联系 abc＠163．com", now),
	)
	r.set(func(f *fakeReader) {
		f.news = append([]netease.NewsItem{{Title: "活动奖金 RMB 5000", Summary: "报名请联系 events&#64;example.com", Link: "https://mc.163.com/news/1.html"}},
			f.news...)
		f.feedback["4600000000000003201"] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{HTML: "<p>请联系 reviewer@example.com，补交 100 元保证金</p>"}}, nil
		}
	})
	e.addComponent(a1, "4600000000000003201", "齿轮工坊", "reject", catalog.PlatformPE)
	e.pollMail()
	e.svc.PollNews(e.ctx)
	e.eval()
	e.svc.fillReasons(e.ctx)
	e.eval()
	e.wantKinds("mail_new×2 announcement_new×1 review_rejected×1")
	var payloads []string
	rows, err := e.conn.Query(`SELECT payload FROM notifications`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, p)
	}
	rows.Close()
	e.svc.DeliverDue(e.ctx)
	var sent []string
	for _, b := range e.feishu.received() {
		sent = append(sent, parseFeishu(t, b).text())
	}
	all := strings.Join(payloads, "\n") + "\n" + strings.Join(sent, "\n")
	for _, leak := range []string{"someone@", "abc", "events", "reviewer@", "1,234", "３０００", "5000", "100 元"} {
		if strings.Contains(all, leak) {
			t.Fatalf("出现了 %q：\n%s", leak, all)
		}
	}
	if netease.LooksLikeEmail(all) {
		t.Fatalf("还认得出邮箱：\n%s", all)
	}
	wantContains(t, all, "so***@example.com", "¥***", "收益***元", "a***@163.com", "RMB ***", "ev***@example.com", "re***@example.com",
		"*** 元保证金", "【重要通知】", "【收益通知】")
	if strings.Contains(all, "推广位") || strings.Contains(all, "作品审核通过") {
		t.Fatalf("Review_Notice、notify 不推：\n%s", all)
	}
}

// 几个账号收到的同一条系统通知（同类、同标题、时间差不多）只发一次，写明哪几个账号收到了；还没发出去时别的账号
// 也收到了，添进同一件。这一轮不可用的账号跳过、不算失败；它回来以后看到的同一条不再发。同标题、隔了两天的是另一条，照发。
func TestMailboxSameNoticeAcrossAccounts(t *testing.T) {
	e, r := inboxEnv(t)
	a1, a2, a3 := e.addAccount("账号 1"), e.addAccount("账号 2"), e.addAccount("账号 3")
	e.pollMail() // 三个账号都第一次看：空信箱
	sent := e.clock.Now().Add(-5 * time.Minute)
	r.deliver(a1, newMail("system_notice", "开发者平台维护公告", sent))
	r.deliver(a2, newMail("system_notice", " 开发者平台维护公告\n", sent.Add(3*time.Second))) // 前后的空白、换行不算不同
	r.set(func(f *fakeReader) { f.mailErr[a3] = unavailable })
	r.deliver(a3, newMail("system_notice", "开发者平台维护公告", sent.Add(2*time.Second)))
	e.svc.PollMail(e.ctx) // 先不发：下一轮账号 3 回来了，添进同一件
	r.set(func(f *fakeReader) { delete(f.mailErr, a3) })
	e.svc.PollMail(e.ctx)
	e.eval()
	e.wantKinds("announcement_new×1")
	if it := e.last().Items[0]; !slices.Equal(it.MailAccounts, []string{"账号 1", "账号 2", "账号 3"}) {
		t.Fatalf("%+v", it)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_mail_accounts WHERE failures > 0`); n != 0 {
		t.Fatalf("账号不可用不算失败：%d", n)
	}

	// 补审 D：前一件已经发出去以后，另一个账号上同类、同标题、一小时内的一封：另发一件，不悄悄丢掉。同标题、隔了两天的：
	// 另一条，照发。
	a4 := e.addAccount("账号 4")
	e.pollMail()
	r.deliver(a4, newMail("system_notice", "开发者平台维护公告", sent.Add(time.Minute)))
	e.pollMail()
	e.wantKinds("announcement_new×1 announcement_new×1")
	if it := e.last().Items[0]; !slices.Equal(it.MailAccounts, []string{"账号 4"}) || it.AccountID != a4 {
		t.Fatalf("%+v", it)
	}
	e.clock.Advance(48 * time.Hour)
	r.deliver(a1, newMail("system_notice", "开发者平台维护公告", e.clock.Now().Add(-time.Minute)))
	e.pollMail()
	e.wantKinds("announcement_new×1 announcement_new×1 announcement_new×1")
	// 重要通知同理：账号 1 的那件发出去以后，账号 2 一小时内收到同标题的另一封，照发。
	r.deliver(a1, newMail("important_notice", "关于开发者协议更新的通知", e.clock.Now()))
	e.pollMail()
	r.deliver(a2, newMail("important_notice", "关于开发者协议更新的通知", e.clock.Now().Add(20*time.Minute)))
	e.pollMail()
	if got := e.kinds(); !strings.HasSuffix(got, "mail_new×1 mail_new×1") {
		t.Fatalf("%s", got)
	}
	// 问题反馈、收益通知是各账号自己的：同标题也各发各的
	r.deliver(a1, newMail("income_notice", "发票信息有误，请重新提交", e.clock.Now()))
	r.deliver(a2, newMail("income_notice", "发票信息有误，请重新提交", e.clock.Now()))
	e.pollMail()
	if items := e.last().Items; len(items) != 2 || items[0].AccountID != a1 || items[1].AccountID != a2 {
		t.Fatalf("%+v", items)
	}
}

// 读取失败：网易出错、回复格式不对算失败，连续 6 次（约 3 小时）发一条 mailbox_failed，之后一直失败不再发；
// 读成功一次发恢复。账号不可用不算失败；失败的那一轮什么都不记（下一轮重看，不会漏掉）。
func TestMailboxFailures(t *testing.T) {
	e, r := inboxEnv(t)
	a1 := e.addAccount("账号 1")
	e.pollMail()
	r.set(func(f *fakeReader) {
		f.mailErr[a1] = &netease.APIError{HTTPStatus: http.StatusOK, Message: "网易返回的第 3 封站内消息缺少 _id"}
	})
	r.deliver(a1, newMail("important_notice", "失败期间来的", e.clock.Now()))
	for range mailFailuresToReport - 1 {
		e.clock.Advance(30 * time.Minute)
		e.pollMail()
	}
	e.wantKinds("")
	e.clock.Advance(30 * time.Minute)
	e.pollMail()
	e.wantKinds("mailbox_failed×1")
	wantContains(t, rendered(e.last()), "站内消息连续读取失败", "账号 1：连续 6 次读取失败（从 ", "最近一次：网易返回的第 3 封站内消息缺少 _id")
	if e.last().Category != CategorySystem {
		t.Fatal(e.last().Category)
	}
	e.clock.Advance(30 * time.Minute)
	e.pollMail()
	e.wantKinds("mailbox_failed×1")
	if n := strings.Count(e.logs.String(), "通知：读取站内消息失败"); n != 1 {
		t.Fatalf("同样的错误一小时只记一行日志：%d", n)
	}

	// 账号不可用：不算失败，也不算恢复
	r.set(func(f *fakeReader) { f.mailErr[a1] = unavailable })
	e.pollMail()
	if n := e.count(`SELECT failures FROM notify_mail_accounts WHERE account_id = ?`, a1); n != mailFailuresToReport+1 {
		t.Fatalf("%d", n)
	}
	r.set(func(f *fakeReader) { delete(f.mailErr, a1) })
	e.pollMail()
	e.wantKinds("mailbox_failed×1 mailbox_recovered×1 mail_new×1") // 失败期间来的那封没漏
	wantContains(t, rendered(e.notes()[1]), "站内消息读取恢复正常", "账号 1：站内消息读取恢复正常")
	wantContains(t, rendered(e.last()), "账号 1：【重要通知】失败期间来的")
}

// ───────────────────────── 首页新闻 ─────────────────────────

// 第一次看时已有的只记下；之后新出现的发成 announcement_new，按文章地址去重；地址只留 https、网易主机的；
// 第一个账号不可用时换下一个；取不到只记日志。
func TestDeveloperNews(t *testing.T) {
	e, r := inboxEnv(t)
	a1, a2 := e.addAccount("账号 1"), e.addAccount("账号 2")
	r.set(func(f *fakeReader) {
		f.news = []netease.NewsItem{{Title: "以前的新闻", Link: "https://mc.163.com/news/0.html"}}
		f.newsErr[a1] = unavailable
	})
	e.svc.PollNews(e.ctx)
	e.eval()
	e.wantKinds("")
	if calls := r.take(); !slices.Equal(calls, []string{fmt.Sprintf("news %d", a1), fmt.Sprintf("news %d", a2)}) {
		t.Fatalf("%v", calls)
	}
	r.set(func(f *fakeReader) {
		f.news = append([]netease.NewsItem{
			{Title: "开发者大会报名开始", Summary: "今年在杭州", Link: "https://mc.163.com/news/1.html"},
			{Title: "别处的文章", Link: "https://evil.example.com/news.html"},
			{Title: "没有地址的新闻"},
		}, f.news...)
	})
	e.svc.PollNews(e.ctx)
	e.eval()
	e.wantKinds("announcement_new×3")
	text := rendered(e.last())
	wantContains(t, text, "网易平台公告（共 3 件）", "【首页新闻】开发者大会报名开始：今年在杭州 https://mc.163.com/news/1.html\n",
		"【首页新闻】别处的文章\n", "【首页新闻】没有地址的新闻\n")
	if strings.Contains(text, "evil.example.com") || strings.Contains(text, "以前的新闻") {
		t.Fatalf("%s", text)
	}
	e.svc.PollNews(e.ctx)
	e.eval()
	e.wantKinds("announcement_new×3")
	// 补审 E：地址带着会变的参数（每次都是新地址）：标题见过的不再发；新标题照发。
	r.set(func(f *fakeReader) {
		for i := range f.news {
			if f.news[i].Link != "" {
				f.news[i].Link += "?t=20270116"
			}
		}
		f.news = append([]netease.NewsItem{{Title: "真正的新新闻", Link: "https://mc.163.com/news/9.html?t=20270116"}}, f.news...)
	})
	e.svc.PollNews(e.ctx)
	e.eval()
	e.wantKinds("announcement_new×3 announcement_new×1")
	if it := e.last().Items[0]; it.NewsTitle != "真正的新新闻" {
		t.Fatalf("%+v", e.last().Items)
	}

	r.set(func(f *fakeReader) { f.newsErr[a2] = errors.New("网易开发者平台请求失败（HTTP 502）") })
	r.take()
	e.svc.PollNews(e.ctx)
	if calls := r.take(); len(calls) != 2 || !strings.Contains(e.logs.String(), "取开发者平台首页的新闻失败") {
		t.Fatalf("%v\n%s", calls, e.logs.String())
	}
}

// 定期清理：通知 90 天，看到过的站内消息、新闻 180 天没再看到的（一条新闻记两行：地址的摘要、标题的摘要）。
func TestPruneSeenRecords(t *testing.T) {
	e, r := inboxEnv(t)
	a1 := e.addAccount("账号 1")
	r.deliver(a1, newMail("notify", "提醒", e.clock.Now()))
	r.set(func(f *fakeReader) { f.news = []netease.NewsItem{{Title: "新闻", Link: "https://mc.163.com/1.html"}} })
	e.pollMail()
	e.svc.PollNews(e.ctx)
	e.clock.Advance(SeenRetention - time.Hour)
	if st, err := e.svc.Prune(e.ctx); err != nil || st.MailSeen != 0 || st.NewsSeen != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	e.clock.Advance(2 * time.Hour)
	if st, err := e.svc.Prune(e.ctx); err != nil || st.MailSeen != 1 || st.NewsSeen != 2 {
		t.Fatalf("%+v %v", st, err)
	}
}

// 后台的读网易 goroutine：设了 Netease 才有；按时看站内消息、给被驳回的作品取原因；Stop 时停下（正在等网易的请求跟着返回）。
func TestInboxLoop(t *testing.T) {
	e, r := inboxEnv(t)
	e.svc.Now = time.Now // 用真的钟
	e.svc.InboxEvery, e.svc.MailEvery, e.svc.NewsEvery, e.svc.WatchEvery, e.svc.DispatchEvery =
		10*time.Millisecond, 10*time.Millisecond, time.Hour, 10*time.Millisecond, 10*time.Millisecond
	a1 := e.addAccount("账号 1")
	e.addComponent(a1, "4600000000000001101", "齿轮工坊", "reviewing", catalog.PlatformPE)
	block := make(chan struct{})
	r.set(func(f *fakeReader) {
		f.feedback["4600000000000001101"] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{Text: "图标不清晰"}}, nil
		}
	})
	e.svc.Start(e.ctx)
	reviewingSeen := func() bool {
		return e.count(`SELECT COUNT(*) FROM notify_listings n JOIN listings l ON l.id = n.listing_id
			WHERE l.item_id = '4600000000000001101' AND n.status = 'reviewing'`) == 1
	}
	waitFor(t, "第一次看站内消息", func() bool {
		return e.count(`SELECT COUNT(*) FROM notify_mail_accounts WHERE baseline_at IS NOT NULL`) == 1
	})
	// 后台第一次对照记下审核中之后再改成驳回：不然它第一次看到的就是驳回，当成已有的状态只记下、不发（同下面那一处）。
	waitFor(t, "后台第一次对照记下审核中", reviewingSeen)
	r.deliver(a1, newMail("important_notice", "新的重要通知", time.Now()))
	e.addComponent(a1, "4600000000000001101", "齿轮工坊", "reject", catalog.PlatformPE)
	waitFor(t, "审核未通过和新消息的通知", func() bool {
		return strings.Contains(e.kinds(), "review_rejected×1") && strings.Contains(e.kinds(), "mail_new×1")
	})
	for _, n := range e.notes() {
		if n.Kind == KindReviewRejected && n.Items[0].Reason != "图标不清晰" {
			t.Fatalf("%+v", n.Items[0])
		}
	}
	// 退出时正在等网易：马上返回
	var once sync.Once
	r.set(func(f *fakeReader) {
		f.feedback["4600000000000001101"] = func(ctx context.Context) ([]netease.ReviewNote, error) {
			once.Do(func() { close(block) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	// 先等后台对照真的看到了审核中（记进 notify_listings），再改成驳回：后台这才会把"审核中 → 审核未通过"当成又一次审核结果、再去
	// 取原因。原来是睡 50 毫秒，竞态检测下一轮对照远不止 50 毫秒，后台可能根本没看到中间的审核中，就一直等不到下面的 block。
	e.addComponent(a1, "4600000000000001101", "齿轮工坊", "reviewing", catalog.PlatformPE)
	waitFor(t, "后台对照看到审核中", reviewingSeen)
	e.addComponent(a1, "4600000000000001101", "齿轮工坊", "reject", catalog.PlatformPE)
	waitClosed(t, "后台再取一次驳回原因（审核中 → 审核未通过）", block)
	done := make(chan struct{})
	go func() {
		e.svc.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop 没有停下读网易的 goroutine")
	}
}

// 排着的通知：同一种 30 分钟内只发一条、等合并、等原因、要持续一阵才算数的，"最近的通知"里还看不到；Pending 列出几件、
// 因为什么在等、预计几点发，安静时段里几点送到。
func TestPendingShowsWhatIsQueued(t *testing.T) {
	e, r := inboxEnv(t)
	e.svc.Gather, e.svc.Cooldown = 0, 0 // 用默认的 1 分钟合并、30 分钟间隔
	acct := e.addAccount("账号 1")
	e.addComponent(acct, "4600000000000001301", "齿轮工坊", "online", catalog.PlatformPE)
	e.eval()
	if list, err := e.svc.Pending(e.ctx); err != nil || len(list) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	// 新作品：等 1 分钟合并
	e.addComponent(acct, "4600000000000001302", "旅行背包", "reviewing", catalog.PlatformPE)
	e.eval()
	list, err := e.svc.Pending(e.ctx)
	now := e.clock.Now().Unix()
	if err != nil || len(list) != 1 || list[0].Kind != KindListingNew || list[0].Waiting != WaitGather || list[0].Count != 1 ||
		list[0].SendAt != now+60 || list[0].DeliverAt != list[0].SendAt || !strings.Contains(strings.Join(list[0].Message.Lines, ""), "旅行背包") {
		t.Fatalf("%+v %v", list, err)
	}
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×1")
	// 又一个新作品：离上一条不到 30 分钟，等间隔
	e.addComponent(acct, "4600000000000001303", "小火车", "online", catalog.PlatformPE)
	e.evalAfter(time.Minute)
	list, _ = e.svc.Pending(e.ctx)
	if len(list) != 1 || list[0].Waiting != WaitCooldown || list[0].SendAt != e.notes()[0].CreatedAt+30*60 ||
		list[0].Note != "间隔 30 分钟，上一条 "+hhmm(e.notes()[0].CreatedAt)+"，"+hhmm(list[0].SendAt)+" 合并发出" {
		t.Fatalf("%+v", list)
	}
	// 被驳回：等原因
	e.addComponent(acct, "4600000000000001301", "齿轮工坊", "reject", catalog.PlatformPE)
	e.eval()
	list, _ = e.svc.Pending(e.ctx)
	var review *PendingGroup
	for i := range list {
		if list[i].Kind == KindReviewRejected {
			review = &list[i]
		}
	}
	if review == nil || review.Waiting != WaitReason || review.Category != CategoryReview {
		t.Fatalf("%+v", list)
	}
	// 安静时段：预计 23:30 发的，08:00 之后才送到
	e.clock.Set(time.Date(2027, 1, 15, 23, 29, 0, 0, bjtime.Zone))
	e.svc.Cooldown = -1
	e.eval() // 先把攒着的发掉
	e.addComponent(acct, "4600000000000001304", "农场", "online", catalog.PlatformPE)
	e.eval()
	list, _ = e.svc.Pending(e.ctx)
	var quiet *PendingGroup
	for i := range list {
		if list[i].Kind == KindListingNew {
			quiet = &list[i]
		}
	}
	if quiet == nil || quiet.DeliverAt != time.Date(2027, 1, 16, 8, 0, 0, 0, bjtime.Zone).Unix() ||
		!strings.HasSuffix(quiet.Note, "；安静时段 23:00–08:00，01-16 08:00 送达") {
		t.Fatalf("%+v", list)
	}
	_ = r
}
