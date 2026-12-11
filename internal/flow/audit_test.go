package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
)

// auditRecorder 当作审计回调：记下每次调用（详情转成 JSON），确认是在事务里调用的，可以让它返回错误。
type auditRecorder struct {
	t     *testing.T
	calls []string // "动作|对象|详情"
	fail  error
}

func (r *auditRecorder) hook(_ context.Context, q db.Querier, action, target string, detail any) error {
	r.t.Helper()
	if _, ok := q.(*sql.Tx); !ok {
		r.t.Errorf("%s：审计回调应在修改的事务里调用，拿到的是 %T", action, q)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		r.t.Fatal(err)
	}
	r.calls = append(r.calls, action+"|"+target+"|"+string(raw))
	return r.fail
}

func (r *auditRecorder) take() []string {
	calls := r.calls
	r.calls = nil
	return calls
}

func TestSaveSettingsIsAudited(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	fx.store.Audit = rec.hook

	// 详情只列改了的字段（和原来的值比；从没保存过时和默认值比）。
	custom := DefaultSettings()
	custom.DefaultIntervalMinutes, custom.BackfillDays, custom.Enabled = 10, 40, false
	if err := fx.store.SaveSettings(ctx, custom, nil); err != nil {
		t.Fatal(err)
	}
	if calls := rec.take(); len(calls) != 1 || calls[0] != `sync.settings_updated||{"backfill_days":40,"default_interval_minutes":10,"enabled":false}` {
		t.Fatalf("审计调用：%v", calls)
	}
	next := custom
	next.BackfillHour, next.ListingsRefreshMinutes = 5, 120
	if err := fx.store.SaveSettings(ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	if calls := rec.take(); len(calls) != 1 || calls[0] != `sync.settings_updated||{"backfill_hour":5,"listings_refresh_minutes":120}` {
		t.Fatalf("审计调用：%v", calls)
	}
	// 原样再存一次：什么都没变，不写、不记审计（"谁、什么时候改的"也不动）。
	var updatedAt int64
	if err := fx.conn.QueryRow(`SELECT updated_at FROM settings WHERE key = 'sync'`).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	fx.now = fx.now.Add(time.Hour)
	if err := fx.store.SaveSettings(ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	if calls := rec.take(); len(calls) != 0 {
		t.Fatalf("没变的保存不该记审计：%v", calls)
	}
	var after int64
	if err := fx.conn.QueryRow(`SELECT updated_at FROM settings WHERE key = 'sync'`).Scan(&after); err != nil || after != updatedAt {
		t.Fatalf("没变的保存不该写：%d → %d（%v）", updatedAt, after, err)
	}

	// 被拒绝的不调用。
	bad := next
	bad.DefaultIntervalMinutes = 1
	if err := fx.store.SaveSettings(ctx, bad, nil); err == nil {
		t.Fatal("间隔太短应被拒绝")
	}
	if calls := rec.take(); len(calls) != 0 {
		t.Fatalf("被拒绝的保存不该记审计：%v", calls)
	}

	// 回调出错：设置不变。
	rec.fail = errors.New("审计写不进去")
	changed := next
	changed.DefaultIntervalMinutes = 60
	if err := fx.store.SaveSettings(ctx, changed, nil); !errors.Is(err, rec.fail) {
		t.Fatalf("回调的错误应原样返回：%v", err)
	}
	if got, _ := fx.store.LoadSettings(ctx); got != next {
		t.Fatalf("审计失败时设置不该被改：%+v", got)
	}

	// 没有回调时照常工作。
	fx.store.Audit = nil
	if err := fx.store.SaveSettings(ctx, changed, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := fx.store.LoadSettings(ctx); got != changed {
		t.Fatalf("%+v", got)
	}
}

// 系统自己做的事（定时拉取写入流水、拉取状态、运行记录、回补日期、刷新作品列表、手动拉取）不调用回调。
func TestSyncingIsNotAudited(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t, fail: errors.New("不该被调用")}
	fx.store.Audit = rec.hook
	fx.cat.Audit = func(context.Context, db.Querier, string, string, any) error {
		t.Error("镜像作品列表不该记审计")
		return nil
	}
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "100")
	fx.source.data[fmt.Sprintf("%d/pe/100", acct)] = map[bjtime.Day]Totals{"2026-12-06": {OrderCount: 1, GrossDiamonds: 300, NetDiamonds: 300}}

	fx.now = bj("2026-12-07", 5, 0) // 过了回补时间：这一轮还会写回补日期
	if sum := fx.runDue(); sum.Succeeded != 1 {
		t.Fatalf("%+v", sum)
	}
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{l}}, "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.syncer.RefreshListings(ctx, acct, nil); err != nil {
		t.Fatal(err)
	}
	if err := fx.store.MakeDue(ctx, []int64{l}); err != nil {
		t.Fatal(err)
	}
	if calls := rec.take(); len(calls) != 0 {
		t.Fatalf("拉取不该记审计：%v", calls)
	}
	if _, err := fx.cat.MirrorListings(ctx, acct, catalog.PlatformPC, nil); err != nil {
		t.Fatal(err)
	}
}
