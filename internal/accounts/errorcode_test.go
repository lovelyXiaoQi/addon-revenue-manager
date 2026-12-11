package accounts

import (
	"testing"
)

// 账号层面最近一次错误的代号（last_error_code）和 last_error 一起写、一起清：检查时网易出错是 netease_error，网易身份
// 对不上是 netease_identity_mismatch，会话失效又没能自动恢复是 netease_unavailable，自动重新登录被网易拒绝、手动重新
// 登录被拒是 netease_login_failed；检查成功、登录成功都清空。
func TestLastErrorCodeFollowsLastError(t *testing.T) {
	h := newHarness(t)
	code := func(id int64) string {
		t.Helper()
		a, err := h.m.Get(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := h.conn.QueryRow(`SELECT COALESCE(last_error_code, '<null>') FROM netease_accounts WHERE id = ?`, id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if (a.LastErrorCode == "") != (stored == "<null>") || (a.LastErrorCode != "" && a.LastErrorCode != stored) {
			t.Fatalf("视图 %q 和库里 %q 对不上", a.LastErrorCode, stored)
		}
		if (a.LastErrorCode == "") != (a.LastError == "") {
			t.Fatalf("代号和文字一起写、一起清：%+v", a)
		}
		return a.LastErrorCode
	}

	h.f.set(func(f *fakeNetEase) { f.userID = "u-1" })
	id := h.withLogin("账号 1")
	if got := code(id); got != "" {
		t.Fatalf("登录成功：%q", got)
	}

	// 检查时网易回错误。
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"error","msg":"系统繁忙"}`})
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := code(id); got != "netease_error" {
		t.Fatalf("检查时网易出错：%q", got)
	}
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := code(id); got != "" {
		t.Fatalf("检查成功清空：%q", got)
	}

	// 检查时网易身份变了。
	h.f.set(func(f *fakeNetEase) { f.userID = "u-2" })
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := code(id); got != "netease_identity_mismatch" {
		t.Fatalf("网易身份对不上：%q", got)
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "u-1" })
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}

	// 会话失效，自动重新登录被网易拒绝。
	refusal := ursReply{body: `{"ret":"413"}`}
	h.f.revokeAll()
	h.f.script("l", refusal)
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err == nil {
		t.Fatal("自动重新登录被拒应出错")
	}
	if got := code(id); got != "netease_login_failed" {
		t.Fatalf("自动重新登录被拒：%q", got)
	}

	// 手动重新登录也被拒：只记最近的错误。
	h.f.script("l", refusal)
	if _, err := h.m.Relogin(h.ctx, id, 1); err == nil {
		t.Fatal("重新登录被拒应出错")
	}
	if got := code(id); got != "netease_login_failed" {
		t.Fatalf("手动重新登录被拒：%q", got)
	}

	// 没保存密码的账号会话失效：没法自动恢复。
	other := h.withCookie("账号 2", "c-other")
	h.f.revokeAll()
	if _, err := h.m.ListItems(h.ctx, other, "pe"); err == nil {
		t.Fatal("会话失效应出错")
	}
	if got := code(other); got != "netease_unavailable" {
		t.Fatalf("会话失效：%q", got)
	}
}
