package promotions

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/netease"
)

// 推广位待处理的固定场景：北京时间 2026-12-16（周三）12:00；执行周是 12-14 那一周，展示周在两周后。账号 1、2 启用，账号 3 停用。
var (
	pendNow     = bjtime.MustParse("2026-12-16").Start().Add(12 * time.Hour)
	pendExec    = bjtime.MustParse("2026-12-14").Start().Unix()
	pendDisplay = bjtime.MustParse("2026-12-28").Start().Unix()
)

type pendFixture struct {
	t    *testing.T
	conn *sql.DB
	n    int
}

func newPendFixture(t *testing.T) *pendFixture {
	t.Helper()
	f := &pendFixture{t: t, conn: dbtest.New(t)}
	f.exec(`INSERT INTO netease_accounts(id,label,is_active,sort_order,created_at,updated_at) VALUES(1,'账号一',1,1,0,0),(2,'账号二',1,2,0,0),(3,'停用的',0,3,0,0)`)
	for i, acct := range []int64{1, 1, 1, 1, 2, 2, 3, 3} {
		c := 11 + i
		f.exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at) VALUES(?,?,?,?,0,0)`, c, acct, item(c), fmt.Sprintf("示例 %d", c))
		f.exec(`INSERT INTO listings(component_id,account_id,platform,item_id,status,first_seen_at,last_seen_at) VALUES(?,?,'pe',?,'online',0,0)`, c, acct, item(c))
		f.exec(`INSERT INTO promotion_materials(component_id,account_id,version,item_id,mode,feature,activity,update_text,extra,regular,valid_from,valid_until,
			overrides,image_confirmed,updated_at) VALUES(?,?,1,?,'rotate','','','','',0,'','','[]',0,0)`, c, acct, item(c))
	}
	return f
}

func item(component int) string { return fmt.Sprintf("46%017d", component) }

func (f *pendFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.conn.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

// op 插一笔申请操作；每笔用自己的开发者身份（同一开发者只能有一笔没了结的）。set 是额外的列，如 "attempt=1"。
func (f *pendFixture) op(account int64, component int, state string, expires, updated int64, set ...string) string {
	f.t.Helper()
	f.n++
	id := fmt.Sprintf("%032x", f.n)
	dev := strings.Repeat(fmt.Sprintf("%x", f.n%16), 64)
	f.exec(`INSERT INTO promotion_applications(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,
		baseline_ids,state,recent,expires_at,created_at,updated_at) VALUES(?,?,?,?,1,?,?,?,0,?,'[]','checking',0,?,?,?)`,
		id, account, dev, component, item(component), fmt.Sprintf("示例 %d", component), pendDisplay, strings.Repeat("f", 64), expires, updated, updated)
	extra := append([]string{"state='" + state + "'"}, set...)
	f.exec(`UPDATE promotion_applications SET `+strings.Join(extra, ",")+` WHERE id=?`, id)
	return id
}

func (f *pendFixture) developer(id string) string {
	var dev string
	if err := f.conn.QueryRow(`SELECT developer FROM promotion_applications WHERE id=?`, id).Scan(&dev); err != nil {
		f.t.Fatal(err)
	}
	return dev
}

// schedule 给账号一个启用的排期（版本 revision），开发者同 dev。
func (f *pendFixture) schedule(account int64, revision int64, dev string) {
	f.exec(`INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,approved_at,updated_at)
		VALUES(?,?,?,1,0,'18:00','2027-01-31','[{"component_id":11,"version":1}]',0,0)`, account, revision, dev)
}

// slot 把申请 op 挂到一个执行时段上（时段结束 endAt）。
func (f *pendFixture) slot(account int64, revision int64, ordinal int, dev, op string, endAt int64) {
	f.exec(`INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,operation_id,updated_at)
		VALUES(?,?,?,?,?,?,?,?,'linked',?,0)`, dev, pendExec, ordinal, account, revision, pendDisplay, endAt-3600, endAt, op)
}

func ids(list []Waiting) []string {
	var out []string
	for _, w := range list {
		out = append(out, w.ID)
	}
	return out
}

func TestPendingAttentionConfirmAndUnknown(t *testing.T) {
	f := newPendFixture(t)
	now := pendNow.Unix()
	confirm := func(account int64, component int, expires int64) string {
		return f.op(account, component, "confirm", expires, now-60, "attempt=1", "repeat_pending=1", "image_url='https://x.example/p.png'")
	}
	late := confirm(1, 12, now+300)
	soon := confirm(1, 11, now+120)
	atDeadline := confirm(1, 13, now)                       // 截止就在此刻：确认不了了，算已过期
	expired := confirm(1, 14, now-60)                       // 已经过了截止
	confirm(3, 17, now+600)                                 // 停用的账号
	confirm(3, 18, now-600)                                 // 停用的账号（已过期的也不算）
	f.op(2, 15, "done", now+600, now-60, "remote_id='r-1'") // 状态不对
	plain := f.op(2, 15, "unknown", now+600, now-600, "attempt=1", "sent_at="+fmt.Sprint(now-700))
	conflict := f.op(2, 16, "unknown", now+600, now-900, "attempt=1", "sent_at="+fmt.Sprint(now-1000), "receipt_conflict=1", "remote_id='r-2'")
	f.op(3, 18, "unknown", now+600, now-900, "attempt=1") // 停用的账号
	f.op(1, 12, "failed", now+600, now-60)                // 状态不对（没挂到时段上，也不算可重试）

	a, err := PendingAttention(context.Background(), f.conn, pendNow)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(a.Confirm), []string{soon, late}) {
		t.Fatalf("等待二次确认：%v，要 %v", ids(a.Confirm), []string{soon, late})
	}
	if c := a.Confirm[0]; c.Deadline != now+120 || c.AccountLabel != "账号一" || c.ItemID != item(11) || c.Name != "示例 11" || c.Start != pendDisplay {
		t.Fatalf("等待二次确认的那一件：%+v", c)
	}
	// 过了截止的另成一类：过期最久的在前，截止照写。
	if !slices.Equal(ids(a.ConfirmExpired), []string{expired, atDeadline}) || a.ConfirmExpired[0].Deadline != now-60 ||
		a.ConfirmExpired[1].Deadline != now || a.ConfirmExpired[0].State != "confirm" {
		t.Fatalf("二次确认已过期：%+v", a.ConfirmExpired)
	}
	if !slices.Equal(ids(a.Unknown), []string{conflict, plain}) {
		t.Fatalf("结果不明：%v", ids(a.Unknown))
	}
	// 可以核实未受理的时刻同页面（发出满 10 分钟）；回执冲突的没有。
	if u := a.Unknown[1]; u.ReleaseAt != now-700+600 || u.Deadline != 0 || u.Conflict {
		t.Fatalf("结果不明：%+v", u)
	}
	if u := a.Unknown[0]; u.ReleaseAt != 0 || !u.Conflict || u.RemoteID != "r-2" {
		t.Fatalf("回执冲突：%+v", u)
	}
	if len(a.Retry) != 0 || len(a.ToModify) != 0 {
		t.Fatalf("别的类：%+v %+v", a.Retry, a.ToModify)
	}
}

// 可重试的未提交和排期页面 Schedule 返回的 retryable 一一对上（同一个条件）。
func TestPendingAttentionRetryMatchesSchedule(t *testing.T) {
	f := newPendFixture(t)
	now := pendNow.Unix()
	failed := func(account int64, component int, set ...string) string {
		return f.op(account, component, "failed", now+3600, now-300, set...)
	}
	// 账号一：排期第 2 版。
	ok := failed(1, 11)
	dev := f.developer(ok)
	f.schedule(1, 2, dev)
	f.slot(1, 2, 1, dev, ok, now+1800)
	// 同一开发者另两个时段：一个时段已经结束，一个已经发出过（有 sent_at），都不能重试。
	ended := failed(1, 12)
	f.exec(`UPDATE promotion_applications SET developer=? WHERE id=?`, dev, ended)
	f.slot(1, 2, 2, dev, ended, now-60)
	sent := failed(1, 13, "attempt=1", "sent_at="+fmt.Sprint(now-400))
	f.exec(`UPDATE promotion_applications SET developer=? WHERE id=?`, dev, sent)
	f.slot(1, 2, 3, dev, sent, now+3600)
	// 账号二：排期后来改过（时段还是第 1 版），不能重试。
	stale := failed(2, 15)
	dev2 := f.developer(stale)
	f.schedule(2, 2, dev2)
	f.slot(2, 1, 1, dev2, stale, now+1800)
	// 停用的账号三：条件都满足也不算。
	off := failed(3, 17)
	dev3 := f.developer(off)
	f.schedule(3, 1, dev3)
	f.slot(3, 1, 1, dev3, off, now+1800)

	a, err := PendingAttention(context.Background(), f.conn, pendNow)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(a.Retry), []string{ok}) || a.Retry[0].Deadline != now+1800 || a.Retry[0].AccountLabel != "账号一" {
		t.Fatalf("可重试的未提交：%+v", a.Retry)
	}
	s := NewSender(&Store{DB: f.conn, Now: func() time.Time { return pendNow }, Audit: noAudit}, nil)
	t.Cleanup(s.Close)
	for _, account := range []int64{1, 2} {
		v, err := s.Schedule(context.Background(), account)
		if err != nil {
			t.Fatal(err)
		}
		var page []string
		for _, sl := range v.Slots {
			if sl.Retryable {
				page = append(page, sl.OperationID)
			}
		}
		var mine []string
		for _, w := range a.Retry {
			if w.AccountID == account {
				mine = append(mine, w.ID)
			}
		}
		if !slices.Equal(page, mine) {
			t.Fatalf("账号 %d：排期页面能重试的 %v，待处理的 %v", account, page, mine)
		}
	}
}

func noAudit(context.Context, db.Querier, string, string, any) error { return nil }

// 网易待更正：推广位页面完整读到时整批记进库（这次已经没有的删掉），待处理读库；停用的账号不算。存之前把网易给的整理一下：
// 不是数字的作品 ID 存空串，作品名最多 200 个字，没有编号、平台不认识的不存。
func TestCorrectionsAreStored(t *testing.T) {
	f := newPendFixture(t)
	store := &Store{DB: f.conn, Now: func() time.Time { return pendNow }}
	ctx := context.Background()
	note := func(account int64, records ...netease.PromotionApplication) {
		t.Helper()
		if err := store.NoteCorrections(ctx, account, records); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("长", 250)
	note(1,
		netease.PromotionApplication{ID: "a-2", Platform: netease.PlatformPE, ItemID: item(11), Name: "示例 11", Start: pendDisplay, Applied: 200, Status: StatusToModify},
		netease.PromotionApplication{ID: "a-1", Platform: netease.PlatformPC, ItemID: "5600000000000000099", Name: long, Start: pendDisplay, Applied: 100, Status: StatusToModify},
		netease.PromotionApplication{ID: "a-3", Platform: netease.PlatformPE, ItemID: item(12), Start: pendDisplay, Applied: 50, Status: "reviewing"},
		netease.PromotionApplication{ID: "a-4", Platform: netease.PlatformPE, ItemID: "x-1", Name: "怪编号", Applied: 300, Status: StatusToModify},
		netease.PromotionApplication{ID: "", Platform: netease.PlatformPE, Applied: 10, Status: StatusToModify},
		netease.PromotionApplication{ID: "a-5", Platform: "web", Applied: 10, Status: StatusToModify},
	)
	note(3, netease.PromotionApplication{ID: "x", Platform: netease.PlatformPE, Status: StatusToModify}) // 停用的账号
	if n := count(t, f.conn, `SELECT COUNT(*) FROM promotion_corrections`); n != 4 {
		t.Fatalf("存了 %d 条", n)
	}
	a, err := PendingAttention(ctx, f.conn, pendNow)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range a.ToModify {
		got = append(got, fmt.Sprintf("%d %s %s %s %q %d %d %d", r.AccountID, r.AccountLabel, r.ID, r.Platform, r.ItemID, r.ComponentID,
			len([]rune(r.Name)), r.Applied))
		if r.Status != StatusToModify || r.Start != pendDisplay && r.ID != "a-4" {
			t.Fatalf("%+v", r)
		}
	}
	want := []string{`1 账号一 a-1 pc "5600000000000000099" 0 200 100`, `1 账号一 a-2 pe "` + item(11) + `" 11 5 200`, `1 账号一 a-4 pe "" 0 3 300`}
	if !slices.Equal(got, want) {
		t.Fatalf("待更正：\n%v\n要\n%v", got, want)
	}
	// 再读一次：a-2 已经改好了（不再是待更正），a-1 还在：只剩 a-1。
	note(1, netease.PromotionApplication{ID: "a-2", Platform: netease.PlatformPE, Status: "reviewing"},
		netease.PromotionApplication{ID: "a-1", Platform: netease.PlatformPC, ItemID: "5600000000000000099", Name: "电脑版", Applied: 100, Status: StatusToModify})
	if a, err = PendingAttention(ctx, f.conn, pendNow); err != nil || len(a.ToModify) != 1 || a.ToModify[0].ID != "a-1" || a.ToModify[0].Name != "电脑版" {
		t.Fatalf("再读之后：%+v %v", a.ToModify, err)
	}
	note(1)
	if a, err = PendingAttention(ctx, f.conn, pendNow); err != nil || len(a.ToModify) != 0 {
		t.Fatalf("清掉之后：%+v %v", a.ToModify, err)
	}
	if n := count(t, f.conn, `SELECT COUNT(*) FROM promotion_corrections WHERE account_id=3`); n != 1 {
		t.Fatal("别的账号记的不动")
	}
}

func count(t *testing.T, conn *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
