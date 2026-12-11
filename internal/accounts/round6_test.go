package accounts

import (
	"testing"
)

// 账本与流水第六轮（顺手）：same_account 起没起作用由 SwapReport 报给调用方——凭人的确认放行、新凭据存下时才填，带存下
// 之后记下的网易身份；原来的会话核对得了、身份已经记下、账号没有作品、换凭据失败时都不填。

// 原来的会话失效、核对不了：带 same_account 导入 B 的 Cookie，接受并记下 B，报告起了作用、身份 B。
func TestSameAccountReportOnImport(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userIDs = map[string]string{"old": "A", "new": "B"} })
	id := h.withCookie("原账号", "old")
	h.withHistory(id)
	h.f.revokeAll()
	h.f.accept("new")
	var rep SwapReport
	if _, err := h.m.ImportCookieWith(WithSwapReport(h.ctx, &rep), id, "NTES_SESS=new", SwapOptions{SameAccount: true}); err != nil {
		t.Fatal(err)
	}
	if !rep.Used || rep.AccountID != id || rep.UserID != "B" || h.identity(id) != "B" {
		t.Fatalf("%+v %q", rep, h.identity(id))
	}
	// 身份已经记下：再带 same_account 也不起作用。
	h.settle()
	rep = SwapReport{}
	if _, err := h.m.ImportCookieWith(WithSwapReport(h.ctx, &rep), id, "NTES_SESS=new", SwapOptions{SameAccount: true}); err != nil || rep.Used {
		t.Fatalf("%+v %v", rep, err)
	}
	// 没有作品的账号：不起作用。
	fresh := h.create("新账号")
	if _, err := h.m.ImportCookieWith(WithSwapReport(h.ctx, &rep), fresh, "NTES_SESS=new", SwapOptions{SameAccount: true}); err != nil || rep.Used {
		t.Fatalf("%+v %v", rep, err)
	}
}

// 原来的会话核对得了（是 A）：带 same_account 导入 A 的 Cookie，以原来的会话为准，报告不填；导入 B 的被拒绝，也不填。
func TestSameAccountReportWhenOldSessionVerifies(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userIDs = map[string]string{"old": "A", "new-a": "A", "new-b": "B"} })
	id := h.withCookie("原账号", "old")
	h.withHistory(id)
	h.f.accept("new-a")
	h.f.accept("new-b")
	var rep SwapReport
	_, err := h.m.ImportCookieWith(WithSwapReport(h.ctx, &rep), id, "NTES_SESS=new-b", SwapOptions{SameAccount: true})
	if codeOf(t, err) != "netease_identity_mismatch" || rep.Used || h.identity(id) != "A" {
		t.Fatalf("%v %+v %q", err, rep, h.identity(id))
	}
	h.settle()
	if _, err := h.m.ImportCookieWith(WithSwapReport(h.ctx, &rep), id, "NTES_SESS=new-a", SwapOptions{SameAccount: true}); err != nil || rep.Used {
		t.Fatalf("%+v %v", rep, err)
	}
}

// 登录要过安全验证：发起时（还没存凭据）不填；回答安全验证、登录完成时填，身份是新登录的。
func TestSameAccountReportAfterCaptcha(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userIDs = map[string]string{"old": "A"}; f.userID = "B" })
	id := h.withCookie("原账号", "old")
	h.withHistory(id)
	h.f.revokeAll()
	h.f.script("l", ursReply{body: `{"ret":"447"}`}, ursReply{body: `{"ret":"201"}`, grant: true})
	var rep SwapReport
	c, err := h.m.LoginWith(WithSwapReport(h.ctx, &rep), id, testEmail, testPassword, true, 7, SwapOptions{SameAccount: true})
	if err != nil || c == nil || rep.Used {
		t.Fatalf("%v %+v %+v", err, c, rep)
	}
	var answered SwapReport
	if next, err := h.m.AnswerChallenge(WithSwapReport(h.ctx, &answered), c.ID, "validate-token", 7); err != nil || next != nil {
		t.Fatalf("%v %+v", err, next)
	}
	if !answered.Used || answered.AccountID != id || answered.UserID != "B" || h.identity(id) != "B" {
		t.Fatalf("%+v %q", answered, h.identity(id))
	}
}
