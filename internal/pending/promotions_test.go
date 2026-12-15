package pending

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db/dbtest"
	"arris/internal/netease"
	"arris/internal/promotions"
)

// 推广位的五类转成待处理事项：先后、字段、要紧、截止；角标的数是这几类件数之和。哪些算、哪些不算的细节在 internal/promotions 的测试里。
func TestPromotionsGroups(t *testing.T) {
	conn := dbtest.New(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := bjtime.MustParse("2026-12-16").Start().Add(12 * time.Hour)
	execWeek := bjtime.MustParse("2026-12-14").Start().Unix()
	display := bjtime.MustParse("2026-12-28").Start().Unix()
	item := func(c int) string { return fmt.Sprintf("46%017d", c) }
	exec(`INSERT INTO netease_accounts(id,label,is_active,created_at,updated_at) VALUES(1,'账号一',1,0,0)`)
	for c := 11; c <= 14; c++ {
		exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(?,1,?,?,0,0)`, c, item(c), fmt.Sprintf("示例 %d", c))
		exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,
			overrides,image_confirmed,updated_at) VALUES(?,1,1,?,'rotate','','','','',0,'','','[]',0,0)`, c, item(c))
	}
	op := func(n, component int, state string, expires, updated int64, set ...string) (string, string) {
		id := fmt.Sprintf("%032x", n)
		dev := strings.Repeat(fmt.Sprint(n), 64)
		exec(`INSERT INTO promotion_applications(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,
			baseline_ids,state,recent,expires_at,created_at,updated_at) VALUES(?,1,?,?,1,?,?,?,0,?,'[]','checking',0,?,?,?)`,
			id, dev, component, item(component), fmt.Sprintf("示例 %d", component), display, strings.Repeat("f", 64), expires, updated, updated)
		exec(`UPDATE promotion_applications SET `+strings.Join(append([]string{"state='" + state + "'"}, set...), ",")+` WHERE id=?`, id)
		return id, dev
	}
	n := now.Unix()
	confirm, _ := op(1, 11, "confirm", n+300, n-60, "attempt=1", "repeat_pending=1", "image_url='https://x.example/p.png'")
	expired, _ := op(4, 14, "confirm", n-300, n-900, "attempt=1", "repeat_pending=1", "image_url='https://x.example/p.png'")
	unknown, _ := op(2, 12, "unknown", n+300, n-120, "attempt=1", "receipt_conflict=1", "remote_id='r-9'")
	retry, dev := op(3, 13, "failed", n+300, n-30)
	exec(`INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,approved_at,updated_at)
		VALUES(1,1,?,1,0,'18:00','2027-01-31','[{"component_id":13,"version":1}]',0,0)`, dev)
	exec(`INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,operation_id,updated_at)
		VALUES(?,?,1,1,1,?,?,?,'linked',?,0)`, dev, execWeek, display, n-600, n+1200, retry)
	store := &promotions.Store{DB: conn, Now: func() time.Time { return now }}
	if err := store.NoteCorrections(context.Background(), 1, []netease.PromotionApplication{{ID: "app-7", Platform: netease.PlatformPC,
		ItemID: "5600000000000000014", Name: "电脑版", Start: display, Applied: n - 86400, Status: promotions.StatusToModify}}); err != nil {
		t.Fatal(err)
	}

	groups, err := Promotions(context.Background(), conn, now)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, g := range groups {
		kinds = append(kinds, g.Kind)
		if len(g.Entries) != 1 {
			t.Fatalf("%s：%+v", g.Kind, g.Entries)
		}
	}
	if !slices.Equal(kinds, PromotionKinds) {
		t.Fatalf("类别：%v", kinds)
	}
	if PromotionCount(groups) != 5 {
		t.Fatalf("角标：%d", PromotionCount(groups))
	}
	c, x, u, r, m := groups[0].Entries[0], groups[1].Entries[0], groups[2].Entries[0], groups[3].Entries[0], groups[4].Entries[0]
	if x.PromotionID != expired || x.ValidUntil != n-300 || !x.Urgent || x.At != n-900 || x.ComponentID != 14 {
		t.Fatalf("二次确认已过期：%+v", x)
	}
	if c.PromotionID != confirm || c.ValidUntil != n+300 || !c.Urgent || c.At != n-60 || c.AccountLabel != "账号一" || c.ComponentID != 11 ||
		c.ComponentName != "示例 11" || c.ItemID != item(11) || c.Platform != "pe" || c.StartTime != display {
		t.Fatalf("等待二次确认：%+v", c)
	}
	if u.PromotionID != unknown || u.ValidUntil != 0 || !u.Urgent || u.Code != "receipt_conflict" || u.ApplicationID != "r-9" || u.ReleaseAt != 0 {
		t.Fatalf("结果不明：%+v", u)
	}
	if r.PromotionID != retry || r.ValidUntil != n+1200 || r.Urgent || r.ComponentID != 13 {
		t.Fatalf("可重试的未提交：%+v", r)
	}
	if m.PromotionID != "" || m.ApplicationID != "app-7" || m.Platform != "pc" || m.At != n-86400 || m.ComponentID != 0 || m.Urgent {
		t.Fatalf("网易待更正：%+v", m)
	}
	if g := (Group{Kind: KindPromotionConfirm, Entries: groups[0].Entries}); g.Since() != n-60 || !g.Urgent() {
		t.Fatal("since、urgent 同别的几类的算法")
	}

	// 网易那边改好了：那一类就没有，别的照旧；别的类别的件数不算进角标。
	if err := store.NoteCorrections(context.Background(), 1, nil); err != nil {
		t.Fatal(err)
	}
	groups, err = Promotions(context.Background(), conn, now)
	if err != nil || len(groups) != 4 || PromotionCount(groups) != 4 || PromotionCount(append(groups, Group{Kind: KindSendUnknown, Entries: []Entry{{}}})) != 4 {
		t.Fatalf("%+v %v", groups, err)
	}
}
