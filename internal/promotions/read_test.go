package promotions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/netease"
)

func TestReadBothPlatforms(t *testing.T) {
	start := bjtime.MustParse("2026-12-28").Start().Unix()
	row := func(id string, n int64) string {
		return fmt.Sprintf(`{"application_id":"%s","position_name":"resourcecenter","position_id":"6","item_id":4600000000000000001,"item_name":"山海","start_time":%d,"apply_time":%d,"status":"reviewing","activity":"EXCLUDED","pe_channel":"EXCLUDED"}`, id, start, n)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("意外写请求 %v", r.Method)
		}
		q := r.URL.Query()
		var body string
		switch r.URL.Path {
		case "/promotion-banner/pe/can_apply/":
			body = fmt.Sprintf(`{"permit":{"%d":false,"%d":true},"reason":{"%d":"暂未开放"},"recent_records":{"%d":true}}`, start+604800, start, start+604800, start)
		case "/promotion-banner/positions/":
			body = `{"positions":[{"id":"6"}]}`
		case "/promotion-banner/user-applications/":
			if q.Get("type") != "apply" || q.Get("span") != "100" {
				t.Error(q)
			}
			switch q.Get("platform") + q.Get("start") {
			case "pe0":
				body = `{"count":"2","applications":[` + row("a", start-100) + `]}`
			case "pe1":
				body = `{"count":2,"applications":[` + row("b", start-50) + `]}`
			case "pc0":
				body = `{"count":2,"applications":[` + row("a", start-100) + "," + row("c", start-1) + `]}`
			default:
				t.Error(q)
			}
		case "/items/categories/pe/":
			if q.Get("scene") != "promotion_banner" || q.Get("special_promotion") != "false" || !q.Has("item_name") {
				t.Error(q)
			}
			switch q.Get("start") {
			case "0":
				body = `{"count":2,"item":[{"item_id":"4600000000000000001","item_name":"山海","status":"online","reject_reason":""}]}`
			case "1":
				body = `{"count":2,"item":[{"item_id":"4600000000000000002","item_name":"山海","reject_reason":"评分不足 user@example.com"}]}`
			default:
				t.Error(q)
			}
		default:
			t.Errorf("意外请求 %s", r.URL.Path)
		}
		fmt.Fprintf(w, `{"status":"ok","data":%s}`, body)
	}))
	defer srv.Close()
	c := netease.NewClient()
	c.APIBase = srv.URL
	s := &netease.Session{}
	calls := 0
	no := false
	out, err := Read(t.Context(), &no, func(_ context.Context, _ string, get func(*netease.Client, *netease.Session) error) error {
		calls++
		return get(c, s)
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 7 || len(out.Weeks) != 2 || len(out.Items) != 2 || len(out.Applications) != 3 || !out.ResourcePosition || out.Applications[0].ID != "c" || out.Applications[0].ItemID != "4600000000000000001" || out.Applications[0].Platform != netease.PlatformPC {
		t.Fatalf("%d 次，%+v", calls, out)
	}
	wk := out.Weeks[0]
	if wk.Used != 3 || wk.Remaining == nil || *wk.Remaining != 2 || !wk.Permit || wk.Recent == nil || !*wk.Recent || out.Weeks[1].Permit || out.Weeks[1].Reason != "暂未开放" || out.Weeks[1].Recent != nil {
		t.Fatal(out.Weeks)
	}
	if out.Items[0].RejectReason != "" || !strings.HasPrefix(out.Items[1].RejectReason, "评分不足") {
		t.Fatal(out.Items)
	}
	raw, _ := json.Marshal(out)
	for _, secret := range []string{"EXCLUDED", "user@example.com", "pe_channel"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("带出 %s", secret)
		}
	}
}

func TestPagesFailClosed(t *testing.T) {
	for name, bad := range map[string]netease.PromotionPage[string]{
		"空页": {Count: 2}, "总数变化": {Count: 3, Rows: []string{"b"}}, "重复记录": {Count: 2, Rows: []string{"a"}}, "超过总数": {Count: 2, Rows: []string{"b", "c"}},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := pages(t.Context(), func(_ context.Context, _ string, f func(*netease.Client, *netease.Session) error) error {
				return f(nil, nil)
			}, "申请记录",
				func(_ *netease.Client, _ *netease.Session, start int) (netease.PromotionPage[string], error) {
					if start == 0 {
						return netease.PromotionPage[string]{Count: 2, Rows: []string{"a"}}, nil
					}
					return bad, nil
				}, func(s string) string { return s })
			var ae *apperr.Error
			if result != nil || !errors.As(err, &ae) || ae.Code != "promotions_incomplete" {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
}

func TestWeekRemaining(t *testing.T) {
	start := bjtime.MustParse("2026-12-28").Start().Unix()
	w := netease.PromotionWeek{Start: start, Permit: true}
	for _, pos := range []string{"12", "13", "14", ""} {
		got := availability(w, []netease.PromotionApplication{{PositionID: pos, Start: start}})
		if got.Remaining != nil {
			t.Errorf("特殊位置 %q 不应报余量", pos)
		}
	}
	apps := []netease.PromotionApplication{{Start: start - 604800, PositionID: "13"}}
	if got := availability(w, apps); got.Remaining != nil {
		t.Error("跨周未识别")
	}
	apps = nil
	for i := 0; i < 6; i++ {
		apps = append(apps, netease.PromotionApplication{Start: start, PositionID: "6", Status: "reject"})
	}
	if got := availability(w, apps); got.Remaining == nil || *got.Remaining != 0 || got.Used != 6 {
		t.Fatalf("%+v", got)
	}
}
