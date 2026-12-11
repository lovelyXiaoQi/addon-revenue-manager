package localpack

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/client"
)

// 慢线路上传：假平台照真的规则判最低速率（时间窗缩到 0.2 秒，320 KiB 不变：要求的速率是真的 50 倍，线路速率也按 50 倍给），
// 线路速率可以随进度变；还能在指定的第几次请求上注入故障（断线、超时、断开、5xx、忙、回答读不懂）。

const testWindow = 200 * time.Millisecond

// fakePlat 是只认上传几个接口的假平台：一个会话（u1），按偏移严格追加（同一片重发原样回答），结束时核对 SHA-256。
type fakePlat struct {
	srv *httptest.Server

	chunkSize, maxChunk int64
	window              time.Duration                   // 最低速率的时间窗；0 = 不判
	rate                func(received int64) float64    // 线路速率（字节/秒）；nil 或 0 = 不限
	fault               func(kind string, n int) string // 第 n 次（从 1 起）PUT / status 的故障；"" = 没有
	onPut               func(n, length int)             // 每次 PUT 进来时（读请求体之前）

	mu          sync.Mutex
	size        int64
	sha         string
	data        []byte
	puts        int
	statuses    int
	accepted    []int // 收下的各片大小
	interrupted int   // 按最低速率断开的次数
	completed   bool
}

func newFakePlat(t *testing.T, chunk int64) *fakePlat {
	p := &fakePlat{chunkSize: chunk, maxChunk: 4 << 20}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePlat) session() string {
	return fmt.Sprintf(`{"upload_id":"u1","submission_id":1,"role":"video","size":%d,"received":%d,"chunk_size":%d,"max_chunk_size":%d}`,
		p.size, len(p.data), p.chunkSize, p.maxChunk)
}

