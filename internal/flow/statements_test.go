package flow

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeStatements 借 fakeFormConfigs 的记录：问了谁、读了谁、谁失败、谁卡住。
type fakeStatements struct{ fakeFormConfigs }

func (f *fakeStatements) StatementsDue(ctx context.Context, id int64, now time.Time) (bool, error) {
	return f.FormConfigDue(ctx, id, now)
}

func (f *fakeStatements) RefreshStatements(ctx context.Context, id int64) error {
	return f.RefreshFormConfig(ctx, id)
}

// 定时任务每一轮顺带读到期的结算单（在表单配置之后）：只看启用中、会话正常的账号；正忙的跳过、下一轮再来；读失败记一行 WARN，
// 不写拉取记录；卡住的到单独的期限就放下，这一轮接着读别的账号；拉取计划关掉时不读。
func TestRunDueReadsDueStatements(t *testing.T) {
	fx := newFixture(t)
	ok := fx.account("账号 1", "ok")
	expired := fx.account("账号 2", "expired")
	busy := fx.account("账号 3", "ok")
	failing := fx.account("账号 4", "ok")
	stuck := fx.account("账号 5", "ok")
	var logs bytes.Buffer
	fx.syncer.Log = slog.New(slog.NewTextHandler(&logs, nil))
	fs := &fakeStatements{fakeFormConfigs{due: map[int64]bool{ok: true, expired: true, busy: true, failing: true, stuck: true},
		fail: map[int64]error{failing: errors.New("网易开发者平台请求失败（HTTP 502）")}, hang: map[int64]bool{stuck: true},
		ended: map[int64]error{}}}
	fx.syncer.Statements = fs
	fx.syncer.StatementsTimeout = 50 * time.Millisecond

	g := fx.syncer.gate(busy)
	if !g.tryLock() {
		t.Fatal("占不住账号 3")
	}
	start := time.Now()
	fx.runDue()
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("这一轮被拖住了：%v", elapsed)
	}
	asked, read := fs.take()
	if !slices.Equal(asked, []int64{ok, busy, failing, stuck}) || !slices.Equal(read, []int64{ok, failing, stuck}) {
		t.Fatalf("问了 %v，读了 %v", asked, read)
	}
	if err := fs.ended[stuck]; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("卡住的那个应到期放下：%v", err)
	}
	out := logs.String()
	if strings.Count(out, "读取结算单失败") != 2 || !strings.Contains(out, "HTTP 502") {
		t.Fatalf("日志：%s", out)
	}
	if n := len(fx.runsOf("listings", failing)); n != 1 {
		t.Fatalf("读结算单不写拉取记录，作品列表照常刷新：%d", n)
	}

	g.unlock()
	fs.due = map[int64]bool{busy: true}
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if _, read = fs.take(); !slices.Equal(read, []int64{busy}) {
		t.Fatalf("下一轮：%v", read)
	}

	st := DefaultSettings()
	st.Enabled = false
	if err := fx.store.SaveSettings(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	fs.due = map[int64]bool{ok: true}
	fx.runDue()
	if asked, read = fs.take(); len(asked) != 0 || len(read) != 0 {
		t.Fatalf("关掉以后：%v %v", asked, read)
	}
	if DefaultStatementsTimeout != 30*time.Second || (&Syncer{}).statementsTimeout() != DefaultStatementsTimeout {
		t.Fatal("默认 30 秒")
	}
}
