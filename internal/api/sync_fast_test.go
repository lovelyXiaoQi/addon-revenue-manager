package api

import (
	"net/http"
	"testing"
	"time"
)

// 拉取计划的回答里看得出哪个账号此刻作品列表按 5 分钟刷新、因为什么；只给有 sync.manage 的人。
func TestSyncSettingsListingsFast(t *testing.T) {
	e := newAdminEnv(t)
	waiting := e.addAccount("在审", 0)
	applied := e.addAccount("刚提审", 1)
	idle := e.addAccount("自测", 2)
	e.addComponent(waiting, "4600000000000000001", "在审的", "pe")
	e.addComponent(applied, "4600000000000000002", "刚提审的", "pe")
	e.addComponent(idle, "4600000000000000003", "自测中的", "pe")
	now := e.clock.Now()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE listings SET status = 'reviewing' WHERE account_id = ?`, []any{waiting}},
		{`UPDATE listings SET status = 'reject', apply_review_time = ? WHERE account_id = ?`,
			[]any{now.Add(-10 * time.Minute).UTC().Format("2006-01-02T15:04:05.000000+00:00"), applied}},
		{`UPDATE listings SET status = 'self_test' WHERE account_id = ?`, []any{idle}},
	} {
		if _, err := e.conn.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	var got syncSettingsOut
	e.c.get("/api/sync/settings").wantStatus(http.StatusOK).decode(&got)
	if len(got.ListingsFast) != 2 {
		t.Fatalf("%+v", got.ListingsFast)
	}
	w, a := got.ListingsFast[0], got.ListingsFast[1]
	if w.AccountID != waiting || w.EveryMinutes != 5 || len(w.Reasons) != 1 || w.Reasons[0] != "awaiting_result" || w.Awaiting != 1 || w.Until != nil {
		t.Fatalf("在审：%+v", w)
	}
	if a.AccountID != applied || len(a.Reasons) != 1 || a.Reasons[0] != "recent_apply_review" || a.Awaiting != 0 || a.Until == nil ||
		*a.Until != now.Add(50*time.Minute).Unix() {
		t.Fatalf("刚提审：%+v", a)
	}
	// 没有 sync.manage：空数组。
	nobody := e.loggedIn(e.makeUser("nobody", userOpts{}))
	var plain syncSettingsOut
	nobody.get("/api/sync/settings").wantStatus(http.StatusOK).decode(&plain)
	if plain.ListingsFast == nil || len(plain.ListingsFast) != 0 || plain.ListingsRefreshMinutes != 15 {
		t.Fatalf("%+v", plain)
	}
	// 改设置的回答里同样带着。
	var saved syncSettingsOut
	e.c.do(http.MethodPut, "/api/sync/settings", map[string]any{"enabled": true, "default_interval_minutes": 30, "backfill_days": 35,
		"backfill_hour": 4, "listings_refresh_minutes": 60}).wantStatus(http.StatusOK).decode(&saved)
	if saved.ListingsRefreshMinutes != 60 || len(saved.ListingsFast) != 2 {
		t.Fatalf("%+v", saved)
	}
}
