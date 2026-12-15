package netease

import (
	"errors"
	"fmt"
	"testing"

	"arris/internal/bjtime"
)

func TestPromotionCalendarInvalid(t *testing.T) {
	n := bjtime.MustParse("2026-12-28").Start().Unix()
	for _, permit := range []string{"null", `{"bad":true}`, fmt.Sprintf(`{"%d":true}`, n+1), fmt.Sprintf(`{"%d":true}`, n+86400), fmt.Sprintf(`{"%d":null}`, n), fmt.Sprintf(`{"%d":"?"}`, n)} {
		f, c, _ := newFakeNetEase(t)
		f.on("/promotion-banner/pe/can_apply/", reply(`{"status":"ok","data":{"permit":`+permit+`}}`))
		if _, err := c.PromotionWeeks(t.Context(), loggedIn(t)); err == nil {
			t.Error(permit)
		}
	}
}

func TestPromotionResponses(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	s := loggedIn(t)
	f.on("/users/me", reply(`{"status":"ok","data":{"user_id":"1234","agreement":{"promotion_banner":true}}}`))
	if info, err := c.UserInfo(t.Context(), s); err != nil || info.PromotionAgreement == nil || !*info.PromotionAgreement {
		t.Fatal(info, err)
	}
	f.on("/promotion-banner/user-applications/", reply(`{"status":"ok","data":{"count":0,"applications":null}}`))
	if data, err := c.PromotionApplications(t.Context(), s, PlatformPC, 0); err != nil || data.Count != 0 || len(data.Rows) != 0 {
		t.Fatal(data, err)
	}
	if _, err := c.PromotionApplications(t.Context(), s, "other", 0); err == nil {
		t.Error("允许了未知平台")
	}
	f.on("/items/categories/pe/", reply(`{"status":"no_login"}`))
	if _, err := c.PromotionItems(t.Context(), s, 0); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatal(err)
	}
}

func TestPromotionBadRows(t *testing.T) {
	for _, raw := range []string{`{}`, `{"count":"bad","applications":[]}`, `{"count":1,"applications":null}`, `{"count":1,"applications":[{}]}`, `{"count":1,"applications":[{"application_id":"a","start_time":1800000000000,"apply_time":1790000000}]}`} {
		f, c, _ := newFakeNetEase(t)
		f.on("/promotion-banner/user-applications/", reply(`{"status":"ok","data":`+raw+`}`))
		if _, err := c.PromotionApplications(t.Context(), loggedIn(t), PlatformPE, 0); err == nil {
			t.Error(raw)
		}
	}
}

func TestPromotionUnknownEligibility(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":3,"item":[{"item_id":1},{"item_id":2,"reject_reason":null},{"item_id":3,"reject_reason":false}]}}`))
	got, err := c.PromotionItems(t.Context(), loggedIn(t), 0)
	if err != nil || len(got.Rows) != 3 {
		t.Fatal(got, err)
	}
	for _, item := range got.Rows {
		if item.RejectReason == "" {
			t.Fatalf("把资格未知误当作可选：%+v", item)
		}
	}
}
