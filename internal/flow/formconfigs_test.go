package flow

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeFormConfigs 记下定时任务问了谁、读了谁；due 决定要不要读，fail 里的账号读失败，hang 里的账号卡住直到 ctx 结束
// （ctx 结束的原因记在 ended 里）。
type fakeFormConfigs struct {
	mu    sync.Mutex
	asked []int64
	read  []int64
	due   map[int64]bool
	fail  map[int64]error
	hang  map[int64]bool
	ended map[int64]error
}

func (f *fakeFormConfigs) FormConfigDue(_ context.Context, id int64, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, id)
	return f.due[id], nil
}

func (f *fakeFormConfigs) RefreshFormConfig(ctx context.Context, id int64) error {
	f.mu.Lock()
	f.read = append(f.read, id)
	hang := f.hang[id]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		f.mu.Lock()
		f.ended[id] = ctx.Err()
		f.mu.Unlock()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fail[id]
}

func (f *fakeFormConfigs) take() (asked, read []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked, read = f.asked, f.read
	f.asked, f.read = nil, nil
	return asked, read
}

// 定时任务每一轮顺带读到期的表单配置：只看启用中、会话正常的账号；正忙的账号跳过、下一轮再来；读失败记一行 WARN，
// 不写拉取记录、不影响别的账号和这一轮的流水；拉取计划关掉时不读。
func TestRunDueReadsDueFormConfigs(t *testing.T) {
	fx := newFixture(t)
	ok := fx.account("账号 1", "ok")
	expired := fx.account("账号 2", "expired")
	inactive := fx.account("账号 3", "ok")
	busy := fx.account("账号 4", "ok")
	failing := fx.account("账号 5", "ok")
	notDue := fx.account("账号 6", "ok")
	if _, err := fx.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, inactive); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	fx.syncer.Log = slog.New(slog.NewTextHandler(&logs, nil))
	fc := &fakeFormConfigs{due: map[int64]bool{ok: true, expired: true, inactive: true, busy: true, failing: true},
		fail: map[int64]error{failing: errors.New("网易开发者平台请求失败（HTTP 502）")}}
	fx.syncer.FormConfigs = fc

	g := fx.syncer.gate(busy)
	if !g.tryLock() {
		t.Fatal("占不住账号 4")
	}
	fx.runDue()
	asked, read := fc.take()
	if !slices.Equal(asked, []int64{ok, busy, failing, notDue}) || !slices.Equal(read, []int64{ok, failing}) {
		t.Fatalf("问了 %v，读了 %v", asked, read)
	}
	out := logs.String()
	if strings.Count(out, "读取表单配置失败") != 1 || !strings.Contains(out, "level=WARN") || !strings.Contains(out, "HTTP 502") {
		t.Fatalf("日志：%s", out)
	}
	if n := len(fx.runsOf("listings", failing)); n != 1 {
		t.Fatalf("读表单配置不写拉取记录，作品列表照常刷新：%d", n)
	}

	// 正忙的那个放开以后，下一轮读它。
	g.unlock()
	fc.due = map[int64]bool{busy: true}
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if _, read = fc.take(); !slices.Equal(read, []int64{busy}) {
		t.Fatalf("下一轮：%v", read)
	}

	// 拉取计划关掉：不读。
	st := DefaultSettings()
	st.Enabled = false
	if err := fx.store.SaveSettings(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	fc.due = map[int64]bool{ok: true}
	fx.runDue()
	if asked, read = fc.take(); len(asked) != 0 || len(read) != 0 {
		t.Fatalf("关掉以后：%v %v", asked, read)
	}
}

// 提示（复查）：读一个账号的表单配置有单独的期限（FormConfigTimeout）。网易卡住的那个到期就放下（记一行 WARN），这一轮接着
// 读别的账号、拉流水，不被拖住。
func TestFormConfigReadHasTimeout(t *testing.T) {
	fx := newFixture(t)
	stuck := fx.account("账号 1", "ok")
	fine := fx.account("账号 2", "ok")
	var logs bytes.Buffer
	fx.syncer.Log = slog.New(slog.NewTextHandler(&logs, nil))
	fc := &fakeFormConfigs{due: map[int64]bool{stuck: true, fine: true}, hang: map[int64]bool{stuck: true}, ended: map[int64]error{}}
	fx.syncer.FormConfigs = fc
	fx.syncer.FormConfigTimeout = 50 * time.Millisecond
	start := time.Now()
	fx.runDue()
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("这一轮被拖住了：%v", elapsed)
	}
	if _, read := fc.take(); !slices.Equal(read, []int64{stuck, fine}) {
		t.Fatalf("读了 %v", read)
	}
	if err := fc.ended[stuck]; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("卡住的那个应到期放下：%v", err)
	}
	if !strings.Contains(logs.String(), "读取表单配置失败") {
		t.Fatalf("日志：%s", logs.String())
	}
	if n := len(fx.runsOf("listings", fine)); n != 1 {
		t.Fatalf("作品列表照常刷新：%d", n)
	}
	if DefaultFormConfigTimeout != 15*time.Second || (&Syncer{}).formConfigTimeout() != DefaultFormConfigTimeout {
		t.Fatal("默认 15 秒")
	}
}
