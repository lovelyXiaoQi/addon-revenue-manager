package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db"
)

// auditCall 是审计回调收到的一次调用；detail 已转成 JSON（键按字母序）。
type auditCall struct {
	action, target, detail string
}

// auditRecorder 当作审计回调：记下每次调用，确认是在事务里调用的，可以让它返回错误（模拟写审计失败），
// 还可以在回调里通过同一个事务查数据（确认修改已经写进了这个事务）。
type auditRecorder struct {
	t     *testing.T
	calls []auditCall
	fail  error
	query func(q db.Querier) // 在回调里运行
}

func (r *auditRecorder) hook(ctx context.Context, q db.Querier, action, target string, detail any) error {
	r.t.Helper()
	if _, ok := q.(*sql.Tx); !ok {
		r.t.Errorf("%s：审计回调应在修改的事务里调用，拿到的是 %T", action, q)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		r.t.Fatal(err)
	}
	r.calls = append(r.calls, auditCall{action, target, string(raw)})
	if r.query != nil {
		r.query(q)
	}
	return r.fail
}

// take 取出并清空已记下的调用。
func (r *auditRecorder) take() []auditCall {
	calls := r.calls
	r.calls = nil
	return calls
}

// want 断言恰好调用了一次，动作、对象、详情都对。
func (r *auditRecorder) want(action, target, detail string) {
	r.t.Helper()
	calls := r.take()
	if len(calls) != 1 || calls[0] != (auditCall{action, target, detail}) {
		r.t.Fatalf("审计调用 = %+v，want 一次 {%s %s %s}", calls, action, target, detail)
	}
}

// wantNone 断言没有调用。
func (r *auditRecorder) wantNone(what string) {
	r.t.Helper()
	if calls := r.take(); len(calls) != 0 {
		r.t.Fatalf("%s不该记审计：%+v", what, calls)
	}
}

func withRecorder(t *testing.T, s *Store) *auditRecorder {
	rec := &auditRecorder{t: t}
	s.Audit = rec.hook
	return rec
}

var errAuditDown = errors.New("审计写不进去")

func TestMemberWritesAreAudited(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	rec := withRecorder(t, s)

	// 回调在 INSERT 之后、提交之前：同一个事务里已经看得到新成员。
	var seen int
	rec.query = func(q db.Querier) {
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM members WHERE name = '甲'`).Scan(&seen); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.CreateMember(ctx, " 甲 ", ptr(15))
	if err != nil {
		t.Fatal(err)
	}
	rec.want("members.created", "甲", `{"name":"甲","payout_cycle_days":15}`)
	if seen != 1 {
		t.Fatal("审计回调应在写入之后调用")
	}
	rec.query = nil
	if _, err := s.CreateMember(ctx, "乙", nil); err != nil {
		t.Fatal(err)
	}
	rec.want("members.created", "乙", `{"name":"乙","payout_cycle_days":null}`)

	// 只列带了的字段；target 是改名之前的名字；周期改成"不提醒"记 null。
	off := false
	if _, err := s.UpdateMember(ctx, a.ID, MemberPatch{Name: strPtr("丙"), IsActive: &off, SetCycle: true}); err != nil {
		t.Fatal(err)
	}
	rec.want("members.updated", "甲", `{"is_active":false,"name":"丙","payout_cycle_days":null}`)
	if _, err := s.UpdateMember(ctx, a.ID, MemberPatch{SetCycle: true, PayoutCycleDays: ptr(30)}); err != nil {
		t.Fatal(err)
	}
	rec.want("members.updated", "丙", `{"payout_cycle_days":30}`)

	// 被拒绝的修改不调用回调。
	if _, err := s.CreateMember(ctx, "乙", nil); err == nil {
		t.Fatal("重名应被拒绝")
	}
	if _, err := s.UpdateMember(ctx, a.ID, MemberPatch{Name: strPtr("乙")}); err == nil {
		t.Fatal("改成重名应被拒绝")
	}
	if _, err := s.UpdateMember(ctx, 404, MemberPatch{Name: strPtr("丁")}); err == nil {
		t.Fatal("不存在的成员")
	}
	rec.wantNone("被拒绝的修改")

	// 回调出错：整个操作失败、回滚。
	rec.fail = errAuditDown
	if _, err := s.CreateMember(ctx, "丁", nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("回调的错误应原样返回：%v", err)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM members WHERE name = '丁'`); n != 0 {
		t.Fatal("审计失败时不该留下新成员")
	}
	if _, err := s.UpdateMember(ctx, a.ID, MemberPatch{Name: strPtr("戊"), IsActive: &off}); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	if m, _ := s.GetMember(ctx, a.ID); m.Name != "丙" || *m.PayoutCycleDays != 30 {
		t.Fatalf("审计失败时成员不该被改：%+v", m)
	}
	rec.take()
}

