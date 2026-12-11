package localpack

// 几处问题的复现，断言改成修好之后的行为。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/client"
)

// 提示：CleanRel 补全 Windows 的保留名（CONIN$、上标数字的 COM¹、结尾是点或空格的）。
func TestCleanRelReserved(t *testing.T) {
	for _, p := range []string{"a/../b", "../x", "a\\b", "C:x", "C:/x", "//srv/share/x", "/abs", "a.png:stream", "CON", "con.png", "CONIN$",
		"conin$.txt", "CONOUT$", "a.png.", "a.png ", "宣传图/./x.png", "AUX.txt", "com1.png", "COM¹.png", "nul .png", "lpt9", ".git/config",
		"a/.hidden", "a//b"} {
		if got, err := CleanRel(p); err == nil {
			t.Errorf("%q 认了：%q", p, got)
		}
	}
	for _, p := range []string{"简介.md", "宣传图/3.png", "PROGRA~1/x.png", "com10.png", "console.md"} {
		if _, err := CleanRel(p); err != nil {
			t.Errorf("%q 被拒：%v", p, err)
		}
	}
}

// Windows 的目录联接和符号链接：扫描、读文件都不跟出去。
func TestJunctionAndSymlink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "proof.png"), pngOf(t, 4, 4), 0o644)
	_ = os.WriteFile(filepath.Join(outside, "简介.md"), []byte("外面的秘密"), 0o644)
	if runtime.GOOS == "windows" {
		_ = exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "宣传图"), outside).Run()
	}
	_ = os.Symlink(filepath.Join(outside, "简介.md"), filepath.Join(root, "简介.md"))
	_ = os.Symlink(outside, filepath.Join(root, "详情图"))
	res, err := Scan(root, ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		t.Errorf("跟出去了：%+v", f)
	}
	if _, err := ReadText(root, "简介.md"); err == nil {
		t.Error("读到了链接指向的目录外文件")
	}
	if _, err := ReadFile(root, "宣传图/proof.png", 1<<20); err == nil {
		t.Error("经联接读到了目录外文件")
	}
}

// 很多文件的目录：扫描照样快（命令行打印的条数上限在 cmd/arrisctl 测）。
func TestBigDirectory(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "杂物")
	_ = os.Mkdir(sub, 0o755)
	for i := 0; i < 3000; i++ {
		_ = os.WriteFile(filepath.Join(sub, fmt.Sprintf("%05d.txt", i)), nil, 0o644)
	}
	start := time.Now()
	res, err := Scan(root, ScanOptions{})
	if err != nil || len(res.Unclassified) != 3000 || time.Since(start) > 10*time.Second {
		t.Fatalf("%v %d %v", err, len(res.Unclassified), time.Since(start))
	}
}

// M1：令牌和平台地址成对。只设 ARRIS_URL 指向别处时，存下的令牌一个字节都不发出去；ARRIS_TOKEN 也给了时两样都用环境变量的；
// 地址一样（写法不同）时照常用存下的。
func TestStoredTokenBoundToURL(t *testing.T) {
	dir := t.TempDir()
	if err := SaveCreds(dir, Creds{URL: "https://arris.example", Token: "arris_pat_STOREDSECRET"}); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	evil := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(401)
	}))
	defer evil.Close()
	env := map[string]string{"ARRIS_URL": evil.URL}
	cr, err := LoadCreds(func(k string) string { return env[k] }, dir)
	if err == nil || !strings.Contains(err.Error(), "arrisctl login --url") || strings.Contains(err.Error(), "STOREDSECRET") {
		t.Fatalf("只设 ARRIS_URL：%+v %v", cr, err)
	}
	if cr.Token != "" || hits.Load() != 0 {
		t.Fatal("存下的令牌被拿去用了")
	}
	env["ARRIS_TOKEN"] = "arris_pat_ENVTOKEN"
	if cr, err := LoadCreds(func(k string) string { return env[k] }, dir); err != nil || cr.Token != "arris_pat_ENVTOKEN" || cr.URL != evil.URL {
		t.Fatalf("环境变量成对：%+v %v", cr, err)
	}
	same := map[string]string{"ARRIS_URL": "HTTPS://Arris.Example/"}
	if cr, err := LoadCreds(func(k string) string { return same[k] }, dir); err != nil || cr.Token != "arris_pat_STOREDSECRET" {
		t.Fatalf("同一个地址：%+v %v", cr, err)
	}
	if cr, err := LoadCreds(func(string) string { return "" }, dir); err != nil || cr.URL != "https://arris.example" {
		t.Fatalf("不设环境变量：%+v %v", cr, err)
	}
}

