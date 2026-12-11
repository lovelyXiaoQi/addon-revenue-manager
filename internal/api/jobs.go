package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"arris/internal/bjtime"
	"arris/internal/flow"
	"arris/internal/guard"
)

// defaultSyncWait 是"立即拉取一个组件""刷新作品列表"最多等多久再回答。要比 cmd/arris 给 HTTP 响应的写超时
// （2 分钟）短，不然等到了也写不出去。
const defaultSyncWait = 90 * time.Second

// 结束了的任务在内存里留多久、最多留几个（先到哪个算哪个）。只在内存里：服务重启后就查不到了，拉取记录
// （sync_runs，带着任务编号）和审计还在。
const (
	jobRetention    = 24 * time.Hour
	maxFinishedJobs = 200
)

// jobs 是这一层在请求之外跑的拉取任务（立即拉取、刷新作品列表）：
//
//   - 立即拉取一批（全部、某个网易账号、某个结算期）可能要跑几分钟（每个账号的网易请求串行、限速）：
//     接口发起后立刻回答，任务在后台跑，进度看拉取状态和拉取记录；
//   - 立即拉取一个组件、刷新一个账号的作品列表通常几秒，接口等它跑完再回答。但调度器每个账号同一时间只跑一批，
//     这个账号手上正有别的拉取时要排在后面等，可能等上几分钟——所以它们也在这里跑，接口最多等 syncWait，
//     到时候还没完就先回答"已转到后台"。
//
// 每个任务有一个编号（16 位十六进制，随机生成，重启后不会和以前的撞上）。任务跑的时候编号放在 ctx 里
// （flow.WithJob），调度器写的拉取记录都记着它。任务结束后结果摘要在内存里留 jobRetention、最多 maxFinishedJobs 个，
// 按编号可以查（GET /api/sync/jobs/{job_id}）。
//
// 任务的生命周期跟着服务，不跟着发起它的请求：请求断了，任务照样跑完，拉取记录和审计都完整；Close 时取消
// 全部任务并等它们结束。同一个范围（key）同一时间只有一个任务，再发起时回答 409 sync_running，不叠着跑。
type jobs struct {
	ctx    context.Context
	cancel context.CancelFunc
	log    *slog.Logger
	now    func() time.Time
	wg     sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	running  map[string]*job // 正在跑的，键是范围
	byID     map[string]*job // 正在跑的和结束了还留着的，键是编号
	finished []*job          // 结束了还留着的，先结束的在前
	guards   guard.Guard     // 兜底：任务里 panic 了记一行（不带 panic 的值，见 internal/guard），任务照常结束
}

// job 是一个任务。view 在 jobs.mu 下读写：结束时改成 finished、填上结束时间和结果。
type job struct {
	id         string
	key        string
	view       syncJobView // 给 GET /api/sync/jobs 看的样子（编号、范围、日期、开始时间、发起人；结束以后还有结果）
	startedAt  time.Time
	finishedAt time.Time
	done       chan struct{} // 任务结束（审计也写完了）、它的范围空出来以后关闭
}

func newJobs(log *slog.Logger, now func() time.Time) *jobs {
	ctx, cancel := context.WithCancel(context.Background())
	return &jobs{ctx: ctx, cancel: cancel, log: log, now: now, running: map[string]*job{}, byID: map[string]*job{}}
}

// newJobID 生成一个任务编号：8 个随机字节的十六进制。
func newJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read 不会返回错误（取不到随机数时直接让进程退出）
	return hex.EncodeToString(b[:])
}

