package audit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/db/dbtest"
)

var t0 = time.Unix(1_800_000_000, 0)

func mustRecord(t *testing.T, q db.Querier, e Entry) {
	t.Helper()
	if e.At.IsZero() {
		e.At = t0
	}
	if err := Record(context.Background(), q, e); err != nil {
		t.Fatal(err)
	}
}

type row struct {
	userID                       sql.NullInt64
	username, target, detail, ip sql.NullString
	action                       string
	createdAt                    int64
}

func lastRow(t *testing.T, conn *sql.DB) row {
	t.Helper()
	var r row
	err := conn.QueryRow(`SELECT user_id, username, action, target, detail, ip, created_at FROM audit_log ORDER BY id DESC LIMIT 1`).
		Scan(&r.userID, &r.username, &r.action, &r.target, &r.detail, &r.ip, &r.createdAt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecordStoresAllColumns(t *testing.T) {
	conn := dbtest.New(t)
	if _, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('boss', 'boss', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	uid := int64(1)
	mustRecord(t, conn, Entry{
		UserID: &uid, Username: "boss", Action: "admin.user_created", Target: "walter",
		Detail: map[string]any{"display_name": "小明 <&>", "role_ids": []int64{2, 3}},
		IP:     "10.0.0.1", At: t0.Add(5 * time.Second),
	})
	r := lastRow(t, conn)
	if r.userID.Int64 != 1 || r.username.String != "boss" || r.action != "admin.user_created" ||
		r.target.String != "walter" || r.ip.String != "10.0.0.1" || r.createdAt != t0.Unix()+5 {
		t.Fatalf("记录不对: %+v", r)
	}
	// 中文和 <>& 原样保留，不转义成 \uXXXX。
	if want := `{"display_name":"小明 <&>","role_ids":[2,3]}`; r.detail.String != want {
		t.Fatalf("detail = %s, want %s", r.detail.String, want)
	}
}

func TestRecordEmptyValuesAreNull(t *testing.T) {
	conn := dbtest.New(t)
	var nilMap map[string]any
	type empty struct {
		A string `json:"a,omitempty"`
	}
	for _, detail := range []any{nil, map[string]any{}, nilMap, empty{}, struct{}{}} {
		mustRecord(t, conn, Entry{Action: "auth.logout", Detail: detail})
		r := lastRow(t, conn)
		if r.detail.Valid || r.userID.Valid || r.username.Valid || r.target.Valid || r.ip.Valid {
			t.Fatalf("detail %#v: 空值应存 NULL, got %+v", detail, r)
		}
	}
	// 有内容的值照常保存，包括 false 和空列表。
	mustRecord(t, conn, Entry{Action: "auth.totp_enabled", Detail: map[string]any{"rebind": false}})
	if r := lastRow(t, conn); r.detail.String != `{"rebind":false}` {
		t.Fatalf("detail = %q", r.detail.String)
	}
	mustRecord(t, conn, Entry{Action: "admin.user_created", Detail: map[string]any{"nodes": []string{}}})
	if r := lastRow(t, conn); r.detail.String != `{"nodes":[]}` {
		t.Fatalf("detail = %q", r.detail.String)
	}
}

func TestRecordRejectsIncompleteEntries(t *testing.T) {
	conn := dbtest.New(t)
	ctx := context.Background()
	if err := Record(ctx, conn, Entry{Action: "auth.login"}); err == nil {
		t.Fatal("缺少时间应报错")
	}
	if err := Record(ctx, conn, Entry{At: t0}); err == nil {
		t.Fatal("缺少动作应报错")
	}
	if err := Record(ctx, conn, Entry{Action: "x", At: t0, Detail: make(chan int)}); err == nil {
		t.Fatal("无法转成 JSON 的详情应报错")
	}
	var n int
	conn.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&n)
	if n != 0 {
		t.Fatalf("出错时不应写入, got %d 行", n)
	}
}

// 审计和它记录的修改在同一个事务里：事务回滚，审计也不留。
func TestRecordFollowsTheTransaction(t *testing.T) {
	conn := dbtest.New(t)
	ctx := context.Background()
	boom := errors.New("boom")
	err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
		if err := Record(ctx, tx, Entry{Action: "admin.role_deleted", At: t0}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	var n int
	conn.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&n)
	if n != 0 {
		t.Fatalf("回滚后不应留下审计, got %d", n)
	}
}

func TestSystemEntry(t *testing.T) {
	conn := dbtest.New(t)
	mustRecord(t, conn, System("sync.finished", "账号 1", map[string]int{"failed": 0}, t0))
	r := lastRow(t, conn)
	if r.username.String != "system" || r.ip.String != "server" || r.userID.Valid || r.target.String != "账号 1" {
		t.Fatalf("系统任务的审计不对: %+v", r)
	}
}

func list(t *testing.T, conn *sql.DB, f Filter) *Page {
	t.Helper()
	page, err := List(context.Background(), conn, f)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func actions(p *Page) []string {
	out := []string{}
	for _, it := range p.Items {
		out = append(out, it.Action)
	}
	return out
}

// 列表分页。
func TestListPaging(t *testing.T) {
	conn := dbtest.New(t)
	for i := 0; i < 5; i++ {
		mustRecord(t, conn, Entry{Username: "boss", Action: "members.created", Target: fmt.Sprintf("m%d", i)})
	}
	page := list(t, conn, Filter{Limit: 2})
	if len(page.Items) != 2 || page.NextBeforeID == nil {
		t.Fatalf("第一页: %+v", page)
	}
	if page.Items[0].ID <= page.Items[1].ID {
		t.Fatal("应按 id 从新到旧")
	}
	if *page.NextBeforeID != page.Items[1].ID {
		t.Fatalf("游标应是本页最后一条的 id")
	}
	rest := list(t, conn, Filter{Limit: 200, BeforeID: *page.NextBeforeID})
	if rest.NextBeforeID != nil {
		t.Fatal("最后一页不应再有游标")
	}
	if len(rest.Items) != 3 {
		t.Fatalf("剩余 %d 条, want 3", len(rest.Items))
	}
	for _, it := range rest.Items {
		if it.ID >= *page.NextBeforeID {
			t.Fatalf("翻页后不应出现游标之后的记录: %d", it.ID)
		}
	}
	// 正好取完时不给游标。
	if p := list(t, conn, Filter{Limit: 5}); p.NextBeforeID != nil || len(p.Items) != 5 {
		t.Fatalf("恰好一页: %+v", p)
	}
	// 默认 50 条。
	if p := list(t, conn, Filter{}); len(p.Items) != 5 {
		t.Fatalf("默认每页: %d", len(p.Items))
	}
}

func TestListItemFields(t *testing.T) {
	conn := dbtest.New(t)
	mustRecord(t, conn, Entry{Action: "auth.login_failed", Target: "ghost", IP: "1.2.3.4", Username: "ghost"})
	mustRecord(t, conn, Entry{Action: "auth.logout"})
	page := list(t, conn, Filter{})
	if len(page.Items) != 2 {
		t.Fatal(len(page.Items))
	}
	logout, failed := page.Items[0], page.Items[1]
	if logout.Username != nil || logout.Target != nil || logout.Detail != nil || logout.IP != nil || logout.UserID != nil {
		t.Fatalf("NULL 列应为 nil: %+v", logout)
	}
	if *failed.Target != "ghost" || *failed.IP != "1.2.3.4" || failed.CreatedAt != t0.Unix() {
		t.Fatalf("字段不对: %+v", failed)
	}
}

// 列表的筛选：动作按前缀匹配，_ 和 % 按字面理解。
func TestListFilters(t *testing.T) {
	conn := dbtest.New(t)
	for _, a := range []string{"admin.role_created", "admin.role_updated", "admin.user_created", "admin.role_deleted", "adminxrole_x"} {
		mustRecord(t, conn, Entry{Username: "Boss", Action: a})
	}
	mustRecord(t, conn, Entry{Username: "other", Action: "admin.role_created"})
	mustRecord(t, conn, Entry{Username: "100%", Action: "weird%action"})

	got := actions(list(t, conn, Filter{Action: "admin.role_", Username: "boss"}))
	if strings.Join(got, ",") != "admin.role_deleted,admin.role_updated,admin.role_created" {
		t.Fatalf("前缀 + 用户名筛选: %v", got)
	}
	if got := actions(list(t, conn, Filter{Action: "admin_role"})); len(got) != 0 {
		t.Fatalf("下划线应按字面匹配: %v", got)
	}
	if got := actions(list(t, conn, Filter{Action: "admin.role"})); len(got) != 4 {
		t.Fatalf("前缀匹配: %v", got)
	}
	if got := actions(list(t, conn, Filter{Action: "weird%"})); len(got) != 1 {
		t.Fatalf("%% 应按字面匹配: %v", got)
	}
	if got := actions(list(t, conn, Filter{Action: "%"})); len(got) != 0 {
		t.Fatalf("单独的 %% 不应匹配全部: %v", got)
	}
	if got := actions(list(t, conn, Filter{Username: "BOSS"})); len(got) != 5 {
		t.Fatalf("用户名应不区分大小写: %v", got)
	}
	if got := actions(list(t, conn, Filter{Username: "bos"})); len(got) != 0 {
		t.Fatalf("用户名应精确匹配: %v", got)
	}
	if got := actions(list(t, conn, Filter{Username: "100%"})); len(got) != 1 {
		t.Fatalf("用户名里的 %% 不是通配: %v", got)
	}
}

// 第 24 条：按时间段、对象、精确动作筛，带总数（总数不看翻页游标）。
func TestListByTimeTargetAndExactAction(t *testing.T) {
	conn := dbtest.New(t)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	mustRecord(t, conn, Entry{Action: "auth.user_locked", Target: "Alice", IP: "1.2.3.4", At: at(0)})
	mustRecord(t, conn, Entry{Action: "auth.user_locked_extra", Target: "alice", At: at(10)})
	mustRecord(t, conn, Entry{Action: "auth.user_locked", Target: "bob", At: at(20)})
	mustRecord(t, conn, Entry{Action: "auth.user_locked", Target: "alice", At: at(30)})
	mustRecord(t, conn, Entry{Action: "auth.ip_blocked", Target: "2001:db8:1:2::/64", At: at(40)})
	mustRecord(t, conn, Entry{Action: "auth.user_locked", Target: "alice", At: at(50)})

	// 精确动作 + 对象（不区分大小写）：alice 被锁了 3 次；前缀匹配会把 auth.user_locked_extra 也算进去。
	p := list(t, conn, Filter{ExactAction: "auth.user_locked", Target: "ALICE"})
	if len(p.Items) != 3 || p.Total != 3 || p.NextBeforeID != nil {
		t.Fatalf("精确动作 + 对象：%+v", p)
	}
	if p := list(t, conn, Filter{Action: "auth.user_locked", Target: "alice"}); p.Total != 4 {
		t.Fatalf("前缀匹配：%+v", p)
	}
	// 时间段：含开始、不含结束。
	p = list(t, conn, Filter{ExactAction: "auth.user_locked", From: at(0).Unix(), To: at(30).Unix()})
	if got := actions(p); len(got) != 2 || p.Total != 2 || *p.Items[0].Target != "bob" || *p.Items[1].Target != "Alice" {
		t.Fatalf("时间段：%+v", p.Items)
	}
	if p := list(t, conn, Filter{From: at(41).Unix()}); p.Total != 1 || *p.Items[0].Target != "alice" {
		t.Fatalf("只给开始：%+v", p)
	}
	if p := list(t, conn, Filter{To: at(10).Unix()}); p.Total != 1 || *p.Items[0].Target != "Alice" {
		t.Fatalf("只给结束：%+v", p)
	}
	if p := list(t, conn, Filter{Target: "2001:db8:1:2::/64"}); p.Total != 1 || p.Items[0].Action != "auth.ip_blocked" {
		t.Fatalf("按来访地址：%+v", p)
	}
	// 总数不看翻页游标：翻到第二页时还是全部的条数。
	first := list(t, conn, Filter{Limit: 2})
	second := list(t, conn, Filter{Limit: 2, BeforeID: *first.NextBeforeID})
	if first.Total != 6 || second.Total != 6 || len(second.Items) != 2 {
		t.Fatalf("总数：%d %d %d", first.Total, second.Total, len(second.Items))
	}
	if p := list(t, conn, Filter{Target: "nobody"}); p.Total != 0 || len(p.Items) != 0 {
		t.Fatalf("没有符合的：%+v", p)
	}
}

func TestListRejectsBadParameters(t *testing.T) {
	conn := dbtest.New(t)
	long := strings.Repeat("长", 65)
	for _, f := range []Filter{{Limit: -1}, {Limit: 201}, {Action: long}, {Username: long}, {ExactAction: long},
		{Target: strings.Repeat("长", 201)}, {From: -1}, {To: -1}, {BeforeID: -1}, {From: 100, To: 100}, {From: 200, To: 100}} {
		_, err := List(context.Background(), conn, f)
		e, ok := apperr.As(err)
		if !ok || e.Status != 400 || e.Code != "invalid_input" {
			t.Fatalf("%+v: err = %v", f, err)
		}
	}
	if _, err := List(context.Background(), conn, Filter{Limit: 200, Action: strings.Repeat("长", 64)}); err != nil {
		t.Fatalf("边界值应接受: %v", err)
	}
}

func TestPrune(t *testing.T) {
	conn := dbtest.New(t)
	ctx := context.Background()
	old, recent := t0.Add(-91*24*time.Hour), t0.Add(-89*24*time.Hour)
	mustRecord(t, conn, Entry{Action: "auth.login_failed", At: old})
	mustRecord(t, conn, Entry{Action: "auth.login_failed", At: recent})
	mustRecord(t, conn, Entry{Action: "auth.login", At: old})
	n, err := Prune(ctx, conn, "auth.login_failed", t0.Add(-90*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
	got := actions(list(t, conn, Filter{}))
	if strings.Join(got, ",") != "auth.login,auth.login_failed" {
		t.Fatalf("只应删掉过期的那一种动作: %v", got)
	}
	if _, err := Prune(ctx, conn, "", t0); err == nil {
		t.Fatal("不指定动作应报错，免得误删全部审计")
	}
}

// 按"几种动作 + 对象"的组合读：任一组合符合就算，新的在前（按记录时间，同一时间按 id），带操作人现在的显示名；
// 对象、动作都精确匹配；limit 生效；组合为空时是空的。
func TestRelatedTo(t *testing.T) {
	conn := dbtest.New(t)
	ctx := context.Background()
	res, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('frank', '小D', 'x', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()
	at := func(sec int64) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	for _, e := range []Entry{
		{Action: "income.period_created", Target: "2026-11", UserID: &uid, Username: "frank", At: at(1)},                     // 1 ✓
		{Action: "income.bank_amounts_set", Target: "7", UserID: &uid, Username: "frank", At: at(3)},                         // 2 ✓
		{Action: "sync.component_synced", Target: "7", Username: "frank", At: at(4)},                                         // 3 ✗ 动作不对
		{Action: "income.calculated", Target: "8", Username: "frank", At: at(5)},                                             // 4 ✗ 对象不对
		{Action: "income.period_created", Target: "7", Username: "frank", At: at(6)},                                         // 5 ✗ 这种动作要对象是名字
		{Action: "sync.period_synced", Target: "7", Username: SystemUsername, Detail: map[string]any{"total": 1}, At: at(2)}, // 6 ✓ 时间早于 2
		{Action: "income.calculated", Target: "7", Username: "gone", At: at(3)},                                              // 7 ✓ 与 2 同一时间
	} {
		mustRecord(t, conn, e)
	}
	matches := []Match{
		{Actions: []string{"income.bank_amounts_set", "income.calculated", "sync.period_synced"}, Target: "7"},
		{Actions: []string{"income.period_created"}, Target: "2026-11"},
	}
	items, err := RelatedTo(ctx, conn, matches, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, fmt.Sprintf("%d:%s", it.ID, it.DisplayName))
	}
	if strings.Join(got, " ") != "7: 2:小D 6: 1:小D" {
		t.Fatalf("按时间、id 新的在前：%v", got)
	}
	if items[2].Detail == nil || *items[2].Detail != `{"total":1}` || items[2].Username == nil || *items[2].Username != SystemUsername ||
		items[3].UserID == nil || *items[3].UserID != uid || items[3].Target == nil || *items[3].Target != "2026-11" {
		t.Fatalf("各列：%+v / %+v", items[2], items[3])
	}
	if two, _ := RelatedTo(ctx, conn, matches, 2); len(two) != 2 || two[1].ID != 2 {
		t.Fatalf("limit：%+v", two)
	}
	if none, err := RelatedTo(ctx, conn, nil, 10); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("没有组合：%#v %v", none, err)
	}
	if _, err := RelatedTo(ctx, conn, matches, 0); err == nil {
		t.Fatal("limit 0 应被拒绝")
	}
	if _, err := RelatedTo(ctx, conn, []Match{{Target: "7"}}, 10); err == nil {
		t.Fatal("没有动作的组合应被拒绝")
	}
}
