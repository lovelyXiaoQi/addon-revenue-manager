package accounts

import (
	"testing"
)

// 同一个本地账号只认一个网易身份（users/me 的 user_id）。

func (h *harness) identity(id int64) string {
	h.t.Helper()
	var uid string
	if err := h.conn.QueryRow(`SELECT COALESCE(netease_user_id, '') FROM netease_accounts WHERE id = ?`, id).Scan(&uid); err != nil {
		h.t.Fatal(err)
	}
	return uid
}

// 第一次导入 Cookie 记下网易身份；之后换成另一个网易身份的 Cookie、邮箱密码登录一律拒绝，新凭据不存；检查时发现
// 身份变了，账号标成出错、调度器不再用它。（修之前第二个身份照收，作品、流水混进原来的账号。）
func TestNeteaseIdentityIsPinned(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userID = "u-1" })
	id := h.withCookie("账号 1", "c1")
	if got := h.identity(id); got != "u-1" {
		t.Fatalf("第一次记下：%q", got)
	}
	before := h.stored(id).cookiesEnc.String

	h.f.set(func(f *fakeNetEase) { f.userID = "u-2" })
	h.f.accept("c2")
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=c2"); codeOf(t, err) != "netease_identity_mismatch" ||
		err.Error() != "网易身份与这个账号记录的不一致，未保存" {
		t.Fatalf("另一个身份的 Cookie：%v", err)
	}
	if s := h.stored(id); s.cookiesEnc.String != before || h.identity(id) != "u-1" {
		t.Fatal("拒绝时什么都不改")
	}
	if _, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1); codeOf(t, err) != "netease_identity_mismatch" {
		t.Fatalf("另一个身份的邮箱密码登录：%v", err)
	}
	if s := h.stored(id); s.cookiesEnc.String != before || s.passwordEnc.Valid || s.email.Valid {
		t.Fatalf("登录被拒时什么都不存：%+v", s)
	}
	a, err := h.m.Check(h.ctx, id)
	if err != nil || a.SessionState != StateError || a.LastError != "网易身份与这个账号记录的不一致，未保存" {
		t.Fatalf("检查：%+v %v", a, err)
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "" })
	h.f.accept("c3")
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=c3"); codeOf(t, err) != "netease_identity_mismatch" ||
		err.Error() != "网易未返回用户编号，无法核对网易身份，未保存" {
		t.Fatalf("网易没给身份：%v", err)
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "u-1" })
	if a, err := h.m.Check(h.ctx, id); err != nil || a.SessionState != StateOK {
		t.Fatalf("同一个身份照常：%+v %v", a, err)
	}
}

// 还没记过身份的账号（0003 之前建的）：第一次成功的检查、登录记下它，之后照样核对。
func TestNeteaseIdentityRecordedOnFirstSuccess(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "c1") // 网易这时没给 user_id：不记，也不拦
	if got := h.identity(id); got != "" {
		t.Fatalf("%q", got)
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "u-9" })
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := h.identity(id); got != "u-9" {
		t.Fatalf("检查时记下：%q", got)
	}
	login := h.withLogin("账号 2")
	if got := h.identity(login); got != "u-9" {
		t.Fatalf("登录时记下：%q", got)
	}
}
