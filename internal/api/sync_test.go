package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"arris/internal/catalog"
)

func TestSyncSettings(t *testing.T) {
	e := newAdminEnv(t)
	// 任何完整会话都能读（总览要显示"每多少分钟拉取一次"），没有权限节点也行。
	nobody := e.loggedIn(e.makeUser("nobody", userOpts{}))
	r := nobody.get("/api/sync/settings").wantStatus(http.StatusOK)
	if string(r.body) != `{"enabled":true,"default_interval_minutes":30,"backfill_days":35,"backfill_hour":4,"listings_refresh_minutes":15,"listings_fast":[]}`+"\n" {
		t.Fatalf("默认设置：%s", r.body)
	}
	// 还没改初始密码的受限会话不行。
	fresh := e.loggedIn(e.makeUser("fresh", userOpts{mustChange: true}))
	fresh.get("/api/sync/settings").wantError(http.StatusForbidden, "password_change_required")

	// 只改前两项，后三项照默认值提交（审计详情里只有改了的两项）。
	settings := map[string]any{"enabled": false, "default_interval_minutes": 10, "backfill_days": 35, "backfill_hour": 4,
		"listings_refresh_minutes": 15}
	var saved syncSettingsView
	e.c.do(http.MethodPut, "/api/sync/settings", settings).wantStatus(http.StatusOK).decode(&saved)
	want := syncSettingsView{Enabled: false, DefaultIntervalMinutes: 10, BackfillDays: 35, BackfillHour: 4, ListingsRefreshMinutes: 15}
	if saved != want {
		t.Fatalf("保存后：%+v", saved)
	}
	var got syncSettingsView
	nobody.get("/api/sync/settings").decode(&got)
	if got != want {
		t.Fatalf("读回：%+v", got)
	}
	// 审计详情是改了的字段。
	e.wantAudit(e.admin, "sync.settings_updated", "", `{"default_interval_minutes":10,"enabled":false}`)
	if stored := e.count(`SELECT COUNT(*) FROM settings WHERE key = 'sync' AND updated_by = ?`, e.admin.ID); stored != 1 {
		t.Fatal("应记下是谁改的")
	}

	// flow 的范围检查原样返回，错误代号是 "bad_" 加上出错的字段名（界面据此把错误落到对应的框上）；
	// HTTP 层要求五项都给。
	for _, tc := range []struct {
		change map[string]any
		code   string
		detail string
	}{
		{map[string]any{"default_interval_minutes": 4}, "bad_default_interval_minutes", "默认拉取间隔应在 5 分钟到 24 小时之间"},
		{map[string]any{"default_interval_minutes": 24*60 + 1}, "bad_default_interval_minutes", ""},
		{map[string]any{"backfill_days": 0}, "bad_backfill_days", "回补天数应在 1 到 120 天之间"},
		{map[string]any{"backfill_days": 121}, "bad_backfill_days", ""},
		{map[string]any{"backfill_hour": 24}, "bad_backfill_hour", "回补时间应为 0 到 23 点"},
		{map[string]any{"backfill_hour": -1}, "bad_backfill_hour", ""},
		{map[string]any{"listings_refresh_minutes": 9}, "bad_listings_refresh_minutes", "作品列表刷新间隔应在 10 分钟到 24 小时之间"},
		{map[string]any{"listings_refresh_minutes": 24*60 + 1}, "bad_listings_refresh_minutes", ""},
		{map[string]any{"enabled": "yes"}, "invalid_input", ""},
		{map[string]any{"extra": 1}, "invalid_input", ""},
	} {
		for field := range tc.change {
			if tc.code != "invalid_input" && tc.code != "bad_"+field {
				t.Fatalf("错误代号应说出字段：%s / %s", tc.code, field)
			}
		}
		body := map[string]any{}
		for k, v := range settings {
			body[k] = v
		}
		for k, v := range tc.change {
			body[k] = v
		}
		got := e.c.do(http.MethodPut, "/api/sync/settings", body).wantError(http.StatusBadRequest, tc.code)
		if tc.detail != "" && got.Detail != tc.detail {
			t.Fatalf("%v：%s", tc.change, got.Detail)
		}
	}
	partial := map[string]any{"enabled": true}
	e.c.do(http.MethodPut, "/api/sync/settings", partial).wantError(http.StatusBadRequest, "invalid_input")
	if n := e.auditCount("sync.settings_updated"); n != 1 {
		t.Fatalf("失败的保存不该留下审计：%d", n)
	}
	nobody.get("/api/sync/settings").decode(&got)
	if got != want {
		t.Fatalf("失败的保存不该改设置：%+v", got)
	}

	// 改设置要 sync.manage。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.do(http.MethodPut, "/api/sync/settings", settings).wantError(http.StatusForbidden, "forbidden")
	cashier := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	fc := e.loggedIn(cashier)
	// 和现在的一样：照常回答，不记审计。
	fc.do(http.MethodPut, "/api/sync/settings", settings).wantStatus(http.StatusOK).decode(&saved)
	if saved != want || e.auditCount("sync.settings_updated") != 1 {
		t.Fatalf("没变的保存：%+v，审计 %d 行", saved, e.auditCount("sync.settings_updated"))
	}
	settings["backfill_hour"] = 5
	fc.do(http.MethodPut, "/api/sync/settings", settings).wantStatus(http.StatusOK)
	e.wantAudit(cashier, "sync.settings_updated", "", `{"backfill_hour":5}`)
}

