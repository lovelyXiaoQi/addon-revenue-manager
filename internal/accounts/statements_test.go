package accounts

import (
	"errors"
	"testing"

	"arris/internal/flow"
)

// 读结算单：GET incomes/?platform=pe|pc（带尾斜杠）解析成整数分；withPayType 时先读 users/me，结算类型写进库；网易出错时报
// netease_error、账号的状态不变；账号停用时不调网易；平台不对 400。登录检查（users/me）成功时也顺带更新结算类型。
func TestReadStatements(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.scriptAPI("/incomes/", apiReply{body: `{"status":"ok","data":{"count":1,"incomes":[{"_id":"s1","data_month":"2026-10","income":"12.34"}]}}`})
	got, err := h.m.ReadStatements(h.ctx, id, "pe", false)
	if err != nil || len(got.Statements) != 1 || got.Statements[0].IncomeFen != 1234 {
		t.Fatalf("%+v %v", got, err)
	}
	if calls := h.f.find("/incomes/"); len(calls) != 1 || calls[0].query != "platform=pe&start=0&span=600" {
		t.Fatalf("%+v", calls)
	}
	if len(h.f.find("/users/me")) != 0 {
		t.Fatal("不要结算类型时不该读 users/me")
	}
	payType := func() string {
		var v string
		if err := h.conn.QueryRow(`SELECT COALESCE(pay_type, '') FROM netease_accounts WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if payType() != "" {
		t.Fatal("还没读到结算类型")
	}

	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"user_id":"u1","nickname":"n","pay_type":"individual_withhold"}}`})
	h.f.scriptAPI("/incomes/", apiReply{body: `{"status":"ok","data":{"count":0,"incomes":[]}}`})
	if got, err := h.m.ReadStatements(h.ctx, id, "pc", true); err != nil || len(got.Statements) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if calls := h.f.find("/incomes/"); len(calls) != 2 || calls[1].query != "platform=pc&start=0&span=600" {
		t.Fatalf("%+v", calls)
	}
	if payType() != "individual_withhold" {
		t.Fatalf("结算类型：%q", payType())
	}
	if a, err := h.m.Get(h.ctx, id); err != nil || a.PayType != "individual_withhold" {
		t.Fatalf("%+v %v", a, err)
	}

	// users/me 出错（不是未登录）：照样读结算单，只是这次没有结算类型。
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET pay_type = NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"server_error","msg":"出错了"}`})
	h.f.scriptAPI("/incomes/", apiReply{body: `{"status":"ok","data":{"count":0,"incomes":[]}}`})
	if got, err := h.m.ReadStatements(h.ctx, id, "pe", true); err != nil || len(got.Statements) != 0 || payType() != "" {
		t.Fatalf("%+v %v %q", got, err, payType())
	}
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"user_id":"u1","nickname":"n","pay_type":"individual_withhold"}}`})
	h.f.scriptAPI("/incomes/", apiReply{body: `{"status":"ok","data":{"count":0,"incomes":[]}}`})
	if _, err := h.m.ReadStatements(h.ctx, id, "pe", true); err != nil || payType() != "individual_withhold" {
		t.Fatalf("%v %q", err, payType())
	}

	// 网易给的格式不对：报错，账号的状态不变。
	h.f.scriptAPI("/incomes/", apiReply{body: `{"status":"ok","data":{"incomes":{}}}`})
	if _, err := h.m.ReadStatements(h.ctx, id, "pe", false); err == nil || codeOf(t, err) != "netease_error" {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("状态：%+v", s)
	}
	if _, err := h.m.ReadStatements(h.ctx, id, "comp", false); err == nil || codeOf(t, err) != "bad_platform" {
		t.Fatalf("%v", err)
	}

	// 检查登录状态（users/me）时结算类型跟着更新；没给时不清掉。
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"user_id":"u1","nickname":"n","pay_type":"company_owned"}}`})
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if payType() != "company_owned" {
		t.Fatalf("结算类型：%q", payType())
	}
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"user_id":"u1","nickname":"n"}}`})
	if _, err := h.m.Check(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if payType() != "company_owned" {
		t.Fatalf("没给时不该清掉：%q", payType())
	}

	// 账号停用：不调网易。
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	before := len(h.f.allCalls())
	if _, err := h.m.ReadStatements(h.ctx, id, "pe", true); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != before {
		t.Fatal("停用的账号不该调网易")
	}
}