func TestComponentSettingsAreAudited(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	m, _ := s.CreateMember(ctx, "甲", nil)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	gear := componentByItem(t, s, acct, itemGear)
	target := strconv.FormatInt(gear.ID, 10)
	rec := withRecorder(t, s)

	got, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{Notes: strPtr(" 主力 "), SetOwner: true, Owner: &m.ID})
	if err != nil {
		t.Fatal(err)
	}
	rec.want("items.updated", target, `{"notes":"主力","owner_member_id":`+strconv.FormatInt(m.ID, 10)+`}`)
	if len(got.Platforms) != 2 || got.Notes != "主力" {
		t.Fatalf("返回值不变：%+v", got)
	}
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{SetInterval: true, Interval: ptr(10)}); err != nil {
		t.Fatal(err)
	}
	rec.want("items.updated", target, `{"sync_interval_minutes":10}`)
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{SetInterval: true, SetOwner: true}); err != nil {
		t.Fatal(err)
	}
	rec.want("items.updated", target, `{"owner_member_id":null,"sync_interval_minutes":null}`)

	if err := s.SetSkipSync(ctx, gear.ID, PlatformPC, true); err != nil {
		t.Fatal(err)
	}
	rec.want("items.skip_sync_set", target, `{"platform":"pc","skip_sync":true}`)

	// 被拒绝的不调用。
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{SetInterval: true, Interval: ptr(1)}); err == nil {
		t.Fatal("间隔太短应被拒绝")
	}
	if _, err := s.UpdateComponent(ctx, 404, ComponentPatch{Notes: strPtr("x")}); err == nil {
		t.Fatal("不存在的组件")
	}
	if err := s.SetSkipSync(ctx, 404, PlatformPE, true); err == nil {
		t.Fatal("不存在的组件")
	}
	lib := ensure(t, s, acct, PlatformPE, itemLib, "核心前置库").ComponentID
	if err := s.SetSkipSync(ctx, lib, PlatformPC, true); err == nil {
		t.Fatal("没上架的平台")
	}
	rec.wantNone("被拒绝的修改")

	// 回调出错：回滚。
	rec.fail = errAuditDown
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{Notes: strPtr("改了"), SetInterval: true, Interval: ptr(60)}); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	if err := s.SetSkipSync(ctx, gear.ID, PlatformPC, false); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	rec.take()
	c := componentByItem(t, s, acct, itemGear)
	if c.Notes != "主力" || c.SyncIntervalMinutes != nil || !platformOf(t, c, PlatformPC).SkipSync {
		t.Fatalf("审计失败时组件不该被改：%+v", c)
	}
}

