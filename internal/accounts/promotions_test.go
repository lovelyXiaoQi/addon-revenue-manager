package accounts

import "testing"

func TestPromotionAccountIsolation(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userID = "abc" })
	id := h.withCookie("例子", "session-a")
	h.f.scriptAPI("/users/me", apiReply{body: `{"status":"ok","data":{"user_id":"abc","agreement":{"promotion_banner":false}}}`})
	h.f.scriptAPI("/promotion-banner/pe/can_apply/", apiReply{body: `{"status":"ok","data":{"permit":{}}}`})
	h.f.scriptAPI("/promotion-banner/positions/", apiReply{body: `{"status":"ok","data":{"positions":[]}}`})
	empty := apiReply{body: `{"status":"ok","data":{"count":0,"applications":[]}}`}
	h.f.scriptAPI("/promotion-banner/user-applications/", empty, empty)
	h.f.scriptAPI("/items/categories/pe/", apiReply{body: `{"status":"ok","data":{"count":0,"item":[]}}`})
	view, err := h.m.ReadPromotions(h.ctx, id)
	if err != nil || view.AgreementRequired == nil || *view.AgreementRequired || len(view.Weeks) != 0 || len(view.Applications) != 0 || view.Items == nil {
		t.Fatal(view, err)
	}
	if len(h.f.allCalls()) != 6 || len(h.clock.takeSleeps()) < 5 {
		t.Errorf("应逐次排队限速：%v", h.f.names())
	}
	h.settle()
	h.f.set(func(f *fakeNetEase) { f.userID = "someone-else" })
	if view, err := h.m.ReadPromotions(h.ctx, id); err == nil || view != nil || len(h.f.allCalls()) != 1 {
		t.Fatalf("身份异常仍在取数：%v %v", h.f.names(), err)
	}
	a, err := h.m.Get(h.ctx, id)
	if err != nil || !a.IdentityBlocked {
		t.Fatal(a, err)
	}
}