func TestSyncStatesAndRuns(t *testing.T) {
	e := newComponentEnv(t)
	// 齿轮工坊手机版最近 62 天（2026-11-15 ~ 今天 2027-01-15）的流水都在今天 16 点拉过，只缺 2027-01-03。
	if _, err := e.conn.Exec(`WITH RECURSIVE d(day) AS (SELECT '2026-11-15' UNION ALL SELECT date(day, '+1 day') FROM d WHERE day < '2027-01-15')
		INSERT INTO flow_daily (listing_id, day, fetched_at) SELECT ?, day, 1800000000 FROM d WHERE day <> '2027-01-03'`,
		e.listingID(e.gear, catalog.PlatformPE)); err != nil {
		t.Fatal(err)
	}

	// 每个"组件 × 平台"一行（含跳过拉取的），按组件、手机版在前；从没拉过的全 0。synced_from、synced_to 只是拉过的
	// 范围；covered_through、recent_missing_days 按流水实际拉全了的日子算，从没拉过的最近 61 天（不含今天）全缺。
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	if len(states) != 4 {
		t.Fatalf("拉取状态：%+v", states)
	}
	if states[0] != (syncStateRow{ComponentID: e.gear, ComponentName: "齿轮工坊", ItemID: itemGear, AccountID: e.acct1, Platform: "pe",
		LastAttemptAt: 1799999000, LastSuccessAt: 1799998000, LastError: "网易接口超时", Failures: 2, NextDueAt: 1800003600,
		SyncedFrom: "2026-12-11", SyncedTo: "2027-01-15", CoveredThrough: "2027-01-02", RecentMissingDays: 1}) {
		t.Fatalf("齿轮工坊手机版：%+v", states[0])
	}
	if states[1] != (syncStateRow{ComponentID: e.gear, ComponentName: "齿轮工坊", ItemID: itemGear, AccountID: e.acct1, Platform: "pc",
		RecentMissingDays: 61}) {
		t.Fatalf("齿轮工坊电脑版：%+v", states[1])
	}
	if states[2].ComponentID != e.lib || !states[2].SkipSync || states[3].ComponentID != e.kitchen || states[3].AccountID != e.acct2 {
		t.Fatalf("其余：%+v", states[2:])
	}

	// 运行记录：新的在前；0 表示"没有"的字段给 null。
	if _, err := e.conn.Exec(`INSERT INTO sync_runs (kind, account_id, requested_by, started_at, finished_at, total, succeeded, failed, error, job_id)
		VALUES ('manual', ?, ?, 1799990000, 1799990060, 3, 2, 1, 'users/me: 网易账号未登录或登录已失效', '0123456789abcdef'),
		       ('listings', NULL, NULL, 1799999000, NULL, 0, 0, 0, NULL, NULL)`, e.acct1, e.admin.ID); err != nil {
		t.Fatal(err)
	}
	r := e.c.get("/api/sync/runs").wantStatus(http.StatusOK)
	var rawRuns []json.RawMessage
	r.decode(&rawRuns)
	wantKeys(t, "拉取记录", rawRuns[0], "id", "kind", "account_id", "requested_by", "requested_by_name", "requested_by_deleted", "job_id", "started_at",
		"finished_at", "total", "succeeded", "failed", "error")
	var runs []syncRunView
	r.decode(&runs)
	if len(runs) != 2 {
		t.Fatalf("运行记录：%+v", runs)
	}
	running, manual := runs[0], runs[1]
	if running.Kind != "listings" || running.AccountID != nil || running.RequestedBy != nil || running.FinishedAt != nil || running.Error != "" ||
		running.RequestedByName != nil || running.JobID != nil {
		t.Fatalf("还在跑的：%+v", running)
	}
	if manual.Kind != "manual" || *manual.AccountID != e.acct1 || *manual.RequestedBy != e.admin.ID || *manual.FinishedAt != 1799990060 ||
		manual.Total != 3 || manual.Succeeded != 2 || manual.Failed != 1 || manual.Error == "" ||
		manual.RequestedByName == nil || *manual.RequestedByName != "frank" || manual.JobID == nil || *manual.JobID != "0123456789abcdef" {
		t.Fatalf("手动的：%+v", manual)
	}
	e.c.get("/api/sync/runs?limit=1").decode(&runs)
	if len(runs) != 1 || runs[0].Kind != "listings" {
		t.Fatalf("limit=1：%+v", runs)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=abc"} {
		e.c.get("/api/sync/runs?"+q).wantError(http.StatusBadRequest, "invalid_input")
	}

	// 看状态和记录要 sync.manage。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get("/api/sync/states").wantError(http.StatusForbidden, "forbidden")
	viewer.get("/api/sync/runs").wantError(http.StatusForbidden, "forbidden")
	viewer.get("/api/sync/settings").wantStatus(http.StatusOK)
}
