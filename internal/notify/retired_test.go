package notify

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"arris/internal/db"
	"arris/internal/statements"
)

// 结算期类只提醒网易出了新的结算单（负责人 2026-12-10 定）：升级前留下的到账未录 / 到账已按结算单填入——记着的状态删掉（不发、
// 不发恢复），排着没发的送达记录（飞书等着发的、QQ 存着的）记成过期、QQ 不带出；历史照旧看得到；手动重发 409 kind_retired。
// 别的种类照常。
func TestRetiredLeftoversDoNotGoOut(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	fs := e.channel("飞书")
	qq := e.qqChannel()
	missing := e.notifyNow(KindBankMissing, Item{PeriodID: 3, PeriodLabel: "2026-12", AccountLabels: []string{"账号 1"}})
	filled := e.notifyNow(KindBankFilled, Item{PeriodID: 3, PeriodLabel: "2026-12", AccountLabel: "账号 1", Platform: "pe"})
	other := e.notifyNow(KindSharesMissing, Item{ComponentName: "齿轮工坊"})
	now := e.clock.Now().Unix()
	payload, err := encodeItem(Item{PeriodID: 4, PeriodLabel: "2027-01"})
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)`,
		condKey(KindBankMissing, 4), KindBankMissing, payload, now-120, now-120, now-120)
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at, notified_at, notification_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, condKey(KindBankMissing, 3), KindBankMissing, payload, now-86400, now, now-86400, now-13*3600, missing)
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)`,
		condKey(KindBankFilled, 9), KindBankFilled, payload, now-120, now-120, now-120)

	// QQ：存着的不带出（还没收掉之前也挡住）。
	held, err := e.svc.HeldQQ(e.ctx, e.conn, qq, 10, e.clock.Now())
	if err != nil || len(held) != 1 || held[0].NotificationID != other {
		t.Fatalf("QQ 带出：%+v %v", held, err)
	}
	// 发送前收掉：飞书上等着发的、QQ 存着的都记成过期。
	e.svc.DeliverDue(e.ctx)
	for _, id := range []int64{missing, filled} {
		for _, ch := range []int64{fs, qq} {
			if d := e.delivery(id, ch); d.Status != "expired" || d.Note != noteRetired {
				t.Fatalf("通知 %d 渠道 %d：%+v", id, ch, d)
			}
		}
	}
	if d := e.delivery(other, fs); d.Status != "sent" {
		t.Fatalf("别的种类照常发：%+v", d)
	}
	if got := len(e.feishu.received()); got != 1 {
		t.Fatalf("飞书只收到一条：%d", got)
	}
	// 对照：记着的状态删掉，什么都不发。
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind IN (?, ?)`, KindBankMissing, KindBankFilled); n != 0 {
		t.Fatalf("状态没删：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM notifications`); n != 3 {
		t.Fatalf("不该再有通知：%d", n)
	}
	// 历史照旧：排得出来。
	rec, err := e.svc.Record(e.ctx, missing)
	if err != nil || rec.Message.Title != "结算期到账未录入" {
		t.Fatalf("%+v %v", rec, err)
	}
	// 手动重发：拒绝。
	if _, err := e.svc.Resend(e.ctx, missing, 0); !isCode(err, "kind_retired") {
		t.Fatalf("%v", err)
	}
}

