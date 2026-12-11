package api

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"sync"
	"testing"
	"time"

	"arris/internal/flow"
)

// 后台任务的登记处：编号是 16 位十六进制、互不相同，跑的时候在 ctx 里；结束了的最多留 maxFinishedJobs 个
// （先结束的先丢）；fn 里 panic 的结果记成"服务器内部错误"，服务不退出。
func TestJobsRegistry(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	j := newJobs(slog.New(slog.NewTextHandler(io.Discard, nil)), clock)
	defer j.close()
	hexID := regexp.MustCompile(`^[0-9a-f]{16}$`)

	ids := map[string]bool{}
	var order []string
	for i := range maxFinishedJobs + 5 {
		v, err := j.start("component:"+itoa(int64(i)), syncJobView{Scope: "component"}, func(ctx context.Context) *syncJobResultView {
			return &syncJobResultView{Total: 1, Succeeded: 1, RunIDs: []int64{int64(len(flow.JobOf(ctx)))}}
		})
		if err != nil {
			t.Fatal(err)
		}
		if !hexID.MatchString(v.ID) || ids[v.ID] || v.Status != jobRunning || v.StartedAt != now.Unix() {
			t.Fatalf("编号、状态：%+v", v)
		}
		ids[v.ID] = true
		order = append(order, v.ID)
		<-j.lookupDone(t, "component:"+itoa(int64(i)))
	}
	for i, id := range order {
		v, ok := j.get(id)
		if i < 5 {
			if ok {
				t.Fatalf("第 %d 个应已丢掉", i)
			}
			continue
		}
		if !ok || v.Status != jobFinished || v.Result == nil || v.Result.Succeeded != 1 || v.Result.RunIDs[0] != 16 ||
			v.Result.Errors == nil || v.Result.Unavailable == nil {
			t.Fatalf("第 %d 个：%+v %+v", i, v, v.Result)
		}
	}

	// panic：记成服务器内部错误，范围空出来，可以再发起。
	v, err := j.start("all", syncJobView{Scope: "all"}, func(context.Context) *syncJobResultView { panic("boom") })
	if err != nil {
		t.Fatal(err)
	}
	<-j.lookupDone(t, "all")
	got, ok := j.get(v.ID)
	if !ok || got.Status != jobFinished || got.Result == nil || got.Result.Error != "服务器内部错误" || got.Result.Skipped != 0 {
		t.Fatalf("panic：%+v", got)
	}
	if _, err := j.start("all", syncJobView{Scope: "all"}, func(context.Context) *syncJobResultView { return nil }); err != nil {
		t.Fatalf("范围应已空出来：%v", err)
	}
}

// lookupDone 返回 key 正在跑的任务的 done；已经结束了的返回一个关闭了的通道。
func (j *jobs) lookupDone(t *testing.T, key string) <-chan struct{} {
	t.Helper()
	if jb := j.lookup(key); jb != nil {
		return jb.done
	}
	closed := make(chan struct{})
	close(closed)
	return closed
}
