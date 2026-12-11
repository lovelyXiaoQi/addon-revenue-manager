package qqchan

import (
	"strings"
	"testing"

	"arris/internal/notify"
)

// confirmIn 在 group 里以群主身份发确认码，等回复，返回回复的文字。
func (e *env) confirmIn(group string) string {
	e.t.Helper()
	code, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: e.users["boss"], Username: "boss"})
	if err != nil {
		e.t.Fatal(err)
	}
	n := len(e.fake.snapshot())
	e.at(group, memberOwn, "owner", "确认群 "+code.Code)
	s := e.waitSends(n + 1)
	return s[n].content
}

// 确认目标群的那一刻还没有 QQ 渠道：在同一个事务里建一个——启用、默认类别、名字"QQ 群"；审计看得出是确认群时自动建的；
// 回复里说通知会发到本群；确认之前 24 小时里没有任何渠道收到的通知补上（先存着）。
func TestConfirmCreatesQQChannel(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	e.configure()
	before, err := e.notify.Post(e.ctx, notify.KindListingMissing, []notify.Item{{ComponentID: 1, ComponentName: "确认之前的", Platform: "pe"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.confirmIn(groupA); got != textTargetRouted {
		t.Fatalf("%q", got)
	}
	chID, active, ok, err := notify.QQChannel(e.ctx, e.conn)
	if err != nil || !ok || !active {
		t.Fatalf("应建好启用的 QQ 渠道：%d %v %v %v", chID, active, ok, err)
	}
	e.chID = chID
	ch, err := e.notify.Channel(e.ctx, chID)
	if err != nil || ch.Name != notify.QQChannelAutoName || strings.Join(ch.Categories, ",") != strings.Join(notify.DefaultCategories(), ",") {
		t.Fatalf("%+v %v", ch, err)
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ?`, notify.ActionChannelCreated).Scan(&detail); err != nil ||
		!strings.Contains(detail, notify.QQChannelAutoSource) {
		t.Fatalf("审计：%q %v", detail, err)
	}
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ?`, ActionTargetConfirmed).Scan(&detail); err != nil ||
		!strings.Contains(detail, `"channel_created":true`) {
		t.Fatalf("确认群的审计：%q %v", detail, err)
	}
	if status, _, _, _ := e.delivery(before); status != "held" && status != "sent" {
		t.Fatalf("确认之前的通知没补上：%s", status)
	}
	// 再确认一次（同一个群）：不再建
	if got := e.confirmIn(groupA); got != textTargetRouted {
		t.Fatalf("%q", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_channels`); n != 1 {
		t.Fatalf("建了 %d 个", n)
	}
}

// 已经有 QQ 渠道（换目标群）：不动它；停用着的照样停用，回复里不说通知会发到本群。
func TestConfirmKeepsExistingChannel(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	e.configure()
	off := false
	ch, err := e.notify.CreateChannel(e.ctx, notify.ChannelInput{Type: notify.ChannelQQ, Name: "我的 QQ", IsActive: &off})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.confirmIn(groupA); got != textTargetConfirmed {
		t.Fatalf("%q", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_channels`); n != 1 {
		t.Fatalf("建了 %d 个", n)
	}
	if got, err := e.notify.Channel(e.ctx, ch.ID); err != nil || got.IsActive || got.Name != "我的 QQ" {
		t.Fatalf("%+v %v", got, err)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND detail LIKE ?`, notify.ActionChannelCreated, "%"+notify.QQChannelAutoSource+"%"); n != 0 {
		t.Fatal("不该有自动建的审计")
	}
}

// 名字和已有的渠道重名：依次加序号。
func TestAutoChannelNameTaken(t *testing.T) {
	e := newEnv(t)
	e.user("boss", false)
	e.configure()
	e.exec(`INSERT INTO notify_channels (type, name, is_active, categories, created_at, updated_at) VALUES ('feishu', ?, 1, '[]', 0, 0),
		('feishu', ?, 1, '[]', 0, 0)`, notify.QQChannelAutoName, notify.QQChannelAutoName+" 2")
	e.confirmIn(groupA)
	var name string
	if err := e.conn.QueryRow(`SELECT name FROM notify_channels WHERE type = 'qq'`).Scan(&name); err != nil || name != notify.QQChannelAutoName+" 3" {
		t.Fatalf("%q %v", name, err)
	}
}

// 只在确认的那一刻建：已经确认了目标群、却没有 QQ 渠道（管理员删掉了）的，重启时不补建。
func TestNoAutoChannelOnStart(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.target(groupA)
	e.rt.Stop()
	e.rt = e.newRuntime()
	e.start(e.rt)
	e.idle()
	if n := e.count(`SELECT COUNT(*) FROM notify_channels`); n != 0 {
		t.Fatalf("启动时补建了 %d 个", n)
	}
}