// 每日汇总不列不再往外发的种类（升级前发过、还没处理的到账未录）。
func TestDigestSkipsRetiredKinds(t *testing.T) {
	e := newEnv(t)
	e.channel("飞书")
	now := e.clock.Now().Unix() // 16:00，过了汇总的钟点（10 点）
	item := func(it Item) string {
		raw, err := encodeItem(it)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	conds := map[string]*condRow{
		"bank_missing:3": {key: "bank_missing:3", kind: KindBankMissing, payload: item(Item{PeriodLabel: "2026-12"}), firstSeen: now - 86400,
			notifiedAt: sql.NullInt64{Int64: now - 13*3600, Valid: true}},
		"payout_due:7": {key: "payout_due:7", kind: KindPayoutDue, payload: item(Item{MemberID: 7, MemberName: "成员"}), firstSeen: now - 86400,
			notifiedAt: sql.NullInt64{Int64: now - 13*3600, Valid: true}},
	}
	if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		n, err := e.svc.digest(e.ctx, tx, conds, now, DefaultSettings())
		if err == nil && n != 1 {
			err = fmt.Errorf("汇总 %d 条", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d := e.last()
	if d.Kind != KindDigest || len(d.Items) != 1 || d.Items[0].Kind != KindPayoutDue {
		t.Fatalf("%+v", d)
	}
}

// 建渠道时补发最近没人收到的通知：不再往外发的种类不补。
func TestAttachOrphansSkipsRetiredKinds(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	filled := e.notifyNow(KindBankFilled, Item{PeriodLabel: "2026-12", AccountLabel: "账号 1", Platform: "pe"})
	other := e.notifyNow(KindStatementNew, Item{PeriodLabel: "2026-12", AccountLabel: "账号 1", Platform: "pe"})
	ch := e.channel("新渠道")
	if n := e.count(`SELECT COUNT(*) FROM notify_deliveries WHERE notification_id = ?`, filled); n != 0 {
		t.Fatalf("不该补：%d", n)
	}
	if d := e.delivery(other, ch); d.Status != "pending" {
		t.Fatalf("网易结算单照补：%+v", d)
	}
}

// 同一个月四个"账号 × 平台"的结算单先后几分钟内出现（每分钟读一次）：等 1 分钟合并、这一种两条之间隔 2 分钟（r25 C2，原来是
// 30 分钟：后到的要等半小时）——第 0、1 分钟到的合成一条（第 1 分钟发），第 3 分钟到的第 4 分钟发，第 6 分钟到的第 7 分钟发；
// 每件出现后最多 1 分钟就发出，一件不丢。每条末尾都是「开票；录入新结算期」、各只一次。发到渠道上按"每条通知在这个渠道上送达
// 一次"来看（送达记录是已发出、只发了一次，这个渠道的地址上每条通知的消息正好一条），不数假飞书一共收到几个请求（b140）。
func TestStatementArrivalsMinutesApart(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	ch := e.channel("群")
	put := func(id int64, account int64, platform string) {
		t.Helper()
		ev := statements.Event{StatementID: id, AccountID: account, AccountLabel: fmt.Sprintf("账号 %d", account), Platform: platform,
			Month: "2026-12"}
		if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error { return e.svc.StatementEvent(e.ctx, tx, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	arrivals := map[int][]func(){ // 第几分钟读到的
		0: {func() { put(1, 1, "pe") }},
		1: {func() { put(2, 1, "pc") }},
		3: {func() { put(3, 2, "pe") }},
		6: {func() { put(4, 2, "pc") }},
	}
	for minute := 0; minute <= 40; minute++ {
		for _, f := range arrivals[minute] {
			f()
		}
		e.eval()
		e.clock.Advance(time.Minute)
	}
	e.wantKinds("statement_new×2 statement_new×1 statement_new×1")
	notes := e.notes()
	start := notes[0].CreatedAt - 60 // 第 0 分钟
	for i, want := range []int64{1, 4, 7} {
		if got := (notes[i].CreatedAt - start) / 60; got != want {
			t.Fatalf("第 %d 条在第 %d 分钟发，应为第 %d 分钟", i+1, got, want)
		}
	}
	seen := map[string]bool{}
	for _, n := range e.notes() {
		for _, it := range n.Items {
			seen[it.AccountLabel+"/"+it.Platform] = true
		}
		if text := rendered(n); strings.Count(text, statementAction) != 1 {
			t.Fatalf("要做的事只出现一次：%q", text)
		}
		if text := QQText(n); strings.Count(text, statementAction) != 1 || qqAmount(text) {
			t.Fatalf("QQ：%q", text)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("一件不丢：%v", seen)
	}
	// 发到飞书：每条通知在这个渠道上送达一次，这个渠道的地址上每条正好一条消息，各带一次要做的事。
	e.svc.DeliverDue(e.ctx)
	bodies := e.feishu.receivedAt("/open-apis/bot/v2/hook/" + testToken)
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf(format+"\n%s\n日志：%s", append(args, e.feishu.dump(), e.logs.String())...)
	}
	for _, n := range notes {
		if d := e.delivery(n.ID, ch); d.Status != "sent" || d.Attempts != 1 {
			fail("通知 %d 送达：%+v", n.ID, d)
		}
		var lines []string
		for _, it := range n.Items {
			lines = append(lines, "（"+it.AccountLabel+" · "+platformName(it.Platform)+"）")
		}
		matched := 0
		for _, b := range bodies {
			all := true
			for _, l := range lines {
				all = all && strings.Contains(b, l)
			}
			if all && strings.Count(b, "网易已出") == len(lines) {
				matched++
				if strings.Count(b, statementAction) != 1 || !strings.Contains(b, "网易结算单") {
					fail("飞书：%s", b)
				}
			}
		}
		if matched != 1 {
			fail("通知 %d 在这个渠道上的消息有 %d 条", n.ID, matched)
		}
	}
	if len(bodies) != len(notes) {
		fail("这个渠道的地址上收到 %d 条，应为 %d 条", len(bodies), len(notes))
	}
}

// QQ 的行数放不下全部"账号 × 平台"时少列几行（多出来的说个数），「开票；录入新结算期」一定在最后一行。
func TestStatementQQTextKeepsAction(t *testing.T) {
	var items []Item
	for i := 1; i <= 12; i++ {
		items = append(items, Item{AccountLabel: fmt.Sprintf("账号 %d", i), Platform: "pe", PeriodLabel: "2026-12"})
	}
	text := QQText(Notification{Kind: KindStatementNew, Items: items, CreatedAt: time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC).Unix()})
	lines := strings.Split(text, "\n")
	if len(lines) != 1+(qqMaxLines-1)+1+1 || lines[len(lines)-1] != statementAction ||
		lines[len(lines)-2] != fmt.Sprintf("……另有 %d 件", 12-(qqMaxLines-1)) || !strings.HasPrefix(lines[0], "【网易结算单（共 12 件）】") {
		t.Fatalf("%q", text)
	}
	for _, l := range lines {
		if utf8.RuneCountInString(l) > qqMaxLineRunes {
			t.Fatalf("行太长：%q", l)
		}
	}
	// 件数少时照常全列。
	one := QQText(Notification{Kind: KindStatementNew, Items: items[:1]})
	if got := strings.Split(one, "\n"); len(got) != 3 || got[1] != "网易已出 2026-12 的结算单（账号 1 · 手机版）" || got[2] != statementAction {
		t.Fatalf("%q", one)
	}
	// 别的种类没有这一行、行数不变。
	other := QQText(Notification{Kind: KindSharesMissing, Items: items})
	if strings.Contains(other, statementAction) || len(strings.Split(other, "\n")) != 1+qqMaxLines+1 {
		t.Fatalf("%q", other)
	}
}
