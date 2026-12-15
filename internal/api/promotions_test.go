package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/promotions"
)

type promotionSource struct {
	AccountService
	reads []int64
}

func (s *promotionSource) ReadPromotions(_ context.Context, id int64) (*promotions.Snapshot, error) {
	s.reads = append(s.reads, id)
	return &promotions.Snapshot{
		ResourcePosition: true,
		WeeklyLimit:      promotions.WeeklyLimit,
		Weeks:            []promotions.Week{{PromotionWeek: netease.PromotionWeek{Permit: true, Start: 1797782400}}},
		Applications:     []netease.PromotionApplication{{ID: "abc", Platform: netease.PlatformPC, ItemID: "4600000000000000001", Status: "accept"}},
		Items:            []netease.PromotionItem{},
	}, nil
}

func TestPromotionRoutes(t *testing.T) {
	h := newHarness(t)
	if _, err := h.conn.Exec(`INSERT INTO netease_accounts (id,label,is_active,created_at,updated_at)
		VALUES(91,'账号甲',1,0,0),(92,'账号乙',1,0,0),(93,'停用',0,0,0)`); err != nil {
		t.Fatal(err)
	}
	src := &promotionSource{AccountService: h.srv.deps.Accounts}
	h.srv.deps.Accounts = src
	h.makeRole("promo", "promotions.view")
	viewer := h.makeUser("viewer", userOpts{roles: []string{"promo"}, totp: true})
	cl := h.loggedIn(viewer)
	h.makeRole("items", "items.view")
	other := h.loggedIn(h.makeUser("other", userOpts{roles: []string{"items"}, totp: true}))
	secret, _ := h.issueToken(viewer, "命令行", iam.ScopeUploadsWrite)
	const path = "/api/promotions/"
	for _, suffix := range []string{"accounts", "91"} {
		other.get(path+suffix).wantError(http.StatusForbidden, "forbidden")
		h.bearer(secret).get(path+suffix).wantError(http.StatusForbidden, "token_not_allowed")
	}
	var accounts []map[string]json.RawMessage
	cl.get(path + "accounts").wantStatus(http.StatusOK).decode(&accounts)
	if len(accounts) != 2 {
		t.Fatal(accounts)
	}
	labels := map[string]string{"91": `"账号甲"`, "92": `"账号乙"`}
	for _, a := range accounts {
		id := string(a["id"])
		if len(a) != 2 || string(a["label"]) != labels[id] || labels[id] == "" {
			t.Fatalf("账号信息越界：%v", a)
		}
		delete(labels, id)
	}
	cl.get(path+"93").wantError(http.StatusConflict, "netease_unavailable")
	cl.get(path+"999").wantError(http.StatusNotFound, "not_found")
	var got promotionView
	cl.get(path + "91").wantStatus(http.StatusOK).decode(&got)
	if got.AccountID != 91 || got.FetchedAt == 0 || got.WeeklyLimit != 5 || len(got.Weeks) != 1 || !got.Weeks[0].Permit ||
		got.Weeks[0].Remaining != nil || got.Items == nil || len(got.Applications) != 1 || got.Applications[0].ItemID != "4600000000000000001" || got.Applications[0].Platform != netease.PlatformPC {
		t.Fatalf("响应错：%+v", got)
	}
	cl.get(path + "91").wantStatus(http.StatusOK)
	cl.get(path + "91").wantStatus(http.StatusTooManyRequests)
	cl.get(path + "92").wantStatus(http.StatusOK).decode(&got)
	if got.AccountID != 92 || !slices.Equal(src.reads, []int64{91, 91, 92}) {
		t.Fatal(got.AccountID, src.reads)
	}
}
