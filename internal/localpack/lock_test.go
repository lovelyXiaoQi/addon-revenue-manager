package localpack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/client"
)

// 评审复查（5a36436 + cc5491c）剩下的几条低和偶发失败 TestTwoProcessesOneTask 的原因：锁、取消的标记、两个不会自己停下的循环。

func lockEngine(t *testing.T, dir string) *Engine {
	c, _ := client.New("http://127.0.0.1:1", "arris_pat_x", nil)
	return &Engine{Client: c, TaskDir: dir}
}

func fakeTask(sub int64) *Task { return &Task{ID: newTaskID(), SubmissionID: sub} }

// 两个进程（共用任务目录的两个 Engine）同时拿同一份提交的锁：每一轮只有一个拿到，另一个被告知是哪个任务在跑。原来锁是"O_EXCL
// 建空文件再写内容"，另一个进程恰好读到空的锁就当成坏了删掉、自己也建一把（TestTwoProcessesOneTask 偶发失败的原因）。
func TestLockOnlyOneHolder(t *testing.T) {
	dir := t.TempDir()
	e1, e2 := lockEngine(t, dir), lockEngine(t, dir)
	for round := range 300 {
		t1, t2 := fakeTask(9), fakeTask(9)
		var wg sync.WaitGroup
		var got atomic.Int32
		handles := make([]*runHandle, 2)
		errs := make([]error, 2)
		for i, pair := range []struct {
			e *Engine
			t *Task
		}{{e1, t1}, {e2, t2}} {
			wg.Go(func() {
				h, err := pair.e.acquire(pair.t)
				handles[i], errs[i] = h, err
				if err == nil {
					got.Add(1)
				}
			})
		}
		wg.Wait()
		if got.Load() != 1 {
			t.Fatalf("第 %d 轮：%d 个拿到了锁（%v）", round, got.Load(), errs)
		}
		for i, h := range handles {
			if h != nil {
				[]*Engine{e1, e2}[i].release([]*Task{t1, t2}[i], h)
				continue
			}
			var busy *BusyError
			if !errors.As(errs[i], &busy) || busy.TaskID != []*Task{t1, t2}[1-i].ID {
				t.Fatalf("第 %d 轮：没拿到的应被告知正在跑的任务：%v", round, errs[i])
			}
		}
		if _, ok := e1.ActiveTask(9); ok {
			t.Fatalf("第 %d 轮：放了锁还在", round)
		}
	}
}

// 锁文件刚建、内容还没写进去（读不懂、很新）：当成有人正在写，等它写好；写好了就是它在跑。读不懂而且早就建了的才收回。
func TestLockBeingWrittenIsNotReclaimed(t *testing.T) {
	dir := t.TempDir()
	e := lockEngine(t, dir)
	p := e.lockPath(dir, 3)
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	holder := fakeTask(3)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.WriteFile(p, []byte(`{"task":"`+holder.ID+`","pid":1,"started":1,"nonce":"n"}`), 0o600)
	}()
	var busy *BusyError
	if _, err := e.acquire(fakeTask(3)); !errors.As(err, &busy) || busy.TaskID != holder.ID {
		t.Fatalf("刚建的锁不该收回：%v", err)
	}
	if id, ok := e.ActiveTask(3); !ok || id != holder.ID {
		t.Fatalf("%s %v", id, ok)
	}
	// 读不懂、早就建了：收回。
	_ = os.WriteFile(p, []byte("坏了"), 0o600)
	old := time.Now().Add(-lockWriting - time.Second)
	_ = os.Chtimes(p, old, old)
	mine := fakeTask(3)
	h, err := e.acquire(mine)
	if err != nil {
		t.Fatalf("坏了的旧锁应收回：%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "sub-3.lock.*")); len(left) != 0 {
		t.Fatalf("收回、建锁不该留下别的文件：%v", left)
	}
	e.release(mine, h)
}

// 锁文件的修改时间在将来（时钟往回调过、持有者早就不在了）：晚了 lockStale 以上也当成没人持着，收回。
func TestLockFromTheFutureIsReclaimed(t *testing.T) {
	dir := t.TempDir()
	e := lockEngine(t, dir)
	p := e.lockPath(dir, 4)
	gone := fakeTask(4)
	_ = os.WriteFile(p, []byte(`{"task":"`+gone.ID+`","pid":1,"started":1,"nonce":"n"}`), 0o600)
	future := time.Now().Add(3 * time.Hour)
	_ = os.Chtimes(p, future, future)
	if _, ok := e.ActiveTask(4); ok {
		t.Fatal("修改时间在三小时后的锁不该算在跑")
	}
	mine := fakeTask(4)
	h, err := e.acquire(mine)
	if err != nil {
		t.Fatal(err)
	}
	e.release(mine, h)
	// 晚一点点（心跳写的时间和这里的时钟差几秒）不算。
	_ = os.WriteFile(p, []byte(`{"task":"`+gone.ID+`","pid":1,"started":1,"nonce":"n"}`), 0o600)
	soon := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(p, soon, soon)
	if id, ok := e.ActiveTask(4); !ok || id != gone.ID {
		t.Fatal("修改时间稍晚的锁还算在跑")
	}
}

