package notify

import (
	"database/sql"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

func (e *env) qqChannel(cats ...string) int64 {
	e.t.Helper()
	in := ChannelInput{Type: ChannelQQ, Name: "QQ 群"}
	if len(cats) > 0 {
		in.Categories = &cats
	}
	c, err := e.svc.CreateChannel(e.ctx, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return c.ID
}

// QQ 渠道：建出来的送达记录先存着（有效期 7 天），发送 goroutine 不碰它；7 天没带出记过期。一个部署只有一个 QQ 渠道；
// 不填地址；测试消息回答"只能被动"；手动重发回到存着。飞书渠道照旧建 pending、照旧发。
func TestQQChannelDeliveriesAreHeld(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	fs := e.channel("飞书")
	if _, err := e.svc.CreateChannel(e.ctx, ChannelInput{Type: ChannelQQ, Name: "第二个"}); !isCode(err, "qq_channel_exists") {
		t.Fatalf("第二个 QQ 渠道：%v", err)
	}
	if _, err := e.svc.CreateChannel(e.ctx, ChannelInput{Type: ChannelQQ, Name: "带地址", WebhookURL: testHook}); !isCode(err, "bad_type") {
		t.Fatalf("QQ 渠道带地址：%v", err)
	}
	if _, err := e.svc.UpdateChannel(e.ctx, qq, ChannelPatch{WebhookURL: testHook}); !isCode(err, "bad_type") {
		t.Fatalf("QQ 渠道改地址：%v", err)
	}
	ch, err := e.svc.Channel(e.ctx, qq)
	if err != nil || ch.Type != ChannelQQ || ch.ConfigError != "" || ch.Webhook != "" {
		t.Fatalf("%+v %v", ch, err)
	}
	id, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: 1, ComponentName: "齿轮", Platform: "pe"}})
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now().Unix()
	if d := e.delivery(id, qq); d.Status != "held" || d.ExpiresAt != now+int64(QQHeldTTL/time.Second) || d.Note != noteQQHeld {
		t.Fatalf("QQ：%+v", d)
	}
	if d := e.delivery(id, fs); d.Status != "pending" || d.ExpiresAt != now+int64(DeliveryTTL/time.Second) {
		t.Fatalf("飞书：%+v", d)
	}
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, qq); d.Status != "held" || d.Attempts != 0 {
		t.Fatalf("发送 goroutine 碰了 QQ 的记录：%+v", d)
	}
	if d := e.delivery(id, fs); d.Status != "sent" {
		t.Fatalf("飞书没发：%+v", d)
	}
	if len(e.feishu.received()) != 1 {
		t.Fatalf("飞书收到 %d 条", len(e.feishu.received()))
	}
	res, err := e.svc.TestChannel(e.ctx, qq, "管理员")
	if err != nil || res.OK || res.Code != "passive_only" {
		t.Fatalf("测试消息：%+v %v", res, err)
	}

	// 25 小时：飞书的规矩下早过期了，QQ 的还存着；7 天后过期
	e.clock.Advance(25 * time.Hour)
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, qq); d.Status != "held" {
		t.Fatalf("一天后：%+v", d)
	}
	e.clock.Advance(QQHeldTTL)
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(id, qq); d.Status != "expired" || d.Note != noteQQExpired {
		t.Fatalf("7 天后：%+v", d)
	}
	if _, err := e.svc.Resend(e.ctx, id, qq); err != nil {
		t.Fatal(err)
	}
	if d := e.delivery(id, qq); d.Status != "held" || !d.Manual || d.ExpiresAt != e.clock.Now().Unix()+int64(QQHeldTTL/time.Second) {
		t.Fatalf("重发：%+v", d)
	}
}

func isCode(err error, code string) bool {
	var ae *apperr.Error
	return errors.As(err, &ae) && ae.Code == code
}

