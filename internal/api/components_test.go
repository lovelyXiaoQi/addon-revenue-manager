package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"arris/internal/catalog"
)

// 测试用的网易作品 ID（19 位数字）。
const (
	itemGear    = "4620000000000001375"
	itemLib     = "4620000000000002222"
	itemKitchen = "4620000000000003333"
	itemHidden  = "4620000000000004444"
)

// componentEnv 在管理员环境上加两个网易账号和三个组件：
//
//   - 齿轮工坊：账号 1，手机版 + 电脑版，负责人 Frank；比例 2026-01-01 起 Frank 60% / 小明 40%，
//     2027-02-01 起（还没到）Frank 100%；手机版拉取过一次；
//   - 核心前置库：账号 1，只有手机版，跳过拉取；
//   - 田园厨房：账号 2，只有手机版，没设比例。
type componentEnv struct {
	*adminEnv
	acct1, acct2       int64
	gear, lib, kitchen int64
}

func newComponentEnv(t *testing.T) *componentEnv {
	e := &componentEnv{adminEnv: newAdminEnv(t)}
	e.acct1 = e.addAccount("账号 1", 0)
	e.acct2 = e.addAccount("账号 2", 1)
	e.gear = e.addComponent(e.acct1, itemGear, "齿轮工坊", catalog.PlatformPE, catalog.PlatformPC)
	e.lib = e.addComponent(e.acct1, itemLib, "核心前置库", catalog.PlatformPE)
	e.kitchen = e.addComponent(e.acct2, itemKitchen, "田园厨房", catalog.PlatformPE)
	e.setOwner(e.gear, memberFrank)
	e.setShares(e.gear, "2026-01-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 6000}, catalog.ShareInput{MemberID: memberWalter, RatioBps: 4000})
	e.setShares(e.gear, "2027-02-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 10000})
	if err := e.cat.SetSkipSync(e.ctx, e.lib, catalog.PlatformPE, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, last_error, failures, next_due_at,
		synced_from_day, synced_to_day) VALUES (?, 1799999000, 1799998000, '网易接口超时', 2, 1800003600, '2026-12-11', '2027-01-15')`,
		e.listingID(e.gear, catalog.PlatformPE)); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *componentEnv) path(id int64, rest ...string) string {
	return "/api/components/" + itoa(id) + strings.Join(rest, "")
}

func (e *componentEnv) component(id int64) componentView {
	e.t.Helper()
	var v componentView
	e.c.get(e.path(id)).wantStatus(http.StatusOK).decode(&v)
	return v
}

// 组件的 JSON：与 web/src/types/components.ts 的 Component 一致，多出 account_label、owner_member_name、
// current_shares；平台里多出 sync。上架项的字段只有 platforms[].listing_id 一个（作品操作 /api/works/{listing_id}/… 按它寻址，
// b89 起有意露出）；别的含 listing 的键都不该出现。
func TestComponentListAndDetail(t *testing.T) {
	e := newComponentEnv(t)
	r := e.c.get("/api/components").wantStatus(http.StatusOK)
	if body := strings.ReplaceAll(string(r.body), `"listing_id":`, ""); strings.Contains(body, "listing") {
		t.Fatalf("对外只该有 platforms[].listing_id：%s", r.body)
	}
	var withListing []struct {
		Platforms []map[string]json.RawMessage `json:"platforms"`
	}
	_ = json.Unmarshal(r.body, &withListing)
	for _, c := range withListing {
		for _, p := range c.Platforms {
			if id, ok := p["listing_id"]; !ok || string(id) == "0" {
				t.Fatalf("platforms[] 要有 listing_id：%v", p)
			}
		}
	}
	var raw []map[string]json.RawMessage
	r.decode(&raw)
	if len(raw) != 3 {
		t.Fatalf("组件数：%s", r.body)
	}
	keys := func(m map[string]json.RawMessage) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	wantKeys := []string{"account_id", "account_label", "current_shares", "free", "id", "item_id", "name", "needs_shares", "never_listed",
		"notes", "owner_member_id", "owner_member_name", "platforms", "sync_interval_minutes"}
	if got := keys(raw[0]); !slices.Equal(got, wantKeys) {
		t.Fatalf("组件的字段：%v", got)
	}
	if string(raw[0]["item_id"]) != `"`+itemGear+`"` {
		t.Fatalf("作品 ID 应是字符串：%s", raw[0]["item_id"])
	}
	var platforms []map[string]json.RawMessage
	if err := json.Unmarshal(raw[0]["platforms"], &platforms); err != nil {
		t.Fatal(err)
	}
	if got := keys(platforms[0]); !slices.Equal(got, []string{"deleted_on_netease", "free", "item_id", "listed_from", "listing_id", "missing_since",
		"never_listed", "online_time", "platform", "price", "price_type", "skip_sync", "status", "sync"}) {
		t.Fatalf("平台的字段：%v", got)
	}

	var list []componentView
	r.decode(&list)
	gear, lib, kitchen := list[0], list[1], list[2]
	if gear.ID != e.gear || gear.AccountID != e.acct1 || gear.AccountLabel != "账号 1" || gear.Name != "齿轮工坊" ||
		gear.OwnerMemberID == nil || *gear.OwnerMemberID != memberFrank || gear.OwnerMemberName == nil || *gear.OwnerMemberName != "Frank" ||
		gear.SyncIntervalMinutes != nil || gear.Notes != "" {
		t.Fatalf("齿轮工坊：%+v", gear)
	}
	// 两个平台，手机版在前；手机版拉取过，电脑版从没拉过（全 0）。
	if len(gear.Platforms) != 2 || gear.Platforms[0].Platform != "pe" || gear.Platforms[1].Platform != "pc" {
		t.Fatalf("平台：%+v", gear.Platforms)
	}
	pe, pc := gear.Platforms[0], gear.Platforms[1]
	if pe.Status != "online" || pe.PriceType != "diamond" || pe.Price != 300 || pe.OnlineTime != "2026-08-30 10:00:00" ||
		pe.SkipSync || pe.MissingSince != nil {
		t.Fatalf("手机版：%+v", pe)
	}
	// 拉取状态里"拉过"的范围只是 sync_state 的记录；一行流水都没有，最近 62 天（不含今天的 61 天）全缺。
	if pe.Sync == nil || *pe.Sync != (syncStateView{ComponentID: e.gear, Platform: "pe", LastAttemptAt: 1799999000,
		LastSuccessAt: 1799998000, LastError: "网易接口超时", Failures: 2, NextDueAt: 1800003600, SyncedFrom: "2026-12-11", SyncedTo: "2027-01-15",
		RecentMissingDays: 61}) {
		t.Fatalf("手机版的拉取状态：%+v", pe.Sync)
	}
	if pc.Sync == nil || *pc.Sync != (syncStateView{ComponentID: e.gear, Platform: "pc", RecentMissingDays: 61}) {
		t.Fatalf("从没拉过的是全 0、最近 61 天全缺：%+v", pc.Sync)
	}
	// 今天（2027-01-15）生效的是 2026-01-01 那一套，2027-02-01 的还没到。
	cs := gear.CurrentShares
	if cs == nil || cs.EffectiveFrom != "2026-01-01" || cs.ComponentID != e.gear || len(cs.Entries) != 2 ||
		cs.Entries[0] != (shareEntryView{MemberID: memberFrank, MemberName: "Frank", RatioBps: 6000}) ||
		cs.Entries[1] != (shareEntryView{MemberID: memberWalter, MemberName: "小明", RatioBps: 4000}) {
		t.Fatalf("当前生效的比例：%+v", cs)
	}
	// 跳过拉取的平台没有拉取状态；没设负责人和比例的是 null。
	if len(lib.Platforms) != 1 || !lib.Platforms[0].SkipSync || lib.Platforms[0].Sync != nil {
		t.Fatalf("核心前置库：%+v", lib)
	}
	if kitchen.AccountLabel != "账号 2" || kitchen.OwnerMemberID != nil || kitchen.OwnerMemberName != nil || kitchen.CurrentShares != nil {
		t.Fatalf("田园厨房：%+v", kitchen)
	}

	// 详情与列表里的那一项相同。
	detail := e.c.get(e.path(e.gear)).wantStatus(http.StatusOK)
	var one map[string]json.RawMessage
	detail.decode(&one)
	if mustJSON(one) != mustJSON(raw[0]) {
		t.Fatalf("详情 %s\n列表 %s", detail.body, mustJSON(raw[0]))
	}
	if e.c.get(e.path(999)).wantError(http.StatusNotFound, "not_found").Detail != "组件不存在" {
		t.Fatal("文案")
	}
	e.c.get("/api/components/abc").wantError(http.StatusBadRequest, "invalid_input")
}

func TestComponentUpdate(t *testing.T) {
	e := newComponentEnv(t)
	target := itoa(e.gear)

	var v componentView
	e.c.patch(e.path(e.gear), map[string]any{"owner_member_id": memberWalter, "sync_interval_minutes": 10, "notes": " 主力 "}).
		wantStatus(http.StatusOK).decode(&v)
	if *v.OwnerMemberID != memberWalter || *v.OwnerMemberName != "小明" || *v.SyncIntervalMinutes != 10 || v.Notes != "主力" ||
		len(v.Platforms) != 2 || v.CurrentShares == nil {
		t.Fatalf("修改后：%+v", v)
	}
	e.wantAudit(e.admin, "items.updated", target, `{"notes":"主力","owner_member_id":2,"sync_interval_minutes":10}`)

	// 没传的不改；null 是清除（间隔清除后跟随全局默认）。
	e.c.patch(e.path(e.gear), map[string]any{"sync_interval_minutes": nil}).wantStatus(http.StatusOK).decode(&v)
	if v.SyncIntervalMinutes != nil || *v.OwnerMemberID != memberWalter || v.Notes != "主力" {
		t.Fatalf("清除间隔：%+v", v)
	}
	e.wantAudit(e.admin, "items.updated", target, `{"sync_interval_minutes":null}`)
	e.c.patch(e.path(e.gear), map[string]any{"owner_member_id": nil, "notes": ""}).wantStatus(http.StatusOK).decode(&v)
	if v.OwnerMemberID != nil || v.OwnerMemberName != nil || v.Notes != "" {
		t.Fatalf("清除负责人和备注：%+v", v)
	}
	rows := len(e.auditOf("frank", "items.updated"))

	for _, tc := range []struct {
		path   string
		body   any
		status int
		code   string
	}{
		{e.path(e.gear), map[string]any{"owner_member_id": 999}, 400, "bad_member"},
		{e.path(e.gear), map[string]any{"sync_interval_minutes": 4}, 400, "bad_interval"},
		{e.path(e.gear), map[string]any{"sync_interval_minutes": 24*60 + 1}, 400, "bad_interval"},
		{e.path(e.gear), map[string]any{"notes": strings.Repeat("长", 501)}, 400, "bad_notes"},
		{e.path(999), map[string]any{"notes": "x"}, 404, "not_found"},
		// HTTP 层：类型不对、改名（名字跟随网易）。
		{e.path(e.gear), map[string]any{"owner_member_id": "2"}, 400, "invalid_input"},
		{e.path(e.gear), map[string]any{"name": "改个名"}, 400, "invalid_input"},
	} {
		r := e.c.patch(tc.path, tc.body)
		if r.status != tc.status {
			t.Fatalf("%v：%d %s", tc.body, r.status, r.body)
		}
		r.wantError(tc.status, tc.code)
	}
	if n := len(e.auditOf("frank", "items.updated")); n != rows {
		t.Fatalf("失败的修改不该留下审计：%d → %d", rows, n)
	}
	if c, _ := e.cat.GetComponent(e.ctx, e.gear); c.Name != "齿轮工坊" || c.OwnerMemberID != nil || c.SyncIntervalMinutes != nil {
		t.Fatalf("失败的修改不该改数据：%+v", c)
	}
}

func TestComponentPlatformSkipSync(t *testing.T) {
	e := newComponentEnv(t)
	var v componentView
	e.c.patch(e.path(e.gear, "/platforms/pc"), map[string]any{"skip_sync": true}).wantStatus(http.StatusOK).decode(&v)
	if !v.Platforms[1].SkipSync || v.Platforms[1].Sync != nil || v.Platforms[0].SkipSync || v.Platforms[0].Sync == nil {
		t.Fatalf("只有电脑版跳过：%+v", v.Platforms)
	}
	e.wantAudit(e.admin, "items.skip_sync_set", itoa(e.gear), `{"platform":"pc","skip_sync":true}`)
	e.c.patch(e.path(e.lib, "/platforms/pe"), map[string]any{"skip_sync": false}).wantStatus(http.StatusOK).decode(&v)
	if v.Platforms[0].SkipSync || v.Platforms[0].Sync == nil {
		t.Fatalf("改回来：%+v", v.Platforms)
	}
	e.wantAudit(e.admin, "items.skip_sync_set", itoa(e.lib), `{"platform":"pe","skip_sync":false}`)

	before := e.auditCount("items.skip_sync_set")
	if e.c.patch(e.path(e.lib, "/platforms/pc"), map[string]any{"skip_sync": true}).wantError(http.StatusNotFound, "not_found").Detail != "组件没有在这个平台上架" {
		t.Fatal("文案")
	}
	if e.c.patch(e.path(999, "/platforms/pe"), map[string]any{"skip_sync": true}).wantError(http.StatusNotFound, "not_found").Detail != "组件不存在" {
		t.Fatal("文案")
	}
	e.c.patch(e.path(e.gear, "/platforms/ios"), map[string]any{"skip_sync": true}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.patch(e.path(e.gear, "/platforms/pe"), map[string]any{}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.patch(e.path(e.gear, "/platforms/pe"), map[string]any{"skip_sync": "yes"}).wantError(http.StatusBadRequest, "invalid_input")
	if n := e.auditCount("items.skip_sync_set"); n != before {
		t.Fatalf("失败的修改不该留下审计：%d → %d", before, n)
	}
}

func TestComponentShares(t *testing.T) {
	e := newComponentEnv(t)
	target := itoa(e.gear)

	var history []shareSetView
	e.c.get(e.path(e.gear, "/shares")).wantStatus(http.StatusOK).decode(&history)
	if len(history) != 2 || history[0].EffectiveFrom != "2027-02-01" || history[1].EffectiveFrom != "2026-01-01" ||
		len(history[1].Entries) != 2 || history[1].Entries[1].MemberName != "小明" {
		t.Fatalf("历史（新的在前）：%+v", history)
	}
	var empty []shareSetView
	e.c.get(e.path(e.kitchen, "/shares")).wantStatus(http.StatusOK).decode(&empty)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("没设过比例是空数组：%v", empty)
	}
	e.c.get(e.path(999, "/shares")).wantError(http.StatusNotFound, "not_found")

	// 设置一套：返回新的一套，created_by 是操作人。
	var set shareSetView
	e.c.post(e.path(e.kitchen, "/shares"), map[string]any{
		"effective_from": "2027-03-01", "note": "三月起",
		"entries": []map[string]any{{"member_id": memberSM, "ratio_bps": 7000}, {"member_id": memberWalter, "ratio_bps": 3000}},
	}).wantStatus(http.StatusOK).decode(&set)
	if set.ComponentID != e.kitchen || set.EffectiveFrom != "2027-03-01" || set.Note != "三月起" || set.CreatedBy == nil ||
		*set.CreatedBy != e.admin.ID || set.CreatedAt != e.clock.Now().Unix() || len(set.Entries) != 2 ||
		set.Entries[0] != (shareEntryView{MemberID: memberWalter, MemberName: "小明", RatioBps: 3000}) {
		t.Fatalf("新的一套：%+v", set)
	}
	e.wantAudit(e.admin, "items.ratios_set", itoa(e.kitchen),
		`{"effective_from":"2027-03-01","note":"三月起","ratios":[{"member_id":3,"ratio_bps":7000},{"member_id":2,"ratio_bps":3000}]}`)
	// 同一天重设是覆盖。
	e.c.post(e.path(e.kitchen, "/shares"), map[string]any{
		"effective_from": "2027-03-01", "entries": []map[string]any{{"member_id": memberSM, "ratio_bps": 10000}},
	}).wantStatus(http.StatusOK)
	e.c.get(e.path(e.kitchen, "/shares")).decode(&history)
	if len(history) != 1 || len(history[0].Entries) != 1 {
		t.Fatalf("同一天重设应覆盖：%+v", history)
	}
	e.wantAudit(e.admin, "items.ratios_set", itoa(e.kitchen),
		`{"effective_from":"2027-03-01","ratios":[{"member_id":3,"ratio_bps":10000}],"replaced":true}`)

	// catalog 的规则原样返回。
	rows := e.auditCount("items.ratios_set")
	for _, tc := range []struct {
		path   string
		body   any
		status int
		code   string
		detail string
	}{
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": 6000}, {"member_id": 2, "ratio_bps": 3000}}}, 400, "bad_ratios", "分成比例合计必须是 100%"},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": 5000}, {"member_id": 1, "ratio_bps": 5000}}}, 400, "bad_ratios", "同一个成员只能出现一次"},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 999, "ratio_bps": 10000}}}, 400, "bad_ratios", "成员不存在"},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01", "entries": []map[string]any{}}, 400, "bad_ratios", ""},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-3-1",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": 10000}}}, 400, "bad_date", "生效日期格式应为 YYYY-MM-DD"},
		{e.path(999, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": 10000}}}, 404, "not_found", "组件不存在"},
		// HTTP 层：缺字段、类型不对。
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01"}, 400, "invalid_input", ""},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": "10000"}}}, 400, "invalid_input", ""},
		{e.path(e.gear, "/shares"), map[string]any{"effective_from": "2027-03-01",
			"entries": []map[string]any{{"member_id": 1, "ratio_bps": 4999.5}}}, 400, "invalid_input", ""},
	} {
		r := e.c.post(tc.path, tc.body)
		if r.status != tc.status {
			t.Fatalf("%v：%d %s", tc.body, r.status, r.body)
		}
		if got := r.wantError(tc.status, tc.code); tc.detail != "" && got.Detail != tc.detail {
			t.Fatalf("%v：%s", tc.body, got.Detail)
		}
	}
	if n := e.auditCount("items.ratios_set"); n != rows {
		t.Fatalf("失败的设置不该留下审计：%d → %d", rows, n)
	}

	// 删除：详情留下被删的内容；组件对不上、已经删掉的都是 404。
	e.c.get(e.path(e.gear, "/shares")).decode(&history)
	future := history[0]
	e.c.delete(e.path(e.kitchen, "/shares/"+itoa(future.ID))).wantError(http.StatusNotFound, "not_found")
	var ok okBody
	e.c.delete(e.path(e.gear, "/shares/"+itoa(future.ID))).wantStatus(http.StatusOK).decode(&ok)
	if !ok.OK {
		t.Fatal("应返回 {ok: true}")
	}
	e.wantAudit(e.admin, "items.ratios_deleted", target,
		`{"effective_from":"2027-02-01","ratios":[{"member_id":1,"ratio_bps":10000}],"set_id":`+itoa(future.ID)+`}`)
	if e.c.delete(e.path(e.gear, "/shares/"+itoa(future.ID))).wantError(http.StatusNotFound, "not_found").Detail != "分成比例不存在" {
		t.Fatal("文案")
	}
	if n := e.auditCount("items.ratios_deleted"); n != 1 {
		t.Fatalf("只有成功的删除留下审计：%d", n)
	}
}

// 同一件作品的电脑版是另一个作品 ID：组件的 item_id 是主 ID（手机版的），每个平台带这个平台上的作品自己的 ID。
func TestComponentPlatformsCarryTheirOwnItemID(t *testing.T) {
	e := newComponentEnv(t)
	const pe, pc, pcOnly = "4620000000000005001", "4620000000000005002", "4620000000000005003"
	merged := e.addMergedComponent(e.acct1, pe, pc, "双平台作品")
	only := e.addComponent(e.acct1, pcOnly, "只有电脑版", catalog.PlatformPC)
	v := e.component(merged)
	if v.ItemID != pe || len(v.Platforms) != 2 || v.Platforms[0].ItemID != pe || v.Platforms[1].ItemID != pc {
		t.Fatalf("两个平台：%+v", v)
	}
	if v = e.component(only); v.ItemID != pcOnly || len(v.Platforms) != 1 || v.Platforms[0].ItemID != pcOnly {
		t.Fatalf("只有电脑版：%+v", v)
	}
	// 两个平台用同一个 ID 的老组件：两边一样。
	if v = e.component(e.gear); v.Platforms[0].ItemID != itemGear || v.Platforms[1].ItemID != itemGear {
		t.Fatalf("同一个 ID：%+v", v.Platforms)
	}
	var list []componentView
	e.c.get("/api/components").wantStatus(http.StatusOK).decode(&list)
	for _, c := range list {
		if c.ID == merged && c.Platforms[1].ItemID != pc {
			t.Fatalf("列表里也一样：%+v", c)
		}
	}
}

// 分成比例带设置人现在的显示名：系统设置的、账号已删除的为 null。当前生效的、刚设置的也带。
func TestShareSetsShowWhoSetThem(t *testing.T) {
	e := newComponentEnv(t)
	// componentEnv 的两套是系统设置的（没有操作人）。
	var history []shareSetView
	r := e.c.get(e.path(e.gear, "/shares")).wantStatus(http.StatusOK)
	r.decode(&history)
	var raw []json.RawMessage
	r.decode(&raw)
	wantKeys(t, "一套比例", raw[0], "id", "component_id", "effective_from", "note", "created_at", "created_by", "created_by_name", "created_by_deleted", "entries")
	if history[0].CreatedByName != nil || history[1].CreatedByName != nil || !strings.Contains(string(raw[0]), `"created_by_name":null`) {
		t.Fatalf("系统设置的没有设置人：%s", r.body)
	}

	// 管理员设一套：返回的、历史里的、组件当前生效的都带他的显示名。
	var set shareSetView
	e.c.post(e.path(e.kitchen, "/shares"), map[string]any{"effective_from": "2027-01-01",
		"entries": []map[string]any{{"member_id": memberSM, "ratio_bps": 10000}}}).wantStatus(http.StatusOK).decode(&set)
	if set.CreatedByName == nil || *set.CreatedByName != "frank" {
		t.Fatalf("刚设置的：%+v", set)
	}
	// 另一个人设的一套，之后他的账号被删了：名字没了，id 也置空。
	hr := e.makeUser("hr", userOpts{roles: []string{"admin"}, totp: true})
	hc := e.loggedIn(hr)
	hc.reauth(hr) // 设分成比例要先完成身份确认
	hc.post(e.path(e.kitchen, "/shares"), map[string]any{"effective_from": "2026-06-01",
		"entries": []map[string]any{{"member_id": memberWalter, "ratio_bps": 10000}}}).wantStatus(http.StatusOK)
	if _, err := e.conn.Exec(`DELETE FROM users WHERE id = ?`, hr.ID); err != nil {
		t.Fatal(err)
	}
	e.c.get(e.path(e.kitchen, "/shares")).wantStatus(http.StatusOK).decode(&history)
	if len(history) != 2 || history[0].CreatedByName == nil || *history[0].CreatedByName != "frank" ||
		history[1].CreatedByName != nil || history[1].CreatedBy != nil {
		t.Fatalf("历史：%+v", history)
	}
	if cs := e.component(e.kitchen).CurrentShares; cs == nil || cs.CreatedByName == nil || *cs.CreatedByName != "frank" {
		t.Fatalf("当前生效的：%+v", cs)
	}
	// 改了显示名就跟着变。
	if _, err := e.conn.Exec(`UPDATE users SET display_name = '管理员' WHERE id = ?`, e.admin.ID); err != nil {
		t.Fatal(err)
	}
	e.c.get(e.path(e.kitchen, "/shares")).wantStatus(http.StatusOK).decode(&history)
	if *history[0].CreatedByName != "管理员" {
		t.Fatalf("显示名：%+v", history[0])
	}
}

func TestComponentPermissions(t *testing.T) {
	e := newComponentEnv(t)
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get("/api/components").wantStatus(http.StatusOK)
	viewer.get(e.path(e.gear)).wantStatus(http.StatusOK)
	viewer.get(e.path(e.gear, "/shares")).wantStatus(http.StatusOK)
	for _, req := range []struct{ method, path string }{
		{"PATCH", e.path(e.gear)}, {"PATCH", e.path(e.gear, "/platforms/pe")}, {"POST", e.path(e.gear, "/shares")},
		{"DELETE", e.path(e.gear, "/shares/1")},
	} {
		viewer.do(req.method, req.path, `{"skip_sync": true}`).wantError(http.StatusForbidden, "forbidden")
	}
	// 只看自己账的成员看不到组件目录（流水另有接口）。
	member := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	member.get("/api/components").wantError(http.StatusForbidden, "forbidden")
	member.get(e.path(e.gear, "/shares")).wantError(http.StatusForbidden, "forbidden")
}

// 组件接口、按组件的流水里每个平台的拉取状态带着"实际拉全到哪天、最近缺几天"，与 /api/sync/states 一样算。
func TestComponentSyncShowsCoverage(t *testing.T) {
	e := newComponentEnv(t)
	e.coverFlows("2026-11-15", "2027-01-14") // 最近 62 天里今天以前的每一天都拉全了（写在这些日子结束以后）
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-12-01'`, e.listingID(e.gear, catalog.PlatformPC)); err != nil {
		t.Fatal(err)
	}
	gear := e.component(e.gear)
	pe, pc := gear.Platforms[0].Sync, gear.Platforms[1].Sync
	if pe.CoveredThrough != "2027-01-14" || pe.RecentMissingDays != 0 || pc.CoveredThrough != "2026-11-30" || pc.RecentMissingDays != 1 {
		t.Fatalf("组件详情：%+v / %+v", pe, pc)
	}
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	for _, st := range states[:2] {
		want := pe
		if st.Platform == "pc" {
			want = pc
		}
		if st.CoveredThrough != want.CoveredThrough || st.RecentMissingDays != want.RecentMissingDays {
			t.Fatalf("与拉取状态页不一致：%+v / %+v", st, want)
		}
	}
	var list []componentView
	e.c.get("/api/components").wantStatus(http.StatusOK).decode(&list)
	if mustJSON(list[0].Platforms[1].Sync) != mustJSON(pc) {
		t.Fatalf("组件列表：%+v", list[0].Platforms[1].Sync)
	}
	var flows []componentFlowView
	e.c.get("/api/flow/components?from=2026-12-01&to=2027-01-15").wantStatus(http.StatusOK).decode(&flows)
	for _, f := range flows {
		if f.ComponentID == e.gear && (f.Platforms[1].Sync == nil || f.Platforms[1].Sync.RecentMissingDays != 1) {
			t.Fatalf("按组件的流水：%+v", f.Platforms)
		}
	}
	raw := e.c.get(e.path(e.gear)).wantStatus(http.StatusOK)
	var v map[string]json.RawMessage
	raw.decode(&v)
	var platforms []map[string]json.RawMessage
	_ = json.Unmarshal(v["platforms"], &platforms)
	wantKeys(t, "拉取状态", platforms[0]["sync"], "component_id", "platform", "last_attempt_at", "last_success_at", "last_error",
		"last_error_code", "failures", "next_due_at", "synced_from", "synced_to", "covered_through", "recent_missing_days",
		"recent_disputed_days")
}

// 提交的和现在的完全一样：组件的负责人、备注、间隔，按平台跳过拉取，结算期备注——回答和真改了时一样（改后的样子），
// 只是不记审计。
func TestNoOpChangesAnswerTheSameWithoutAudit(t *testing.T) {
	e := newComponentEnv(t)
	twice := func(path string, body map[string]any, action string) {
		t.Helper()
		first := e.c.patch(path, body).wantStatus(http.StatusOK)
		n := len(e.auditOf("frank", action))
		again := e.c.patch(path, body).wantStatus(http.StatusOK)
		if string(first.body) != string(again.body) || n != 1 || len(e.auditOf("frank", action)) != 1 {
			t.Fatalf("%s 没变的修改：%s\n%s\n审计 %d → %d 行", path, first.body, again.body, n, len(e.auditOf("frank", action)))
		}
	}
	twice(e.path(e.gear), map[string]any{"owner_member_id": memberFrank, "sync_interval_minutes": 15, "notes": "主力"}, "items.updated")
	twice(e.path(e.gear, "/platforms/pc"), map[string]any{"skip_sync": true}, "items.skip_sync_set")
	twice("/api/periods/"+itoa(e.createPeriodForSync()), map[string]any{"notes": "下月补录"}, "income.period_notes_set")
}