// cancelServer 是只认上传几个接口的假平台：传一片要等 delay。
func cancelServer(delay time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/uploads"):
			fmt.Fprint(w, `{"upload_id":"u1","received":0,"chunk_size":4096}`)
		case r.Method == http.MethodPut:
			time.Sleep(delay)
			var off int64
			fmt.Sscan(r.URL.Query().Get("offset"), &off)
			buf := make([]byte, 1<<20)
			n, _ := r.Body.Read(buf)
			fmt.Fprintf(w, `{"received":%d}`, off+int64(n))
		case r.Method == http.MethodDelete:
			w.WriteHeader(204)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/submissions/"):
			fmt.Fprint(w, `{"id":1,"files":[]}`)
		default:
			fmt.Fprint(w, `{"upload_id":"u1","received":0}`)
		}
	}))
}

// M2：取消是终态。取消一个正在传的任务（200 次、取消的时机各不相同）：任务文件最后都是已取消；已取消的不能续传、不能再起。
func TestCancelIsTerminal(t *testing.T) {
	lost := 0
	for i := 0; i < 200; i++ {
		srv := cancelServer(time.Duration(i%7) * time.Millisecond)
		c, _ := client.New(srv.URL, "arris_pat_x", nil)
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "proof.png"), append(pngOf(t, 4, 4), make([]byte, 256<<10)...), 0o644)
		scan, _ := Scan(dir, ScanOptions{})
		e := &Engine{Client: c, TaskDir: t.TempDir()}
		task, err := e.NewTask(scan, 1, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		if err := e.Start(task.ID, func(*Task, error) { close(done) }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i%11) * time.Millisecond)
		ct, err := e.Cancel(context.Background(), task.ID)
		<-done
		after, _ := e.Load(task.ID)
		if err != nil || after.State != TaskCancelled && after.State != TaskDone || ct.State != after.State {
			lost++
			t.Logf("第 %d 次：Cancel 回 %v（%v），任务文件是 %s", i, ct, err, after.State)
		}
		if after.State == TaskCancelled {
			if _, err := e.Run(context.Background(), task.ID); err != ErrCancelled {
				t.Fatalf("已取消的还能续传：%v", err)
			}
			if err := e.Start(task.ID, nil); err != ErrCancelled {
				t.Fatalf("已取消的还能再起：%v", err)
			}
		}
		srv.Close()
	}
	if lost > 0 {
		t.Fatalf("200 次里取消丢了 %d 次", lost)
	}
}

// M3：一份提交同一时间只有一个上传任务——本进程里第二个任务、另一个进程（共用任务目录的另一个 Engine）都拿不到锁，告诉你
// 正在跑的那个；锁没有心跳了可以收回。
func TestOneTaskPerSubmission(t *testing.T) {
	srv := cancelServer(30 * time.Millisecond)
	defer srv.Close()
	c, _ := client.New(srv.URL, "arris_pat_x", nil)
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "proof.png"), append(pngOf(t, 4, 4), make([]byte, 64<<10)...), 0o644)
	scan, _ := Scan(dir, ScanOptions{})
	tasks := t.TempDir()
	e1, e2 := &Engine{Client: c, TaskDir: tasks}, &Engine{Client: c, TaskDir: tasks}
	t1, err := e1.NewTask(scan, 5, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	if err := e1.Start(t1.ID, func(*Task, error) { close(done) }); err != nil {
		t.Fatal(err)
	}
	var busy *BusyError
	if _, err := e1.NewTask(scan, 5, nil, nil); !asBusy(err, &busy) || busy.TaskID != t1.ID {
		t.Fatalf("同进程第二个任务：%v", err)
	}
	if _, err := e2.NewTask(scan, 5, nil, nil); !asBusy(err, &busy) || busy.TaskID != t1.ID {
		t.Fatalf("另一个进程：%v", err)
	}
	if _, err := e2.Run(context.Background(), t1.ID); !asBusy(err, &busy) {
		t.Fatalf("另一个进程续传同一个任务：%v", err)
	}
	<-done
	if id, ok := e2.ActiveTask(5); ok {
		t.Fatalf("跑完了锁还在：%s", id)
	}
	// 锁没有心跳了（持有者没了）：收回。
	_ = os.WriteFile(filepath.Join(tasks, "sub-5.lock"), []byte(`{"task":"`+t1.ID+`","pid":1,"started":1}`), 0o600)
	old := time.Now().Add(-lockStale - time.Minute)
	_ = os.Chtimes(filepath.Join(tasks, "sub-5.lock"), old, old)
	if _, ok := e2.ActiveTask(5); ok {
		t.Fatal("没有心跳的锁还算在跑")
	}
}

func asBusy(err error, out **BusyError) bool {
	b, ok := err.(*BusyError)
	*out = b
	return ok
}