func TestSharesWritesAreAudited(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a, _ := s.CreateMember(ctx, "甲", nil)
	b, _ := s.CreateMember(ctx, "乙", nil)
	c := ensure(t, s, addAccount(t, conn, "账号 1"), PlatformPE, itemGear, "齿轮工坊").ComponentID
	target := strconv.FormatInt(c, 10)
	// 把 {a} {b} 换成两位成员的 ID。
	ids := strings.NewReplacer("{a}", strconv.FormatInt(a.ID, 10), "{b}", strconv.FormatInt(b.ID, 10)).Replace
	rec := withRecorder(t, s)

	first, err := s.SetShares(ctx, c, "2026-03-01", []ShareInput{{b.ID, 4000}, {a.ID, 6000}}, " 起步 ", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.want("items.ratios_set", target,
		ids(`{"effective_from":"2026-03-01","note":"起步","ratios":[{"member_id":{b},"ratio_bps":4000},{"member_id":{a},"ratio_bps":6000}]}`))
	// 同一天重设是替换：详情里标出来。
	second, err := s.SetShares(ctx, c, "2026-03-01", []ShareInput{{a.ID, 10000}}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.want("items.ratios_set", target, ids(`{"effective_from":"2026-03-01","ratios":[{"member_id":{a},"ratio_bps":10000}],"replaced":true}`))
	if history, _ := s.ShareHistory(ctx, c); len(history) != 1 || history[0].Note != "" || first.Note != "起步" {
		t.Fatalf("替换后只剩新的一组：%+v", history)
	}

	// 删除：详情留下被删的内容。
	if err := s.DeleteShareSet(ctx, c, second.ID); err != nil {
		t.Fatal(err)
	}
	rec.want("items.ratios_deleted", target,
		ids(`{"effective_from":"2026-03-01","ratios":[{"member_id":{a},"ratio_bps":10000}],"set_id":`+strconv.FormatInt(second.ID, 10)+`}`))

	// 被拒绝的不调用。
	if _, err := s.SetShares(ctx, c, "2026-06-01", []ShareInput{{a.ID, 5000}}, "", nil); err == nil {
		t.Fatal("合计不足应被拒绝")
	}
	if _, err := s.SetShares(ctx, c, "2026-6-1", []ShareInput{{a.ID, 10000}}, "", nil); err == nil {
		t.Fatal("日期格式不对应被拒绝")
	}
	if err := s.DeleteShareSet(ctx, c, second.ID); err == nil {
		t.Fatal("重复删除")
	}
	rec.wantNone("被拒绝的修改")

	// 回调出错：回滚。设置失败时同一天原有的那组还在；删除失败时那组还在。
	kept, err := s.SetShares(ctx, c, "2026-06-01", []ShareInput{{a.ID, 5000}, {b.ID, 5000}}, "年中", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.take()
	rec.fail = errAuditDown
	if _, err := s.SetShares(ctx, c, "2026-06-01", []ShareInput{{b.ID, 10000}}, "", nil); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	if err := s.DeleteShareSet(ctx, c, kept.ID); !errors.Is(err, errAuditDown) {
		t.Fatalf("%v", err)
	}
	rec.take()
	set, err := s.SharesOn(ctx, s.DB, c, bjtime.MustParse("2026-06-01"))
	if err != nil || set == nil || set.ID != kept.ID || len(set.Entries) != 2 || set.Note != "年中" {
		t.Fatalf("审计失败时比例不该被改：%+v, %v", set, err)
	}
}

// 系统自己做的事（镜像作品列表、确保组件存在）不记审计；只读的方法也不调用回调。
func TestSystemWritesAndReadsAreNotAudited(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	rec := withRecorder(t, s)
	rec.fail = errAuditDown // 万一被调用了，镜像就会失败

	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊 2"})
	ensure(t, s, acct, PlatformPC, itemKitchen, "田园厨房")
	if _, err := s.ListComponents(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VisibleComponentIDs(ctx, 1, nil, "2026-12-07"); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("镜像和查询")
}

// 提交的和现在的完全一样（或者什么都没带）：照常返回，不写（不改 updated_at）、不记审计；校验照常做。
// 带了的字段里只要有一个变了，就照旧记这次提交了的全部字段。
func TestNoOpUpdatesAreNotAudited(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	m, _ := s.CreateMember(ctx, "甲", ptr(15))
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	gear := componentByItem(t, s, acct, itemGear)
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{Notes: strPtr("主力"), SetOwner: true, Owner: &m.ID,
		SetInterval: true, Interval: ptr(10)}); err != nil {
		t.Fatal(err)
	}
	rec := withRecorder(t, s)
	updatedAt := func(table string, id int64) int64 {
		return int64(count(t, conn, `SELECT updated_at FROM `+table+` WHERE id = ?`, id))
	}
	memberAt, componentAt := updatedAt("members", m.ID), updatedAt("components", gear.ID)
	s.Now = func() time.Time { return time.Unix(1_900_000_000, 0) }

	on := true
	got, err := s.UpdateMember(ctx, m.ID, MemberPatch{Name: strPtr(" 甲 "), IsActive: &on, SetCycle: true, PayoutCycleDays: ptr(15)})
	if err != nil || got.Name != "甲" || !got.IsActive || *got.PayoutCycleDays != 15 {
		t.Fatalf("没变的修改照常返回：%+v %v", got, err)
	}
	if _, err := s.UpdateMember(ctx, m.ID, MemberPatch{}); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("没变的成员修改")
	c, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{Notes: strPtr(" 主力 "), SetOwner: true, Owner: &m.ID,
		SetInterval: true, Interval: ptr(10)})
	if err != nil || c.Notes != "主力" || *c.OwnerMemberID != m.ID || *c.SyncIntervalMinutes != 10 || len(c.Platforms) != 1 {
		t.Fatalf("没变的组件修改照常返回：%+v %v", c, err)
	}
	if err := s.SetSkipSync(ctx, gear.ID, PlatformPE, false); err != nil {
		t.Fatal(err)
	}
	rec.wantNone("没变的组件修改、跳过拉取")
	if updatedAt("members", m.ID) != memberAt || updatedAt("components", gear.ID) != componentAt {
		t.Fatal("没变的修改不该写")
	}

	// 校验照常：没变也先查参数；不存在的、没上架的照样报错。
	if _, err := s.UpdateMember(ctx, m.ID, MemberPatch{SetCycle: true, PayoutCycleDays: ptr(0)}); err == nil {
		t.Fatal("周期不对应被拒绝")
	}
	if err := s.SetSkipSync(ctx, 404, PlatformPE, false); err == nil {
		t.Fatal("不存在的组件")
	}
	if err := s.SetSkipSync(ctx, gear.ID, PlatformPC, false); err == nil {
		t.Fatal("没上架的平台")
	}
	rec.wantNone("被拒绝的修改")

	// 有一个变了：照旧记提交了的全部字段。
	if _, err := s.UpdateMember(ctx, m.ID, MemberPatch{Name: strPtr("甲"), SetCycle: true, PayoutCycleDays: ptr(20)}); err != nil {
		t.Fatal(err)
	}
	rec.want("members.updated", "甲", `{"name":"甲","payout_cycle_days":20}`)
	if _, err := s.UpdateComponent(ctx, gear.ID, ComponentPatch{Notes: strPtr("主力"), SetInterval: true}); err != nil {
		t.Fatal(err)
	}
	rec.want("items.updated", strconv.FormatInt(gear.ID, 10), `{"notes":"主力","sync_interval_minutes":null}`)
	if err := s.SetSkipSync(ctx, gear.ID, PlatformPE, true); err != nil {
		t.Fatal(err)
	}
	rec.want("items.skip_sync_set", strconv.FormatInt(gear.ID, 10), `{"platform":"pe","skip_sync":true}`)
}