// 收回时核对挪走的就是看到的那一把：挪走之前别人已经收回并建了新锁（内容不同），把新锁挂回去，不删别人的。
func TestReclaimPutsBackSomeoneElsesLock(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub-5.lock")
	fresh := []byte(`{"task":"t0123456789abcdef","pid":2,"started":2,"nonce":"new"}`)
	_ = os.WriteFile(p, fresh, 0o600)
	reclaimLock(p, []byte(`{"task":"t0123456789abcdef","pid":1,"started":1,"nonce":"old"}`))
	if got, err := os.ReadFile(p); err != nil || string(got) != string(fresh) {
		t.Fatalf("别人的新锁应挂回去：%q %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "sub-5.lock.*")); len(left) != 0 {
		t.Fatalf("%v", left)
	}
	reclaimLock(p, fresh)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("看到的那一把应删掉：%v", err)
	}
}

// 取消的标记：另一个进程"读到还没取消 → 改名盖掉任务文件"的中间被取消，它盖上去的"在跑"不作数；之后它再存就 ErrCancelled。
func TestCancelMarkWinsOverStaleWrite(t *testing.T) {
	dir := t.TempDir()
	e := lockEngine(t, dir)
	task := &Task{ID: newTaskID(), SubmissionID: 6, State: TaskRunning, Skipped: []Skipped{}}
	if err := e.save(task); err != nil {
		t.Fatal(err)
	}
	cancelled := *task
	cancelled.State = TaskCancelled
	if err := e.save(&cancelled); err != nil {
		t.Fatal(err)
	}
	// 模拟另一个进程盖上来的旧状态。
	raw, _ := os.ReadFile(filepath.Join(dir, task.ID+".json"))
	_ = os.WriteFile(filepath.Join(dir, task.ID+".json"), []byte(strings.Replace(string(raw), `"cancelled"`, `"running"`, 1)), 0o600)
	if got, err := e.Load(task.ID); err != nil || got.State != TaskCancelled {
		t.Fatalf("有取消的标记就是已取消：%+v %v", got, err)
	}
	if err := e.save(task); err != ErrCancelled {
		t.Fatalf("取消之后再存别的：%v", err)
	}
	if _, err := e.Run(context.Background(), task.ID); err != ErrCancelled {
		t.Fatalf("已取消的还能续传：%v", err)
	}
}

// 平台一直说忙：按它说的等，不算失败；等之前存一下任务文件（短状态写着在等、推锁的心跳）。忙过去了照常传完。
func TestBusyWaitKeepsHeartbeat(t *testing.T) {
	p := newFakePlat(t, 128<<10)
	p.fault = func(kind string, n int) string {
		if kind == "put" && n <= 5 {
			return "busy"
		}
		return ""
	}
	e, task, data := slowTask(t, p, 200<<10, nil)
	var notes []string
	var beats []time.Time
	e.Sleep = func(ctx context.Context, _ time.Duration) error {
		st, err := e.Load(task.ID)
		if err == nil {
			notes = append(notes, st.Note)
		}
		if fi, err := os.Stat(e.lockPath(e.TaskDir, 1)); err == nil {
			beats = append(beats, fi.ModTime())
		}
		return ctx.Err()
	}
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone {
		t.Fatalf("%+v %v", done, err)
	}
	if _, _, _, got := p.stats(); string(got) != string(data) {
		t.Fatal("收到的不对")
	}
	if len(notes) != 5 || notes[0] != "平台正忙，1 秒后接着传" || len(beats) != 5 {
		t.Fatalf("等的时候：%q %v", notes, beats)
	}
}

// 平台一直说偏移不对、问进度时收到的又没变：不来回空打，算没有进展、走退避，连续 8 次停下（paused，可续传），报错是平台的原话。
func TestOffsetLoopStops(t *testing.T) {
	p := newFakePlat(t, 128<<10)
	p.fault = func(kind string, n int) string {
		if kind == "put" {
			return "offset"
		}
		return ""
	}
	e, task, _ := slowTask(t, p, 200<<10, nil)
	var waits []time.Duration
	e.Sleep = func(ctx context.Context, d time.Duration) error { waits = append(waits, d); return ctx.Err() }
	got, err := e.Run(context.Background(), task.ID)
	var stall *StallError
	if !errors.As(err, &stall) || stall.Slow || got.State != TaskPaused || !strings.Contains(err.Error(), "upload_offset") ||
		!strings.HasSuffix(err.Error(), "在 0 B 处连续 8 次没有进展，已暂停") {
		t.Fatalf("%+v %v", got, err)
	}
	if puts, _, _, _ := p.stats(); puts != maxStuck {
		t.Fatalf("试了 %d 次", puts)
	}
	if len(waits) != maxStuck-1 || waits[0] != time.Second || waits[4] != 16*time.Second {
		t.Fatalf("退避：%v", waits)
	}
}
