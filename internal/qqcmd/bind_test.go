package qqcmd

import (
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
)

func (fx *fixture) newCode(name string) string {
	fx.t.Helper()
	c, err := fx.svc.Bindings().NewCode(fx.ctx, Actor{UserID: fx.users[name], Username: name, IP: "192.0.2.7"})
	if err != nil {
		fx.t.Fatal(err)
	}
	if len(c.Code) != CodeDigits || strings.Trim(c.Code, "0123456789") != "" || c.ExpiresAt != fx.clock.Now().Add(CodeTTL).Unix() {
		fx.t.Fatalf("码：%+v", c)
	}
	return c.Code
}

// auditText 是审计表里全部的文字（对象、详情、操作人、来源），用来确认码和编号没有写进去。
func (fx *fixture) auditText() string {
	fx.t.Helper()
	rows, err := fx.conn.Query(`SELECT action || '|' || COALESCE(target, '') || '|' || COALESCE(detail, '') || '|' || COALESCE(username, '') || '|' ||
		COALESCE(ip, '') FROM audit_log ORDER BY id`)
	if err != nil {
		fx.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			fx.t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// 绑定的全流程：网页上生成码 → 群里"绑定 <码>" → 回"已绑定 显示名"和这个账号现在能用的指令（不回显码）→ 之后按这个账号查询。码用过即作废，
// 库里只有摘要；审计里有生成码、绑定两行，没有码、群的编号和匿名编号。
func TestBindFlow(t *testing.T) {
	fx := newFixture(t)
	code := fx.newCode("own")
	if n := fx.count(`SELECT COUNT(*) FROM qq_bind_codes WHERE digest = ?`, code); n != 0 {
		t.Fatal("库里不该有明文")
	}
	s := fx.sender()
	res := fx.ask(s, "绑定 "+code)
	if res.Reply != "已绑定 OWN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" || res.Outcome != OutcomeBound || res.UserID != fx.users["own"] || res.Command != KindBind {
		t.Fatalf("绑定：%+v", res)
	}
	if strings.Contains(res.Reply, code) {
		t.Fatal("回复不该带码")
	}
	var nickname string
	if err := fx.conn.QueryRow(`SELECT nickname FROM qq_bindings WHERE openid = ? AND user_id = ?`, s.SenderID, fx.users["own"]).Scan(&nickname); err != nil || nickname != "群昵称" {
		t.Fatalf("绑定行：%q %v", nickname, err)
	}
	if n := fx.count(`SELECT COUNT(*) FROM qq_bind_codes`); n != 0 {
		t.Fatalf("用过的码应删掉：%d", n)
	}
	fx.clock.Advance(13 * time.Second)
	if got := fx.reply(s, "今日流水"); got != "今日流水 12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20" {
		t.Fatalf("绑定之后查询：%q", got)
	}
	// 用过的码别人再用：无效（同不存在的码一句话）。
	if got := fx.reply(fx.sender(), "绑定 "+code); got != TextBadCode {
		t.Fatalf("用过的码：%q", got)
	}
	audits := fx.auditText()
	for _, secret := range []string{code, s.SenderID, s.GroupID, "群昵称"} {
		if strings.Contains(audits, secret) {
			t.Fatalf("审计里不该有 %q：\n%s", secret, audits)
		}
	}
	if !strings.Contains(audits, "qq.bind_code_created|") || !strings.Contains(audits, `qq.binding_created|`) ||
		!strings.Contains(audits, `{"scene":"group"}|own|qq`) {
		t.Fatalf("审计：\n%s", audits)
	}
	if list, err := fx.svc.Bindings().List(fx.ctx, fx.users["own"]); err != nil || len(list) != 1 || list[0].Scene != SceneGroup ||
		list[0].Nickname != "群昵称" || list[0].CreatedAt != at(10, 0).Unix() {
		t.Fatalf("列出：%+v %v", list, err)
	}
}

// 过期的、被新码作废的都无效；码对、但发送者已经绑着别的账号、或账号在这个群里已经绑着别人时拒绝，码不作废、不覆盖；
// 同一个发送者再绑同一个账号照样成功（码用掉）；账号在用码之前停用了：拒绝，不绑。
func TestBindFailures(t *testing.T) {
	fx := newFixture(t)
	expired := fx.newCode("all")
	fx.clock.Advance(CodeTTL)
	if got := fx.reply(fx.sender(), "绑定 "+expired); got != TextBadCode {
		t.Fatalf("过期的码：%q", got)
	}

	old := fx.newCode("own")
	fresh := fx.newCode("own")
	if got := fx.reply(fx.sender(), "绑定 "+old); got != TextBadCode {
		t.Fatalf("被新码作废的：%q", got)
	}
	s := fx.sender()
	if got := fx.reply(s, "绑定 "+fresh); got != "已绑定 OWN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" {
		t.Fatalf("新码：%q", got)
	}

	// 发送者已经绑着 own，再用 all 的码：拒绝，码还能给别人用。
	allCode := fx.newCode("all")
	if res := fx.ask(s, "绑定 "+allCode); res.Reply != TextSenderTaken || res.Outcome != OutcomeSenderTaken || res.UserID != 0 {
		t.Fatalf("同一个匿名编号绑第二个账号：%+v", res)
	}
	fx.clock.Advance(13 * time.Second)
	if got := fx.reply(fx.sender(), "绑定 "+allCode); got != "已绑定 ALL。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行／作品状态／待处理事项／拉取状态；随时发「帮助」再看" {
		t.Fatalf("码没被作废：%q", got)
	}
	var owner int64
	if err := fx.conn.QueryRow(`SELECT user_id FROM qq_bindings WHERE openid = ?`, s.SenderID).Scan(&owner); err != nil || owner != fx.users["own"] {
		t.Fatalf("不该被覆盖：%d %v", owner, err)
	}

	// own 在 g1 已经绑着 s，别人用 own 的新码：拒绝；同一个码在另一个群里能用。
	again := fx.newCode("own")
	if got := fx.reply(fx.sender(), "绑定 "+again); got != TextUserTaken {
		t.Fatalf("同一个账号绑第二个匿名编号：%q", got)
	}
	other := fx.sender()
	other.GroupID = "g2"
	if got := fx.reply(other, "绑定 "+again); got != "已绑定 OWN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" {
		t.Fatalf("另一个群：%q", got)
	}

	// s 再用 own 的码：本来就绑着，回已绑定，码用掉。
	same := fx.newCode("own")
	if res := fx.ask(s, "绑定 "+same); res.Reply != "已绑定 OWN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" || res.Outcome != OutcomeAlreadyBound {
		t.Fatalf("同一个账号再绑：%+v", res)
	}
	fx.clock.Advance(13 * time.Second)
	if n := fx.count(`SELECT COUNT(*) FROM qq_bind_codes WHERE user_id = ?`, fx.users["own"]); n != 0 {
		t.Fatalf("码应用掉：%d", n)
	}

	// 账号在用码之前停用：拒绝，不绑。
	fx.user("leaver", userSpec{roles: []string{"member"}})
	leaving := fx.newCode("leaver")
	fx.exec(`UPDATE users SET is_active = 0 WHERE id = ?`, fx.users["leaver"])
	if got := fx.reply(fx.sender(), "绑定 "+leaving); got != TextUnusable {
		t.Fatalf("停用之后用码：%q", got)
	}
	if n := fx.count(`SELECT COUNT(*) FROM qq_bindings WHERE user_id = ?`, fx.users["leaver"]); n != 0 {
		t.Fatal("停用的账号不该绑上")
	}
}

// 绑定码的失败另计：每个发送者 10 分钟里最多失败 5 次（格式不对也算），到了以后回一次"绑定尝试过多"、之后静默，码对了也不受理；
// 窗口过去恢复。整个机器人 10 分钟里最多失败 20 次。成功不算失败；绑定不占普通指令的限次。
func TestBindAttemptLimits(t *testing.T) {
	fx := newFixture(t)
	w := fx.sender()
	w.At = at(10, 0)
	for i, text := range []string{"绑定 00000000", "绑定 123", "绑定", "绑定 00000001", "绑定 00000002"} {
		if res := fx.ask(w, text); res.Outcome != OutcomeBadCode && res.Outcome != OutcomeBadArgs {
			t.Fatalf("第 %d 次失败：%+v", i+1, res)
		}
	}
	code := fx.newCode("own")
	if res := fx.ask(w, "绑定 "+code); res.Reply != TextBindLocked || res.Outcome != OutcomeBindLocked {
		t.Fatalf("到了上限：%+v", res)
	}
	if res := fx.ask(w, "绑定 "+code); res.Reply != "" || res.Outcome != OutcomeBindThrottled {
		t.Fatalf("之后静默：%+v", res)
	}
	if res := fx.ask(w, "帮助"); res.Reply != TextHelpNotBound {
		t.Fatalf("绑定不占普通指令的限次：%+v", res)
	}
	w.At = at(10, 10).Add(time.Second)
	fx.clock.Advance(4 * time.Minute) // 码还没过期
	if got := fx.ask(w, "绑定 "+code); got.Reply != "已绑定 OWN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行；随时发「帮助」再看" {
		t.Fatalf("窗口过去之后：%+v", got)
	}

	// 整个机器人：4 个人各失败 5 次，第 5 个人码对了也不受理；成功的那几次不算。
	fx2 := newFixture(t)
	now := at(11, 0)
	for range 2 { // 先成功两次：不占失败的名额
		s := fx2.sender()
		s.At = now
		name := []string{"all", "own"}[fx2.next%2]
		if res := fx2.ask(s, "绑定 "+fx2.newCode(name)); res.Outcome != OutcomeBound {
			t.Fatalf("成功：%+v", res)
		}
	}
	for range BindFailuresPerBot / BindFailuresPerSender {
		s := fx2.sender()
		for range BindFailuresPerSender {
			s.At = now
			fx2.ask(s, "绑定 99999999")
		}
	}
	last := fx2.sender()
	last.At = now
	if res := fx2.ask(last, "绑定 "+fx2.newCode("admin")); res.Reply != TextBindLocked {
		t.Fatalf("整个机器人到了上限：%+v", res)
	}

	// 码对了、但冲突没绑上的也算失败：拿着一个对的码不能无限次地试。
	fx3 := newFixture(t)
	taken := fx3.bound("own")
	taken.At = at(12, 0)
	code = fx3.newCode("all")
	for range BindFailuresPerSender {
		if res := fx3.ask(taken, "绑定 "+code); res.Reply != TextSenderTaken {
			t.Fatalf("冲突：%+v", res)
		}
	}
	if res := fx3.ask(taken, "绑定 "+code); res.Reply != TextBindLocked {
		t.Fatalf("冲突也算失败：%+v", res)
	}
}

// 解绑：只能解自己的（别人的、不存在的 404），写审计；解绑之后这个发送者回到没绑定。
func TestUnbind(t *testing.T) {
	fx := newFixture(t)
	s := fx.sender()
	fx.ask(s, "绑定 "+fx.newCode("own"))
	list, err := fx.svc.Bindings().List(fx.ctx, fx.users["own"])
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	id := list[0].ID
	err = fx.svc.Bindings().Unbind(fx.ctx, Actor{UserID: fx.users["all"], Username: "all", IP: "192.0.2.8"}, id)
	if e, ok := apperr.As(err); !ok || e.Code != "not_found" {
		t.Fatalf("解别人的：%v", err)
	}
	if err := fx.svc.Bindings().Unbind(fx.ctx, Actor{UserID: fx.users["own"], Username: "own", IP: "192.0.2.7"}, id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fx.auditText(), "qq.binding_deleted|"+itoa(id)+`|{"scene":"group"}|own|192.0.2.7`) {
		t.Fatalf("审计：\n%s", fx.auditText())
	}
	fx.clock.Advance(13 * time.Second)
	if got := fx.reply(s, "今日流水"); got != TextNotBound {
		t.Fatalf("解绑之后：%q", got)
	}
	if err := fx.svc.Bindings().Unbind(fx.ctx, Actor{UserID: fx.users["own"], Username: "own"}, id); !apperr.IsNotFound(err) {
		t.Fatalf("再解一次：%v", err)
	}
}