// start 在后台跑 fn，fn 拿到的 ctx 在服务退出时取消，带着任务编号（flow.WithJob）；fn 返回的是结束后的结果摘要。
// key 是范围（all、account:N、period:N、component:N、listings:N），相同的任务已经在跑时不跑，返回 409 sync_running；
// 服务正在退出时返回 503 shutting_down。view 是这个任务在 GET /api/sync/jobs 里的样子，编号、状态、开始时间由这里填，
// 返回的是发起时的样子（状态 running）。fn 里的 panic 只写日志、结果记成"服务器内部错误"，不会让整个服务退出。
func (j *jobs) start(key string, view syncJobView, fn func(ctx context.Context) *syncJobResultView) (syncJobView, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return syncJobView{}, errShuttingDown()
	}
	if prev, ok := j.running[key]; ok {
		return syncJobView{}, errSyncRunning(prev.startedAt)
	}
	now := j.now()
	id := newJobID()
	for j.byID[id] != nil { // 64 位随机数撞上的机会可以不计，还是防一下
		id = newJobID()
	}
	view.ID, view.Status, view.StartedAt = id, jobRunning, now.Unix()
	view.FinishedAt, view.Result = nil, nil
	jb := &job{id: id, key: key, view: view, startedAt: now, done: make(chan struct{})}
	j.running[key] = jb
	j.byID[id] = jb
	j.wg.Add(1)
	go func() {
		defer j.wg.Done()
		var result *syncJobResultView
		defer func() { j.finish(jb, result) }()
		defer func() {
			if v := recover(); v != nil {
				// 不记 panic 的值本身（可能带着网易回复、Cookie 这类外部文字），只记位置、说明和堆栈。
				j.guards.Report(j.log, "后台任务 "+key, v)
				result = &syncJobResultView{Error: errInternal().Detail, ErrorCode: "internal"}
			}
		}()
		result = fn(flow.WithJob(j.ctx, id))
	}()
	return jb.view, nil
}

// finish 记下任务的结果，把它从"正在跑"移到"结束了"，空出它的范围。
func (j *jobs) finish(jb *job, result *syncJobResultView) {
	if result == nil {
		result = &syncJobResultView{}
	}
	result.normalize()
	j.mu.Lock()
	now := j.now()
	delete(j.running, jb.key)
	jb.finishedAt = now
	finishedAt := now.Unix()
	jb.view.Status, jb.view.FinishedAt, jb.view.Result = jobFinished, &finishedAt, result
	j.finished = append(j.finished, jb)
	j.pruneLocked(now)
	j.mu.Unlock()
	close(jb.done)
}

// pruneLocked 丢掉结束超过 jobRetention 的，以及超出 maxFinishedJobs 的最早结束的。调用方持有 j.mu。
func (j *jobs) pruneLocked(now time.Time) {
	drop := 0
	for drop < len(j.finished) && (now.Sub(j.finished[drop].finishedAt) > jobRetention || len(j.finished)-drop > maxFinishedJobs) {
		delete(j.byID, j.finished[drop].id)
		drop++
	}
	if drop > 0 {
		j.finished = slices.Delete(j.finished, 0, drop)
	}
}

// lookup 返回 key 正在跑的任务；没有时为 nil。
func (j *jobs) lookup(key string) *job {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.running[key]
}

// get 返回编号为 id 的任务（正在跑的，或结束了还留着的）。
func (j *jobs) get(id string) (syncJobView, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pruneLocked(j.now())
	jb, ok := j.byID[id]
	if !ok {
		return syncJobView{}, false
	}
	return jb.view, true
}

// list 返回正在跑的任务，先开始的在前（同一时刻开始的按范围排）。没有时是空切片。
func (j *jobs) list() []syncJobView {
	j.mu.Lock()
	running := make([]*job, 0, len(j.running))
	for _, jb := range j.running {
		running = append(running, jb)
	}
	slices.SortFunc(running, func(a, b *job) int {
		if c := a.startedAt.Compare(b.startedAt); c != 0 {
			return c
		}
		return strings.Compare(a.key, b.key)
	})
	out := make([]syncJobView, 0, len(running))
	for _, jb := range running {
		out = append(out, jb.view)
	}
	j.mu.Unlock()
	return out
}

// close 取消全部任务并等它们结束；之后 start 一律回答 503。可以重复调用。
func (j *jobs) close() {
	j.mu.Lock()
	j.closed = true
	j.mu.Unlock()
	j.cancel()
	j.wg.Wait()
}

// await 等后台任务送来结果：拿到了返回它和 true；等了 wait 还没有返回 false（任务照样跑完）；
// 请求先断了返回请求的错误。
func await[T any](ctx context.Context, results <-chan T, wait time.Duration) (T, bool, error) {
	var zero T
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r := <-results:
		return r, true, nil
	case <-timer.C:
		return zero, false, nil
	case <-ctx.Done():
		return zero, false, ctx.Err()
	}
}

func errSyncRunning(since time.Time) *httpError {
	return newHTTPError(http.StatusConflict, "sync_running",
		"同一范围的拉取正在进行（"+since.In(bjtime.Zone).Format("01-02 15:04")+" 开始），等它结束后再试")
}

func errShuttingDown() *httpError {
	return newHTTPError(http.StatusServiceUnavailable, "shutting_down", "服务正在退出，请稍后再试")
}