func apiErr(w http.ResponseWriter, status int, code string, extra string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"code":%q,"detail":"%s"%s}`, code, code, extra)
}

// cut 断开连接：客户端拿不到回答。
func cut(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if c, _, err := hj.Hijack(); err == nil {
			c.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (p *fakePlat) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/uploads"):
		var in struct {
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		p.mu.Lock()
		p.size, p.sha, p.data = in.Size, in.SHA256, nil
		fmt.Fprint(w, p.session())
		p.mu.Unlock()
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/submissions/"):
		p.mu.Lock()
		files := "[]"
		if p.completed {
			files = fmt.Sprintf(`[{"id":77,"role":"video","sha256":%q,"size":%d}]`, p.sha, p.size)
		}
		p.mu.Unlock()
		fmt.Fprintf(w, `{"id":1,"files":%s}`, files)
	case r.Method == http.MethodGet && r.URL.Path == "/api/uploads/u1":
		p.mu.Lock()
		p.statuses++
		n := p.statuses
		p.mu.Unlock()
		if p.fault != nil && p.fault("status", n) == "cut" {
			cut(w)
			return
		}
		p.mu.Lock()
		fmt.Fprint(w, p.session())
		p.mu.Unlock()
	case r.Method == http.MethodPut && r.URL.Path == "/api/uploads/u1":
		p.put(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/uploads/u1/complete":
		p.mu.Lock()
		defer p.mu.Unlock()
		sum := sha256.Sum256(p.data)
		if int64(len(p.data)) != p.size || hex.EncodeToString(sum[:]) != p.sha {
			apiErr(w, 409, "upload_incomplete", "")
			return
		}
		p.completed = true
		fmt.Fprintf(w, `{"id":77,"role":"video","sha256":%q,"size":%d}`, p.sha, p.size)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// readLink 照真的规则读请求体：线路按 rate 送到；每收满 320 KiB 把期限续到"送到的时刻 + window"，期限到了还没收满（或没收完）
// 就断开。返回读到的、是不是被断开。
func (p *fakePlat) readLink(body io.Reader, rate float64) ([]byte, bool) {
	start := time.Now()
	deadline := start.Add(p.window)
	mark := rateWindowBytes
	var got []byte
	buf := make([]byte, 16<<10)
	for {
		n, err := body.Read(buf)
		got = append(got, buf[:n]...)
		if rate > 0 && n > 0 {
			arrive := start.Add(time.Duration(float64(len(got)) / rate * float64(time.Second)))
			if p.window > 0 && arrive.After(deadline) {
				time.Sleep(time.Until(deadline))
				_, _ = io.Copy(io.Discard, body)
				return nil, true
			}
			time.Sleep(time.Until(arrive))
			for int64(len(got)) >= mark {
				at := start.Add(time.Duration(float64(mark) / rate * float64(time.Second)))
				deadline, mark = at.Add(p.window), mark+rateWindowBytes
			}
		}
		if err != nil {
			return got, false
		}
	}
}

func (p *fakePlat) put(w http.ResponseWriter, r *http.Request) {
	off, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	p.mu.Lock()
	p.puts++
	n := p.puts
	received := int64(len(p.data))
	p.mu.Unlock()
	if p.onPut != nil {
		p.onPut(n, int(r.ContentLength))
	}
	fault := ""
	if p.fault != nil {
		fault = p.fault("put", n)
	}
	switch fault {
	case "busy":
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Retry-After", "1")
		apiErr(w, 429, "upload_busy", `,"retry_after":1`)
		return
	case "5xx":
		_, _ = io.Copy(io.Discard, r.Body)
		apiErr(w, 503, "", "")
		return
	case "interrupt":
		_, _ = io.Copy(io.Discard, r.Body)
		apiErr(w, 400, "upload_interrupted", "")
		return
	case "offset": // 说偏移不对，可问进度时收到的又没变（平台自相矛盾）
		_, _ = io.Copy(io.Discard, r.Body)
		apiErr(w, 409, "upload_offset", fmt.Sprintf(`,"received":%d`, received))
		return
	}
	rate := 0.0
	if p.rate != nil {
		rate = p.rate(received)
	}
	chunk, broke := p.readLink(r.Body, rate)
	if broke {
		p.mu.Lock()
		p.interrupted++
		p.mu.Unlock()
		apiErr(w, 400, "upload_interrupted", "")
		return
	}
	p.mu.Lock()
	switch {
	case off == int64(len(p.data)):
		p.data = append(p.data, chunk...)
		p.accepted = append(p.accepted, len(chunk))
	case off+int64(len(chunk)) == int64(len(p.data)) && bytes.Equal(p.data[off:], chunk):
		// 同一片重发：原样回答
	default:
		have := len(p.data)
		p.mu.Unlock()
		apiErr(w, 409, "upload_offset", fmt.Sprintf(`,"received":%d`, have))
		return
	}
	have := len(p.data)
	p.mu.Unlock()
	switch fault {
	case "cut-after": // 收下了，但回答没送到
		cut(w)
		return
	case "slow-reply": // 收下了，回答慢到客户端超时
		time.Sleep(600 * time.Millisecond)
	case "garbage": // 收下了，回答读不懂
		fmt.Fprint(w, `{"received":`)
		return
	}
	fmt.Fprintf(w, `{"received":%d,"size":%d}`, have, p.size)
}

func (p *fakePlat) stats() (puts int, accepted []int, interrupted int, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.puts, append([]int(nil), p.accepted...), p.interrupted, bytes.Clone(p.data)
}

// slowTask 在临时目录里放一个 size 字节的随机视频，建好任务。
func slowTask(t *testing.T, p *fakePlat, size int, hc *http.Client) (*Engine, *Task, []byte) {
	t.Helper()
	dir := t.TempDir()
	data := make([]byte, size)
	_, _ = rand.Read(data)
	if err := os.WriteFile(filepath.Join(dir, "video.mp4"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	scan := &ScanResult{Dir: dir, Files: []ScanFile{{Path: "video.mp4", Size: int64(size), SHA256: hex.EncodeToString(sum[:]), Role: "video"}}}
	c, err := client.New(p.srv.URL, "arris_pat_x", hc)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Client: c, TaskDir: t.TempDir(), MinRateWindow: p.window,
		Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }} // 重试前的等待不真等
	task, err := e.NewTask(scan, 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e, task, data
}

// 慢到贴着最低速率线的线路（真机的 20 KiB/s，这里按 50 倍是 1000 KiB/s）：2 MiB 的片被断开，片自己缩小，一次 Run 传完（中途
// 没有停成 paused），平台收到的和本地一样。
func TestSlowLinkShrinksAndFinishes(t *testing.T) {
	p := newFakePlat(t, 2<<20)
	p.window = testWindow
	p.rate = func(int64) float64 { return 1000 << 10 }
	e, task, data := slowTask(t, p, 2<<20, nil)
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone || done.Files[0].State != FileDone {
		t.Fatalf("%+v %v", done, err)
	}
	_, accepted, interrupted, got := p.stats()
	if !bytes.Equal(got, data) || interrupted == 0 {
		t.Fatalf("收到的不对或没被断开过：%d %d", len(got), interrupted)
	}
	for _, n := range accepted {
		if n > 128<<10 {
			t.Fatalf("256 KiB 以上的片在这条线路上过不了，却收下了 %d：%v", n, accepted)
		}
	}
	if done.ChunkSize > 128<<10 || done.ChunkSize < 64<<10 || done.Note != "" || done.ETASeconds != 0 || done.RateBPS <= 0 {
		t.Fatalf("进度：%+v", done)
	}
}

// 线路先慢后好：片先缩小，好了以后连续传成几片就加倍，最后回到平台建议的 2 MiB。
func TestSlowLinkGrowsBack(t *testing.T) {
	p := newFakePlat(t, 2<<20)
	p.window = testWindow
	p.rate = func(received int64) float64 {
		if received < 512<<10 {
			return 1000 << 10
		}
		return 0
	}
	e, task, data := slowTask(t, p, 12<<20, nil)
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone {
		t.Fatalf("%+v %v", done, err)
	}
	_, accepted, interrupted, got := p.stats()
	if !bytes.Equal(got, data) || interrupted == 0 {
		t.Fatalf("%d %d", len(got), interrupted)
	}
	smallest, last := accepted[0], accepted[len(accepted)-1]
	for _, n := range accepted {
		smallest = min(smallest, n)
	}
	if smallest > 128<<10 || done.ChunkSize != 2<<20 {
		t.Fatalf("应先缩小再长回 2 MiB：%v（最后 %d），现在 %d", accepted, last, done.ChunkSize)
	}
	grown := false
	for _, n := range accepted[1:] {
		grown = grown || n == 2<<20
	}
	if !grown {
		t.Fatalf("没有长回 2 MiB 的片：%v", accepted)
	}
}

// 慢到 64 KiB 的片都过不了（真机约 4 KiB/s）：片缩到最小后同一偏移连续 8 次没有进展，停下（paused），报错说清是线路太慢、平台
// 要求多少、实测多少；线路好了以后续传传完（从上次的小片起步）。
func TestTooSlowLinkStops(t *testing.T) {
	p := newFakePlat(t, 2<<20)
	p.window = testWindow
	slow := true
	var mu sync.Mutex
	p.rate = func(int64) float64 {
		mu.Lock()
		defer mu.Unlock()
		if slow {
			return 200 << 10
		}
		return 0
	}
	e, task, data := slowTask(t, p, 1<<20, nil)
	got, err := e.Run(context.Background(), task.ID)
	var stall *StallError
	if !errors.As(err, &stall) || got.State != TaskPaused || stall.Tries != maxStuck {
		t.Fatalf("%+v %v", got, err)
	}
	want := "线路太慢：平台要求每片 0.2 秒内传完，64 KiB 的片要 320 KiB/s，实测不到 320 KiB/s；在 0 B 处连续 8 次没有进展，已暂停"
	if err.Error() != want || got.Error != want {
		t.Fatalf("报错：%s", err)
	}
	puts, _, _, _ := p.stats()
	if puts != 5+maxStuck { // 2 MiB → 64 KiB 缩了 5 次，再在 64 KiB 上试 8 次
		t.Fatalf("试了 %d 次", puts)
	}
	if st, _ := e.Load(task.ID); st.State != TaskPaused || st.ChunkSize != 64<<10 || st.Note != "" || st.ETASeconds != 0 {
		t.Fatalf("%+v", st)
	}

	mu.Lock()
	slow = false
	mu.Unlock()
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone {
		t.Fatalf("续传：%+v %v", done, err)
	}
	_, accepted, _, gotData := p.stats()
	if !bytes.Equal(gotData, data) || accepted[0] != 64<<10 {
		t.Fatalf("续传从上次的小片起步：%v", accepted)
	}
}

// 连不上平台（一直 5xx）：同样有限次数后停下，报错是平台的原话，不说线路慢。
func TestServerErrorsStop(t *testing.T) {
	p := newFakePlat(t, 128<<10)
	p.fault = func(kind string, n int) string {
		if kind == "put" {
			return "5xx"
		}
		return ""
	}
	e, task, _ := slowTask(t, p, 300<<10, nil)
	got, err := e.Run(context.Background(), task.ID)
	var stall *StallError
	if !errors.As(err, &stall) || stall.Slow || got.State != TaskPaused ||
		!strings.HasPrefix(err.Error(), "平台返回 HTTP 503") || !strings.HasSuffix(err.Error(), "在 0 B 处连续 8 次没有进展，已暂停") {
		t.Fatalf("%+v %v", got, err)
	}
	if puts, _, _, _ := p.stats(); puts != 1+maxStuck {
		t.Fatalf("试了 %d 次", puts)
	}
}

// 断线（收下了但回答没送到）、超时（收下了、回答太慢）、被断开、5xx、忙、回答读不懂、问进度时断线混着来：一次 Run 传完，平台收到
// 的和本地一模一样（按偏移严格追加：不丢、不重）。
func TestMixedFaultsNoLossNoDup(t *testing.T) {
	p := newFakePlat(t, 128<<10)
	faults := map[string]map[int]string{
		"put":    {2: "cut-after", 4: "interrupt", 6: "5xx", 7: "slow-reply", 9: "busy", 10: "garbage", 12: "cut-after", 13: "interrupt"},
		"status": {2: "cut"},
	}
	p.fault = func(kind string, n int) string { return faults[kind][n] }
	e, task, data := slowTask(t, p, 1<<20+12345, &http.Client{Timeout: 300 * time.Millisecond})
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone || done.Files[0].FileID != 77 {
		t.Fatalf("%+v %v", done, err)
	}
	puts, accepted, _, got := p.stats()
	total := 0
	for _, n := range accepted {
		total += n
	}
	if !bytes.Equal(got, data) || total != len(data) || puts < 14 {
		t.Fatalf("收到 %d / %d 字节（收下的片合计 %d），%d 次", len(got), len(data), total, puts)
	}
}

// 重试前的等待里取消：取消仍是终态，不能续传。
func TestCancelWhileRetrying(t *testing.T) {
	p := newFakePlat(t, 128<<10)
	p.fault = func(kind string, n int) string {
		if kind == "put" {
			return "5xx"
		}
		return ""
	}
	e, task, _ := slowTask(t, p, 300<<10, nil)
	e.Sleep = nil // 真等：取消时正在等
	finished := make(chan struct{})
	if err := e.Start(task.ID, func(*Task, error) { close(finished) }); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if puts, _, _, _ := p.stats(); puts >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没开始重试")
		}
	}
	if ct, err := e.Cancel(context.Background(), task.ID); err != nil || ct.State != TaskCancelled {
		t.Fatalf("%+v %v", ct, err)
	}
	<-finished
	if _, err := e.Run(context.Background(), task.ID); err != ErrCancelled {
		t.Fatalf("已取消的还能续传：%v", err)
	}
}

// 进度：速率是最近几片的字节数 ÷ 耗时，预计剩余按它算全部没传完的；片缩小了有"线路较慢"的短状态，断开了有"断开了"。用假时钟：
// 假平台每收一片把时钟拨过"这一片在 30 KiB/s 的线路上要的时间"。
func TestProgressRateAndETA(t *testing.T) {
	p := newFakePlat(t, 2<<20)
	var clockMu sync.Mutex
	now := time.Unix(1_800_000_000, 0)
	const bps = 30 << 10
	var e *Engine
	var task *Task
	type seen struct {
		rate, eta, chunk int64
		note             string
		left             int64
	}
	var mid []seen
	p.onPut = func(n, length int) {
		clockMu.Lock()
		now = now.Add(time.Duration(float64(length) / bps * float64(time.Second)))
		clockMu.Unlock()
		if st, err := e.Load(task.ID); err == nil && n > 1 {
			mid = append(mid, seen{st.RateBPS, st.ETASeconds, st.ChunkSize, st.Note, st.Files[0].Size - st.Files[0].Received})
		}
	}
	p.fault = func(kind string, n int) string {
		if kind == "put" && n == 5 {
			return "interrupt"
		}
		return ""
	}
	e, task, _ = slowTask(t, p, 6<<20, nil)
	e.Now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	done, err := e.Run(context.Background(), task.ID)
	if err != nil || done.State != TaskDone {
		t.Fatalf("%+v %v", done, err)
	}
	// 第 2 片进来时：第 1 片（2 MiB）在 30 KiB/s 上传成了，但不到 2 MiB 那片要求的 1.25 倍（40 KiB/s）：片减半，短状态写着线路较慢。
	first := mid[0]
	if math.Abs(float64(first.rate-bps)) > 1 || first.chunk != 1<<20 || first.note != "线路较慢，已改用 1 MiB 的片" {
		t.Fatalf("%+v", first)
	}
	if wantETA := int64(math.Ceil(float64(first.left) / float64(first.rate))); math.Abs(float64(first.eta-wantETA)) > 1 {
		t.Fatalf("预计剩余：%d，应约 %d", first.eta, wantETA)
	}
	// 第 5 次被断开之后，第 6 次进来时短状态写着断开了、从哪儿接着传。
	if !strings.HasPrefix(mid[4].note, "断开了，从 ") || !strings.HasSuffix(mid[4].note, "处接着传（第 1 次）") {
		t.Fatalf("%+v", mid[4])
	}
	if done.Note != "" || done.ETASeconds != 0 || math.Abs(float64(done.RateBPS-bps)) > 1 {
		t.Fatalf("传完后：%+v", done)
	}
}

// 片大小的规则本身：起步、减半到下限、只在连续成功且速率有余量时加倍、不超过平台的上限。
func TestChunkSizer(t *testing.T) {
	s := newChunkSizer(0, 10*time.Second)
	s.limit(2<<20, 4<<20)
	if s.size != 2<<20 || s.min != 64<<10 || s.max != 2<<20 {
		t.Fatalf("%+v", s)
	}
	for range 10 {
		s.shrink()
	}
	if s.size != 64<<10 {
		t.Fatalf("下限：%d", s.size)
	}
	at := func(bps float64, n int64) time.Duration {
		return time.Duration(float64(n) / bps * float64(time.Second))
	}
	// 64 KiB 在 20 KiB/s 上：成功 4 片，但 20 KiB/s 不到 128 KiB 那片要求（12.8 KiB/s）的 2 倍：不加倍。
	for range 8 {
		s.ok(64<<10, at(20<<10, 64<<10))
	}
	if s.size != 64<<10 {
		t.Fatalf("速率没有余量不该加倍：%d", s.size)
	}
	// 30 KiB/s ≥ 2 × 12.8：从 64 KiB 起连续 4 片后加倍到 128 KiB；3 片时还没有。
	s = newChunkSizer(64<<10, 10*time.Second)
	s.limit(2<<20, 4<<20)
	for i := range 4 {
		s.ok(64<<10, at(30<<10, 64<<10))
		if want := int64(64 << 10); i < 3 && s.size != want {
			t.Fatalf("第 %d 片就加倍了", i+1)
		}
	}
	if s.size != 128<<10 {
		t.Fatalf("应加倍：%d", s.size)
	}
	// 传上去了但不到要求的 1.25 倍（128 KiB 要 12.8 KiB/s，15 < 16）：减半。
	s.ok(128<<10, at(15<<10, 128<<10))
	if s.size != 64<<10 {
		t.Fatalf("没有余量应减半：%d", s.size)
	}
	// 很快的线路一路长回上限、不超过上限；平台的 max_chunk_size 比建议的小时以它为准。
	for range 40 {
		s.ok(s.size, at(10<<20, s.size))
	}
	if s.size != 2<<20 {
		t.Fatalf("应长回上限：%d", s.size)
	}
	s.limit(2<<20, 1<<20)
	if s.size != 1<<20 || s.max != 1<<20 {
		t.Fatalf("max_chunk_size：%+v", s)
	}
	tiny := newChunkSizer(0, 10*time.Second)
	tiny.limit(4096, 0)
	if tiny.size != 4096 || tiny.min != 4096 {
		t.Fatalf("建议的比下限还小：%+v", tiny)
	}
	if got := ByteText(64 << 10); got != "64 KiB" {
		t.Fatal(got)
	}
	if got := RateText(6553.6); got != "6.4 KiB/s" {
		t.Fatal(got)
	}
	if got := ETAText(750); got != "12 分 30 秒" {
		t.Fatal(got)
	}
}