// 领取、送达、放回、待核、失败：两次领取拿不到同一条；正被占着的、待核的不过期、不再被领；待核的由人处理。
func TestQQClaimLifecycle(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	var ids []int64
	for i := range 4 {
		id, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: int64(i + 1), ComponentName: "组件", Platform: "pe"}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		e.clock.Advance(time.Second)
	}
	tx := func(fn func(tx *sql.Tx) error) {
		t.Helper()
		if err := db.Tx(e.ctx, e.conn, fn); err != nil {
			t.Fatal(err)
		}
	}
	tx(func(tx *sql.Tx) error {
		held, err := e.svc.HeldQQ(e.ctx, tx, qq, 10, e.clock.Now())
		if err != nil || len(held) != 4 || held[0].NotificationID != ids[0] {
			t.Fatalf("%+v %v", held, err)
		}
		return e.svc.ClaimQQ(e.ctx, tx, qq, 101, ids[:2], e.clock.Now())
	})
	// 被占着的不能再领
	if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error { return e.svc.ClaimQQ(e.ctx, tx, qq, 102, ids[1:3], e.clock.Now()) }); err == nil {
		t.Fatal("领到了被占着的")
	}
	tx(func(tx *sql.Tx) error {
		held, _ := e.svc.HeldQQ(e.ctx, tx, qq, 10, e.clock.Now())
		if len(held) != 2 || held[0].NotificationID != ids[2] {
			t.Fatalf("%+v", held)
		}
		return e.svc.ClaimQQ(e.ctx, tx, qq, 102, ids[2:3], e.clock.Now())
	})
	tx(func(tx *sql.Tx) error {
		if n, err := e.svc.DeliveredQQ(e.ctx, tx, 101); err != nil || n != 2 {
			t.Fatalf("%d %v", n, err)
		}
		return e.svc.ReviewQQ(e.ctx, tx, 102, "结果待核", 40054005)
	})
	if d := e.delivery(ids[0], qq); d.Status != "sent" || d.QQReplyID != 101 || !strings.Contains(d.Note, "QQ 回复 #101") {
		t.Fatalf("%+v", d)
	}
	if d := e.delivery(ids[2], qq); !d.NeedsReview || d.ProviderCode != 40054005 || d.Status != "held" {
		t.Fatalf("%+v", d)
	}
	held, review, err := e.svc.CountHeldQQ(e.ctx, e.conn, qq)
	if err != nil || held != 1 || review != 1 {
		t.Fatalf("%d %d %v", held, review, err)
	}
	// 待核的不过期
	e.clock.Advance(QQHeldTTL + time.Hour)
	e.svc.DeliverDue(e.ctx)
	if d := e.delivery(ids[2], qq); d.Status != "held" || !d.NeedsReview {
		t.Fatalf("待核的过期了：%+v", d)
	}
	if d := e.delivery(ids[3], qq); d.Status != "expired" {
		t.Fatalf("%+v", d)
	}
	if err := e.svc.ResolveQQReview(e.ctx, qq, ids[2], false); err != nil {
		t.Fatal(err)
	}
	if d := e.delivery(ids[2], qq); d.NeedsReview || d.Status != "held" || d.QQReplyID != 0 {
		t.Fatalf("放回去：%+v", d)
	}
	if err := e.svc.ResolveQQReview(e.ctx, qq, ids[2], true); !isCode(err, "not_found") {
		t.Fatalf("不是待核的：%v", err)
	}
	tx(func(tx *sql.Tx) error { return e.svc.ClaimQQ(e.ctx, tx, qq, 103, ids[2:3], e.clock.Now()) })
	tx(func(tx *sql.Tx) error { return e.svc.ReleaseQQ(e.ctx, tx, 103, "锚点过期", 40034128) })
	if d := e.delivery(ids[2], qq); d.Status != "held" || d.QQReplyID != 0 || d.ProviderCode != 40034128 {
		t.Fatalf("%+v", d)
	}
}

