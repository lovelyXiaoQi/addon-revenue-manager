package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
	"arris/internal/pending"
	"arris/internal/promotions"
)

// promotionFixSource 是推广位页面读网易时的替身：申请记录由测试给。
type promotionFixSource struct {
	AccountService
	apps []netease.PromotionApplication
}

func (s *promotionFixSource) ReadPromotions(context.Context, int64) (*promotions.Snapshot, error) {
	return &promotions.Snapshot{ResourcePosition: true, WeeklyLimit: promotions.WeeklyLimit, Weeks: []promotions.Week{},
		Applications: s.apps, Items: []netease.PromotionItem{}}, nil
}

// b175：推广位里停下来等人的五类进总览的待处理，侧栏「推广位」的角标是它们 count 之和。promotions.view 才有；网易待更正之外
// 的四类另要 promotions.apply；网易待更正在推广位页面读过网易之后记进库，服务重启后照样在。只算启用中的账号。
func TestTodosPromotions(t *testing.T) {
	h := promotionHarness(t) // 账号 91、92 启用，93 停用；组件 81、82 在 91，83 在 92
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(84,93,'4600000000000000004','停用账号的',0,0)`)
	for _, c := range [][2]int64{{81, 91}, {82, 91}, {83, 92}, {84, 93}} {
		exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,
			overrides,image_confirmed,updated_at) VALUES(?,?,1,?,'rotate','','','','',0,'','','[]',0,0)`, c[0], c[1], fmt.Sprintf("460000000000000000%d", c[0]-80))
	}
	now := h.clock.Now().Unix()
	execWeek := now - 86400
	display := execWeek + 14*86400
	n := 0
	op := func(account, component int64, state string, expires, updated int64, set ...string) (string, string) {
		t.Helper()
		n++
		id, dev := fmt.Sprintf("%032x", n), strings.Repeat(fmt.Sprint(n), 64)
		exec(`INSERT INTO promotion_applications(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,
			baseline_ids,state,recent,expires_at,created_at,updated_at) VALUES(?,?,?,?,1,?,?,?,0,?,'[]','checking',0,?,?,?)`,
			id, account, dev, component, fmt.Sprintf("460000000000000000%d", component-80), fmt.Sprintf("作品 %d", component), display,
			strings.Repeat("f", 64), expires, updated, updated)
		exec(`UPDATE promotion_applications SET `+strings.Join(append([]string{"state='" + state + "'"}, set...), ",")+` WHERE id=?`, id)
		return id, dev
	}
	confirmSet := []string{"attempt=1", "repeat_pending=1", "image_url='https://x.example/p.png'"}
	confirm, _ := op(91, 81, "confirm", now+300, now-60, confirmSet...)
	expired, _ := op(92, 83, "confirm", now-1, now-600, confirmSet...) // 过了确认截止：另成一类
	unknown, _ := op(92, 83, "unknown", now+300, now-120, "attempt=1", fmt.Sprintf("sent_at=%d", now-900))
	op(93, 84, "unknown", now+300, now-120, "attempt=1") // 停用的账号：不算
	retry, dev := op(91, 82, "failed", now+300, now-30)
	exec(`INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,approved_at,updated_at)
		VALUES(91,1,?,1,0,'18:00','2099-01-01','[{"component_id":82,"version":1}]',0,0)`, dev)
	exec(`INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,operation_id,updated_at)
		VALUES(?,?,1,91,1,?,?,?,'linked',?,0)`, dev, execWeek, display, now-600, now+1200, retry)
	ended, _ := op(91, 81, "failed", now+300, now-30) // 时段已经结束：不算
	exec(`UPDATE promotion_applications SET developer=? WHERE id=?`, dev, ended)
	exec(`INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,operation_id,updated_at)
		VALUES(?,?,2,91,1,?,?,?,'linked',?,0)`, dev, execWeek, display, now-7200, now-60, ended)

	src := &promotionFixSource{AccountService: h.srv.deps.Accounts, apps: []netease.PromotionApplication{
		{ID: "app-1", Platform: netease.PlatformPE, ItemID: "4600000000000000002", Name: "作品 82", Start: display, Applied: now - 86400, Status: promotions.StatusToModify},
		{ID: "app-2", Platform: netease.PlatformPE, ItemID: "4600000000000000001", Name: "作品 81", Start: display, Applied: now - 3600, Status: "reviewing"},
	}}
	h.srv.deps.Accounts = src
	h.makeRole("view", "promotions.view")
	h.makeRole("apply", "promotions.view", "promotions.apply")
	h.makeRole("applyonly", "promotions.apply")
	h.makeRole("items", "items.view")
	viewer := h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"view"}, totp: true}))
	operator := h.loggedIn(h.makeUser("operator", userOpts{roles: []string{"apply"}, totp: true}))
	applyOnly := h.loggedIn(h.makeUser("applyonly", userOpts{roles: []string{"applyonly"}, totp: true}))
	other := h.loggedIn(h.makeUser("other", userOpts{roles: []string{"items"}, totp: true}))

	todos := func(c *client) ([]todoView, []json.RawMessage) {
		t.Helper()
		r := c.get("/api/overview/todos").wantStatus(http.StatusOK)
		var list []todoView
		var raw []json.RawMessage
		r.decode(&list)
		r.decode(&raw)
		return list, raw
	}
	badge := func(list []todoView) int {
		total := 0
		for _, td := range list {
			if strings.HasPrefix(td.Kind, "promotion_") {
				total += td.Count
			}
		}
		return total
	}

	// 网易待更正要等推广位页面读过网易。
	list, _ := todos(operator)
	if kindsOf(list) != "promotion_confirm promotion_confirm_expired promotion_unknown promotion_retry" || badge(list) != 4 {
		t.Fatalf("读网易之前：%s", kindsOf(list))
	}
	viewer.get("/api/promotions/91").wantStatus(http.StatusOK)

	list, raw := todos(operator)
	if kindsOf(list) != "promotion_confirm promotion_confirm_expired promotion_unknown promotion_retry promotion_to_modify" {
		t.Fatalf("promotions.view + apply：%s", kindsOf(list))
	}
	// 待更正存在库里：不经过这个服务的内存，直接按库算也是这些（服务重启后照样在）。
	if h.count(`SELECT COUNT(*) FROM promotion_corrections WHERE account_id=91 AND application_id='app-1'`) != 1 {
		t.Fatal("待更正没有存进库")
	}
	groups, err := pending.Promotions(context.Background(), h.conn, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if badge(list) != 5 || badge(list) != pending.PromotionCount(groups) {
		t.Fatalf("角标：%d，待处理里共 %d 件", badge(list), pending.PromotionCount(groups))
	}
	c, x, u, r, m := list[0], list[1], list[2], list[3], list[4]
	if x.Count != 1 || !x.Urgent || x.Entries[0].PromotionID != expired || *x.Entries[0].ValidUntil != now-1 || x.Entries[0].AccountID != 92 {
		t.Fatalf("二次确认已过期：%+v", x)
	}
	if c.Count != 1 || !c.Urgent || c.Since != now-60 || c.Entries[0].PromotionID != confirm || *c.Entries[0].ValidUntil != now+300 ||
		c.Entries[0].AccountID != 91 || c.Entries[0].AccountLabel != "甲" || *c.Entries[0].ComponentID != 81 || *c.Entries[0].StartTime != display {
		t.Fatalf("等待二次确认：%+v", c)
	}
	if u.Count != 1 || !u.Urgent || u.Entries[0].PromotionID != unknown || *u.Entries[0].ReleaseAt != now-900+600 || u.Entries[0].ValidUntil != nil {
		t.Fatalf("结果不明：%+v", u)
	}
	if r.Count != 1 || r.Urgent || r.Entries[0].PromotionID != retry || *r.Entries[0].ValidUntil != now+1200 {
		t.Fatalf("可重试的未提交：%+v", r)
	}
	if m.Count != 1 || m.Entries[0].ApplicationID != "app-1" || *m.Entries[0].ComponentID != 82 || m.Entries[0].PromotionID != "" ||
		m.Entries[0].ItemID != "4600000000000000002" || m.Since != now-86400 {
		t.Fatalf("网易待更正：%+v", m)
	}
	wantKeys(t, "promotion_confirm", raw[0], "kind", "count", "since", "urgent", "entries")

	// 只有 promotions.view：只看得到网易待更正；没有 promotions.view 的什么都没有。
	if list, _ := todos(viewer); kindsOf(list) != "promotion_to_modify" || badge(list) != 1 {
		t.Fatalf("只有 promotions.view：%s", kindsOf(list))
	}
	for name, cl := range map[string]*client{"只有 promotions.apply": applyOnly, "没有推广位权限": other} {
		if list, _ := todos(cl); badge(list) != 0 {
			t.Fatalf("%s：%s", name, kindsOf(list))
		}
	}

	// 再读一次，网易那边已经没有待更正了：这一类跟着没了。
	src.apps = src.apps[1:]
	viewer.get("/api/promotions/91").wantStatus(http.StatusOK)
	if list, _ := todos(operator); kindsOf(list) != "promotion_confirm promotion_confirm_expired promotion_unknown promotion_retry" || badge(list) != 4 {
		t.Fatalf("待更正改好之后：%s", kindsOf(list))
	}
	// 确认截止一过，等待二次确认就挪到已过期那一类（角标不少）。
	h.clock.Advance(301 * time.Second)
	if list, _ := todos(operator); kindsOf(list) != "promotion_confirm_expired promotion_unknown promotion_retry" || list[0].Count != 2 || badge(list) != 4 {
		t.Fatalf("过了确认截止：%s", kindsOf(list))
	}
}
