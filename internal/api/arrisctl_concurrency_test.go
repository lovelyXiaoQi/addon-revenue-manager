package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	cli "arris/internal/client"
	"arris/internal/formconfig"
	"arris/internal/localpack"
)

// r8 评审 M3 的复现（在平台真正的处理链上），断言改成修好之后的行为：同一份提交同一时间只有一个上传任务；详情插图按内容
// 去重；文件全传齐了任务就是传完，不会记成失败。

func concurrencyEnv(t *testing.T) (*cli.Client, int64, context.Context) {
	t.Helper()
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.formConfigRow()
	secret, _ := e.issueToken(e.member, "命令行", "uploads.write")
	var abort atomic.Bool
	ts := cliServer(t, e, &abort)
	c, err := cli.New(ts.URL, secret, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c, 1, context.Background()
}

func countRoles(t *testing.T, c *cli.Client, ctx context.Context, sid int64) map[string]int {
	t.Helper()
	got, err := c.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, f := range got.Files {
		count[f.Role]++
	}
	return count
}

// 两个进程（共用任务目录的两个 Engine）同时续传同一个任务：一个拿到锁，另一个被告知正在跑（或者跑完了才轮到它、什么都不用传）；
// 提交里每样只有一份，任务文件记成传完。
func TestTwoProcessesOneTask(t *testing.T) {
	for round := 0; round < 5; round++ {
		c, acc, ctx := concurrencyEnv(t)
		dir := t.TempDir()
		writeTree(t, dir, map[string][]byte{"包.zip": zipData(t), "详情图/a.png": pngData(t, 120, 80), "详情图/b.png": pngData(t, 121, 80),
			"详情图/c.png": pngData(t, 122, 80)})
		scan, err := localpack.ScanFolder(ctx, c, localpack.ScanParams{Dir: dir, AccountID: acc, Platform: "pe", Kind: "new"})
		if err != nil {
			t.Fatal(err)
		}
		sub, err := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "new"})
		if err != nil {
			t.Fatal(err)
		}
		taskDir := t.TempDir()
		e1, e2 := &localpack.Engine{Client: c, TaskDir: taskDir}, &localpack.Engine{Client: c, TaskDir: taskDir}
		task, err := e1.NewTask(scan.ScanResult, sub.ID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, eng := range []*localpack.Engine{e1, e2} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = eng.Run(ctx, task.ID)
			}()
		}
		wg.Wait()
		for _, err := range errs {
			var busy *localpack.BusyError
			if err != nil && !(errors.As(err, &busy) && busy.TaskID == task.ID) {
				t.Fatalf("第 %d 轮：%v", round, err)
			}
		}
		if count := countRoles(t, c, ctx, sub.ID); count["detail_image"] != 3 || count["package"] != 1 {
			t.Fatalf("第 %d 轮：提交里的文件 %v", round, count)
		}
		if final, err := e1.Load(task.ID); err != nil || final.State != localpack.TaskDone {
			t.Fatalf("第 %d 轮：任务文件 %+v %v", round, final, err)
		}
	}
}

// 同一个进程里同一批文件建了两个任务（模型重试、用户说了两遍"传"）：第二个起不来或者起来了也不重复传；提交里详情插图不重复。
func TestTwoTasksSameFilesNoDuplicates(t *testing.T) {
	c, acc, ctx := concurrencyEnv(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string][]byte{"详情图/a.png": pngData(t, 120, 80), "详情图/b.png": pngData(t, 121, 80)})
	scan, err := localpack.ScanFolder(ctx, c, localpack.ScanParams{Dir: dir, AccountID: acc, Platform: "pe", Kind: "new"})
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := localpack.CreateDraft(ctx, c, localpack.CreateParams{Account: "账号 1", Platform: "pe", Kind: "new"})
	eng := &localpack.Engine{Client: c, TaskDir: t.TempDir()}
	t1, err1 := eng.NewTask(scan.ScanResult, sub.ID, nil, nil)
	t2, err2 := eng.NewTask(scan.ScanResult, sub.ID, nil, nil) // 都还没起：两个都建得出来
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	var wg sync.WaitGroup
	for _, id := range []string{t1.ID, t2.ID} {
		wg.Add(1)
		err := eng.Start(id, func(*localpack.Task, error) { wg.Done() })
		var busy *localpack.BusyError
		switch {
		case errors.As(err, &busy):
			wg.Done()
			if busy.TaskID != t1.ID {
				t.Fatalf("告诉的不是正在跑的那个：%s", busy.TaskID)
			}
		case err != nil:
			t.Fatal(err)
		}
	}
	wg.Wait()
	if _, err := eng.NewTask(scan.ScanResult, sub.ID, nil, nil); err != nil && !errors.As(err, new(*localpack.BusyError)) {
		t.Fatal(err)
	}
	if count := countRoles(t, c, ctx, sub.ID); count["detail_image"] != 2 {
		t.Fatalf("详情插图：%v", count)
	}
}