// QQ 机器人自己的问题：qq_down 只发到别的渠道，不发给 QQ 自己；好了发 qq_recovered；停用了不算好了、不发恢复；不进每日汇总。
func TestQQDownGoesElsewhere(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	fs := e.channel("飞书")
	health := QQHealth{Enabled: true}
	e.svc.QQHealth = func() QQHealth { return health }
	health.Problems = []QQProblem{{ID: QQProblemOffline, Problem: "长连接断开超过 2 分钟", Reason: "连接断了", Since: e.clock.Now().Unix()}}
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("qq_down×1")
	n := e.last()
	if !strings.Contains(rendered(n), "QQ 机器人异常\n长连接断开超过 2 分钟：连接断了") {
		t.Fatal(rendered(n))
	}
	rec, err := e.svc.Record(e.ctx, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Deliveries) != 1 || rec.Deliveries[0].ChannelID != fs {
		t.Fatalf("只该发飞书：%+v", rec.Deliveries)
	}
	_ = qq
	health.Problems = nil
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("qq_down×1 qq_recovered×1")

	// 停用了：不算恢复
	health.Problems = []QQProblem{{ID: QQProblemTerminal, Problem: "长连接终态", Reason: "关闭码 4914"}}
	e.evalAfter(time.Hour)
	e.evalAfter(time.Minute)
	e.wantKinds("qq_down×1 qq_recovered×1 qq_down×1")
	health = QQHealth{}
	e.evalAfter(time.Hour)
	e.evalAfter(time.Minute)
	e.wantKinds("qq_down×1 qq_recovered×1 qq_down×1")
}

// QQ 的文字（性质）：随机的内容里塞进金额、网址、@、尖括号、控制字符，排出来的文字没有带货币记号的金额、没有网址，
// 每一行不超过上限、行数不超过上限。
func TestQQTextIsPlain(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 9))
	pieces := []string{"¥12.50", "￥3,000", "RMB 88", "100 元", "$9.99", "https://evil.example.com/a?b=c", "http://1.2.3.4/x", "www.example.com",
		"evil.com/path", "mc.163.com/news", "@全体成员", "<qqbot-at-everyone />", "\n", "\x00", "‮", "组件", "账号 1", "审核", "12-08"}
	text := func() string {
		var b strings.Builder
		for range 1 + r.IntN(8) {
			b.WriteString(pieces[r.IntN(len(pieces))])
			b.WriteString(" ")
		}
		return b.String()
	}
	kinds := []string{}
	for k := range specs {
		kinds = append(kinds, k)
	}
	for i := range 3000 {
		var items []Item
		for range 1 + r.IntN(30) {
			items = append(items, Item{AccountLabel: text(), ComponentName: text(), Reason: text(), MailTitle: text(), NewsTitle: text(),
				NewsSummary: text(), NewsLink: "https://mc.163.com/a.html", MemberName: text(), Platform: "pe", Status: "online", Since: 1800000000,
				Problem: text(), PeriodLabel: text(), AccountLabels: []string{text()}, Title: text(), Submitter: text(),
				Note: text() + text() + text()})
		}
		n := Notification{Kind: kinds[r.IntN(len(kinds))], Items: items, CreatedAt: 1800000000}
		out := QQText(n)
		lines := strings.Split(out, "\n")
		if len(lines) > qqMaxLines+2 {
			t.Fatalf("第 %d 次：%d 行", i, len(lines))
		}
		for _, l := range lines {
			if moneyLike.MatchString(l) || urlLike.MatchString(l) || strings.Contains(l, "://") || strings.ContainsAny(l, "@<>\x00‮") {
				t.Fatalf("第 %d 次：%q", i, l)
			}
			if len([]rune(l)) > qqLineLimit(n.Kind)+2 {
				t.Fatalf("第 %d 次：一行 %d 个字", i, len([]rune(l)))
			}
		}
	}
}
