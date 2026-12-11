package localpack

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"arris/internal/client"
)

// 上传任务：一个文件一个平台的分片会话（声明大小与 SHA-256，同一时间只传一片，遇 429 upload_busy 按 retry_after 等）。片大小
// 按线路自适应，一片没传上去（被平台按最低速率断开、网络错误、超时）就先问平台已收到多少、自己接着传（见 adaptive.go），只有
// 片已经最小还一直没有进展才停下（paused）。任务状态写本机文件（os.UserCacheDir()/arrisctl/tasks/<任务>.json，不含令牌），
// 进程被杀后接着传。引擎支持"开始 → 立即返回任务编号 → 另一处查进度、取消"（MCP 那层在后台 goroutine 里跑它）。

// 任务、文件的状态。
const (
	TaskRunning   = "running"
	TaskPaused    = "paused" // 断了：再跑一次接着传
	TaskDone      = "done"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"

	FileWaiting   = "waiting"
	FileUploading = "uploading"
	FileDone      = "done"
	FileRejected  = "rejected" // 平台进门检查不合格
)

// TaskFile 是任务里的一个文件。
type TaskFile struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Role     string `json:"role"`
	Slot     *int   `json:"slot,omitempty"`
	UploadID string `json:"upload_id,omitempty"`
	Received int64  `json:"received"`
	FileID   int64  `json:"file_id,omitempty"`
	State    string `json:"state"`
	Error    string `json:"error,omitempty"`
}

// Task 是一个上传任务（任务文件的内容；不含令牌）。
type Task struct {
	ID           string     `json:"id"`
	BaseURL      string     `json:"base_url"`
	SubmissionID int64      `json:"submission_id"`
	Dir          string     `json:"dir"`
	State        string     `json:"state"`
	Error        string     `json:"error,omitempty"`
	UpdatedAt    string     `json:"updated_at"`
	Files        []TaskFile `json:"files"`
	Skipped      []Skipped  `json:"skipped"` // 没传的：已在提交里的
	// 进度（跑的时候每传一片、每次重试更新）。
	ChunkSize  int64  `json:"chunk_size,omitempty"`  // 现在的片大小（自适应；续传时从它起步）
	RateBPS    int64  `json:"rate_bps,omitempty"`    // 最近几片的实测速率（字节/秒）；还没测到时没有
	ETASeconds int64  `json:"eta_seconds,omitempty"` // 按这个速率传完剩下的（全部文件）约要几秒；没在跑时没有
	Note       string `json:"note,omitempty"`        // 在跑时的短状态：线路较慢已改用小片、断开了正在接着传
}

// Engine 跑上传任务。TaskDir 为空时用 os.UserCacheDir()/arrisctl/tasks。
type Engine struct {
	Client  *client.Client
	TaskDir string
	Sleep   func(ctx context.Context, d time.Duration) error
	Now     func() time.Time
	// MinRateWindow 是平台判最低速率的时间窗（internal/submissions 的 ChunkIdle：每个时间窗要收满 320 KiB），挑片大小按它算；
	// 0 = 10 秒。只在测试里改（配合假平台缩短时间）。
	MinRateWindow time.Duration

	mu      sync.Mutex
	running map[string]*runHandle // 本进程里在跑的任务
	subs    map[int64]string      // 本进程里每份提交在跑的任务
	saveMu  sync.Mutex
}

// runHandle 是本进程里一个在跑的任务：cancelled 是 Cancel 要求的（Run 退出时记成已取消），done 在 Run 退出后关上。
type runHandle struct {
	cancel    context.CancelFunc
	done      chan struct{}
	cancelled bool
	sub       int64
	nonce     string // 这一次拿到的锁（release 只删它）
}

// ErrCancelled：任务已经取消。取消是终态：不再写别的状态，不能续传。
var ErrCancelled = errors.New("任务已经取消，不能再改、不能续传")

// BusyError：这份提交已经有一个上传任务在跑（本进程或别的进程）；TaskID 是那个任务。
type BusyError struct{ TaskID string }

func (e *BusyError) Error() string {
	return "这份提交已经有一个上传任务在跑：" + e.TaskID
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) rateWindow() time.Duration {
	if e.MinRateWindow > 0 {
		return e.MinRateWindow
	}
	return defaultRateWindow
}

func (e *Engine) dir() (string, error) {
	if e.TaskDir != "" {
		return e.TaskDir, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "arrisctl", "tasks"), nil
}

// NewTask 建一个任务：只收 scan 列出、本地检查合格、内容没变的文件（按路径 + SHA-256；文件在扫描之后被改了就拒绝，要求
// 重扫）。only 为空时收全部能传的。existing 是提交里已有的文件：同一用途、同一内容（SHA-256；宣传图还要同一图位）的不重复传，
// 记进 Skipped；这次要传的里面同样的也只留一份。这份提交已经有任务在跑时返回 *BusyError（带那个任务的编号）。
func (e *Engine) NewTask(scan *ScanResult, submissionID int64, only []string, existing []client.File) (*Task, error) {
	if id, ok := e.ActiveTask(submissionID); ok {
		return nil, &BusyError{TaskID: id}
	}
	byPath := map[string]ScanFile{}
	for _, f := range scan.Files {
		byPath[f.Path] = f
	}
	var pick []ScanFile
	if len(only) == 0 {
		for _, f := range scan.Files {
			if f.Uploadable() {
				pick = append(pick, f)
			}
		}
	}
	for _, p := range only {
		f, ok := byPath[p]
		switch {
		case !ok:
			return nil, fmt.Errorf("%s 不在扫描结果里（只传 scan 列出的文件）", p)
		case !f.Uploadable():
			return nil, fmt.Errorf("%s 不能传：%s", p, cmpText(f.Problem, "不是要传的文件"))
		}
		pick = append(pick, f)
	}
	t := &Task{ID: newTaskID(), BaseURL: e.Client.BaseURL(), SubmissionID: submissionID, Dir: scan.Dir, State: TaskPaused, Skipped: []Skipped{}}
	have := map[string]bool{}
	for _, f := range existing {
		have[contentKey(f.Role, f.Slot, f.SHA256)] = true
	}
	for _, f := range pick {
		key := contentKey(f.Role, f.Slot, f.SHA256)
		if have[key] {
			t.Skipped = append(t.Skipped, Skipped{Path: f.Path, Reason: "已在提交里（同一用途、同一内容）"})
			continue
		}
		have[key] = true
		if err := verify(scan.Dir, f.Path, f.SHA256); err != nil {
			return nil, err
		}
		t.Files = append(t.Files, TaskFile{Path: f.Path, SHA256: f.SHA256, Size: f.Size, Role: f.Role, Slot: f.Slot, State: FileWaiting})
	}
	if len(t.Files) == 0 && len(t.Skipped) == 0 {
		return nil, errors.New("没有要传的文件")
	}
	if len(t.Files) == 0 {
		t.State = TaskDone
	}
	return t, e.save(t)
}

// contentKey 是"同一份文件"的身份：用途、图位（宣传图类的）、SHA-256。
func contentKey(role string, slot *int, sha string) string {
	k := role + " " + sha
	if slot != nil {
		k += " " + fmt.Sprint(*slot)
	}
	return k
}

func cmpText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func newTaskID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "t" + hex.EncodeToString(b[:])
}

// verify 核对文件的内容和扫描时一样。
func verify(dir, rel, want string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return fmt.Errorf("%s 打不开", rel)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return fmt.Errorf("%s 在扫描之后改过了：请重新 scan", rel)
	}
	return nil
}

func validTaskID(id string) bool {
	if len(id) != 17 || id[0] != 't' {
		return false
	}
	_, err := hex.DecodeString(id[1:])
	return err == nil
}

// Load 读一个任务（只读）。
func (e *Engine) Load(id string) (*Task, error) {
	if !validTaskID(id) {
		return nil, errors.New("任务编号不对")
	}
	d, err := e.dir()
	if err != nil {
		return nil, err
	}
	// Windows 上后台正在换任务文件（写临时文件再改名）的那一刻读，可能碰到共享冲突或者一瞬间读不到：等一下再读几次。
	var data []byte
	for attempt := 0; ; attempt++ {
		data, err = os.ReadFile(filepath.Join(d, id+".json"))
		if err == nil || attempt == 9 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return nil, fmt.Errorf("没有任务 %s", id)
	}
	var t Task
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("任务 %s 的文件坏了", id)
	}
	if cancelMarked(d, id) {
		t.State = TaskCancelled
	}
	return &t, nil
}

// 取消的标记：任务目录里的 <任务>.cancelled，取消时先建它、从不删。有它的任务就是已取消（Load 照它说），不论任务文件里写的是
// 什么：另一个进程"读到还没取消 → 写临时文件 → 改名"的中间被取消，它改名盖掉的已取消也作数（评审复查的跨进程窗口）。
func cancelMarkPath(d, id string) string { return filepath.Join(d, id+".cancelled") }

func cancelMarked(d, id string) bool {
	_, err := os.Stat(cancelMarkPath(d, id))
	return err == nil
}

// save 存任务文件：已经取消了的（有取消的标记），除了已取消不再写别的（ErrCancelled）：取消是终态，后台的 goroutine、别的进程
// 都改不回来。写已取消时先建取消的标记。存的同时推一下这份提交的锁文件的心跳。
func (e *Engine) save(t *Task) error {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	d, err := e.dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	if t.State == TaskCancelled {
		if err := os.WriteFile(cancelMarkPath(d, t.ID), nil, 0o600); err != nil {
			return err
		}
	} else if cancelMarked(d, t.ID) {
		return ErrCancelled
	}
	t.UpdatedAt = e.now().Format(time.RFC3339)
	data, _ := json.MarshalIndent(t, "", "  ")
	tmp := filepath.Join(d, t.ID+".json.tmp-"+randomHex(4))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ { // 有人正在读时 Windows 上改名会失败：等一下再试
		err = os.Rename(tmp, filepath.Join(d, t.ID+".json"))
		if err == nil || attempt == 9 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	if err == nil && e.Running(t.ID) {
		_ = os.Chtimes(e.lockPath(d, t.SubmissionID), time.Now(), time.Now())
	}
	return err
}

// prepare 是跑一个任务之前的核对：已取消的不能续传；传完的不用再跑；地址要对得上。
func (e *Engine) prepare(id string) (*Task, error) {
	t, err := e.Load(id)
	if err != nil {
		return nil, err
	}
	switch {
	case t.State == TaskCancelled:
		return t, ErrCancelled
	case t.BaseURL != e.Client.BaseURL():
		return t, errors.New("任务是另一个平台地址的")
	}
	return t, nil
}

// claim 拿这份提交的锁，拿到之后重读任务文件：拿锁之前读的可能已经旧了（别的进程刚把它传完、取消了，或者传到了一半）。
// 重读发现已取消回 ErrCancelled、已传完回 h 为 nil，这两种都已经放掉了锁。
func (e *Engine) claim(t *Task) (*Task, *runHandle, error) {
	h, err := e.acquire(t)
	if err != nil {
		return t, nil, err
	}
	fresh, err := e.prepare(t.ID)
	if err != nil || fresh.State == TaskDone {
		e.release(t, h)
		if fresh == nil {
			fresh = t
		}
		return fresh, nil, err
	}
	return fresh, h, nil
}

// Start 在后台跑任务，立即返回；用 Load 查进度、Cancel 取消。done 不为 nil 时跑完（不论结果）调它。这份提交已有任务在跑时
// 返回 *BusyError。
func (e *Engine) Start(id string, done func(*Task, error)) error {
	t, err := e.prepare(id)
	if err != nil {
		return err
	}
	if t.State == TaskDone {
		if done != nil {
			go done(t, nil)
		}
		return nil
	}
	t, h, err := e.claim(t)
	if err != nil {
		return err
	}
	if h == nil { // 拿锁之前别的进程刚把它传完
		if done != nil {
			go done(t, nil)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		t, err := e.runLocked(ctx, t, h)
		cancel()
		e.release(t, h)
		if done != nil {
			done(t, err)
		}
	}()
	return nil
}

// StopAll 让后台在跑的任务都停下（记成 paused，下次接着传）：服务退出时用。
func (e *Engine) StopAll() {
	e.mu.Lock()
	var dones []chan struct{}
	for _, h := range e.running {
		if h.cancel != nil {
			h.cancel()
		}
		dones = append(dones, h.done)
	}
	e.mu.Unlock()
	for _, d := range dones {
		select {
		case <-d:
		case <-time.After(5 * time.Second):
		}
	}
}

// Running：任务此刻在本进程的后台跑。
func (e *Engine) Running(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.running[id]
	return ok
}

// Cancel 取消任务（终态）：本进程在跑的，要求后台停下并等它停好，由它放弃正在传的会话、记成已取消；没在本进程跑的，直接放弃
// 会话、记成已取消（别的进程在跑时，它下一次存任务文件就会发现已取消而停下）。已经传完的照旧是传完。
func (e *Engine) Cancel(ctx context.Context, id string) (*Task, error) {
	e.mu.Lock()
	h := e.running[id]
	if h != nil {
		h.cancelled = true
		if h.cancel != nil {
			h.cancel()
		}
	}
	e.mu.Unlock()
	if h != nil {
		select {
		case <-h.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return e.Load(id)
	}
	t, err := e.Load(id)
	if err != nil || t.State == TaskDone || t.State == TaskCancelled {
		return t, err
	}
	e.abandon(ctx, t)
	t.State = TaskCancelled
	return t, e.save(t)
}

// abandon 放弃任务里还开着的上传会话。
func (e *Engine) abandon(ctx context.Context, t *Task) {
	for i := range t.Files {
		f := &t.Files[i]
		if f.State == FileUploading && f.UploadID != "" {
			_ = e.Client.AbandonUpload(context.WithoutCancel(ctx), f.UploadID)
			f.State, f.UploadID, f.Received = FileWaiting, "", 0
		}
	}
}

// Run 在前台跑（或接着跑）一个任务（命令行用）：拿这份提交的锁，跑到传完、被拒、停下或被取消。一片没传上去（被断开、网络、
// 超时、5xx）自己接着传；片已经最小还一直没有进展（*StallError）、或者 ctx 被取消时记成 paused，再 Run 一次从平台说的已收到处
// 接着传。已取消的不能续传（ErrCancelled）；这份提交已有任务在跑时 *BusyError。
func (e *Engine) Run(ctx context.Context, id string) (*Task, error) {
	t, err := e.prepare(id)
	if err != nil || t.State == TaskDone {
		return t, err
	}
	t, h, err := e.claim(t)
	if err != nil || h == nil {
		return t, err
	}
	ctx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	defer cancel()
	t, err = e.runLocked(ctx, t, h)
	e.release(t, h)
	return t, err
}

// runLocked 是拿着锁跑一个任务。
func (e *Engine) runLocked(ctx context.Context, t *Task, h *runHandle) (*Task, error) {
	cancelled := func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return h.cancelled
	}
	finishCancel := func() (*Task, error) {
		e.abandon(ctx, t)
		t.State, t.Error, t.ETASeconds, t.Note = TaskCancelled, "", 0, ""
		_ = e.save(t)
		return t, ErrCancelled
	}
	t.State, t.Error = TaskRunning, ""
	if errors.Is(e.save(t), ErrCancelled) {
		return finishCancel()
	}
	r := &uploadRun{sizer: newChunkSizer(t.ChunkSize, e.rateWindow())}
	for i := range t.Files {
		f := &t.Files[i]
		if f.State == FileDone || f.State == FileRejected {
			continue
		}
		err := e.runFile(ctx, t, f, r)
		switch {
		case err == nil:
			continue
		case errors.Is(err, ErrCancelled) || ctx.Err() != nil && cancelled():
			return finishCancel()
		case ctx.Err() != nil:
			t.State = TaskPaused
		case client.IsCode(err, "file_rejected"):
			f.State, f.Error = FileRejected, err.Error()
			if errors.Is(e.save(t), ErrCancelled) {
				return finishCancel()
			}
			continue
		default:
			t.State = TaskPaused
			var ae *client.APIError
			var stall *StallError // 一直没有进展而停下的都能续传（偏移对不上的那种也是 4xx）
			if !errors.As(err, &stall) && errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != 429 &&
				ae.Code != "upload_interrupted" {
				t.State = TaskFailed
			}
		}
		t.Error, t.ETASeconds, t.Note = err.Error(), 0, ""
		if errors.Is(e.save(t), ErrCancelled) {
			return finishCancel()
		}
		return t, err
	}
	t.State, t.ETASeconds, t.Note = TaskDone, 0, ""
	for _, f := range t.Files {
		if f.State == FileRejected {
			t.State, t.Error = TaskFailed, "有文件被平台拒收"
		}
	}
	if errors.Is(e.save(t), ErrCancelled) {
		return finishCancel()
	}
	return t, nil
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// uploadRun 是一次运行里的上传状态：片大小（各文件共用，同一条线路）和当前文件同一偏移上连续没传上去的次数。
type uploadRun struct {
	sizer *chunkSizer
	fails int  // 同一偏移上连续没传上去的次数（有进展就清零）
	stuck int  // 其中片已经是最小时的次数（偏移对不上的不论片大小都算）
	slow  bool // 这几次里有被按最低速率断开、超时的
	busy  int  // 平台忙（429 upload_busy），正在等的秒数；传成一片就清零
}

// progress 改了平台已收到的字节数：有进展就清掉连续失败的计数。
func (r *uploadRun) progress(f *TaskFile, received int64) {
	if received > f.Received {
		r.fails, r.stuck, r.slow = 0, 0, false
	}
	f.Received = received
}

// fill 把进度（片大小、速率、预计剩余、短状态）写进任务。
func (r *uploadRun) fill(t *Task, f *TaskFile) {
	t.ChunkSize, t.RateBPS, t.ETASeconds = r.sizer.size, 0, 0
	if rate := r.sizer.rate(); rate > 0 && !math.IsInf(rate, 1) {
		var left int64
		for _, x := range t.Files {
			if x.State != FileDone && x.State != FileRejected {
				left += x.Size - x.Received
			}
		}
		t.RateBPS, t.ETASeconds = int64(rate), int64(math.Ceil(float64(left)/rate))
	}
	switch {
	case r.busy > 0:
		t.Note = fmt.Sprintf("平台正忙，%d 秒后接着传", r.busy)
	case r.fails > 0:
		t.Note = fmt.Sprintf("断开了，从 %s 处接着传（第 %d 次）", ByteText(f.Received), r.fails)
	case r.sizer.size < r.sizer.max:
		t.Note = "线路较慢，已改用 " + ByteText(r.sizer.size) + " 的片"
	default:
		t.Note = ""
	}
}

// saveRun 带上进度存任务文件。
func (e *Engine) saveRun(t *Task, f *TaskFile, r *uploadRun) error {
	r.fill(t, f)
	return e.save(t)
}

// retry 记下一次没传上去（cause）：shrink 时下一片减半（线路的问题）；片已经是最小（偏移对不上这类不是线路的问题，不论片大小）、
// 同一偏移上连续 maxStuck 次没有进展时返回 *StallError；否则存一下进度（短状态写着断开了、第几次；顺带推锁的心跳）、等一会儿
// （retryWait），由调用方问平台已收到多少再接着传。
func (e *Engine) retry(ctx context.Context, t *Task, f *TaskFile, r *uploadRun, cause error, shrink bool) error {
	atMin := r.sizer.size == r.sizer.min
	if shrink {
		r.sizer.shrink()
	}
	r.fails++
	r.slow = r.slow || slowSign(cause)
	if atMin || !shrink {
		r.stuck++
	}
	if r.stuck >= maxStuck {
		return &StallError{Slow: r.slow, Offset: f.Received, Tries: r.stuck, Chunk: r.sizer.size, Window: r.sizer.window,
			Need: r.sizer.need(r.sizer.size), Rate: r.sizer.rate(), Last: cause}
	}
	if err := e.saveRun(t, f, r); errors.Is(err, ErrCancelled) {
		return err
	}
	return e.sleep(ctx, retryWait(r.fails))
}

// runFile 传一个文件：建会话（或问已有会话收到多少）、一片一片传、结束。
func (e *Engine) runFile(ctx context.Context, t *Task, f *TaskFile, r *uploadRun) error {
	if err := verify(t.Dir, f.Path, f.SHA256); err != nil {
		return err
	}
	// 提交里已经有同一用途、同一内容的（别的任务、网页上传的）：不再传，直接记成传完（详情插图按内容去重）。
	if sub, err := e.Client.Get(ctx, t.SubmissionID); err == nil {
		for _, have := range sub.Files {
			if contentKey(have.Role, have.Slot, have.SHA256) == contentKey(f.Role, f.Slot, f.SHA256) {
				if f.UploadID != "" {
					_ = e.Client.AbandonUpload(ctx, f.UploadID)
				}
				f.FileID, f.State, f.UploadID = have.ID, FileDone, ""
				return e.save(t)
			}
		}
	}
	root, err := os.OpenRoot(t.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	fh, err := root.Open(f.Path)
	if err != nil {
		return err
	}
	defer fh.Close()
	if f.UploadID != "" {
		u, err := e.Client.UploadStatus(ctx, f.UploadID)
		switch {
		case err == nil:
			f.Received = u.Received
			r.sizer.limit(u.ChunkSize, u.MaxChunkSize)
		case client.IsCode(err, "upload_expired") || client.IsCode(err, "not_found") || client.IsCode(err, "upload_lost"):
			f.UploadID, f.Received = "", 0
		default:
			return err
		}
	}
	if f.UploadID == "" {
		u, err := e.Client.BeginUpload(ctx, t.SubmissionID, client.BeginUploadInput{Role: f.Role, Slot: f.Slot, Name: path.Base(f.Path),
			Size: f.Size, SHA256: f.SHA256})
		if err != nil {
			return err
		}
		f.UploadID, f.Received, f.State = u.UploadID, u.Received, FileUploading
		r.sizer.limit(u.ChunkSize, u.MaxChunkSize)
		if err := e.saveRun(t, f, r); errors.Is(err, ErrCancelled) {
			return err
		}
	}
	r.fails, r.stuck, r.slow = 0, 0, false
	buf := make([]byte, r.sizer.max)
	ask := false // 先问平台已收到多少再传
	for ask || f.Received < f.Size {
		if ask {
			u, err := e.Client.UploadStatus(ctx, f.UploadID)
			switch {
			case err == nil:
				ask = false
				r.progress(f, u.Received)
				if err := e.saveRun(t, f, r); errors.Is(err, ErrCancelled) {
					return err
				}
			case retryable(ctx, err):
				if err := e.retry(ctx, t, f, r, err, true); err != nil {
					return err
				}
			default:
				return err
			}
			continue
		}
		n, err := fh.ReadAt(buf[:min(r.sizer.size, f.Size-f.Received)], f.Received)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		start := e.now()
		got, err := e.Client.PutChunk(ctx, f.UploadID, f.Received, buf[:n])
		var ae *client.APIError
		switch {
		case err == nil:
			r.sizer.ok(int64(n), e.now().Sub(start))
			r.busy = 0
			r.progress(f, got)
			if err := e.saveRun(t, f, r); errors.Is(err, ErrCancelled) {
				return err
			}
		case client.IsCode(err, "upload_busy") && errors.As(err, &ae):
			// 平台忙（全站同时传的人多）：按它说的等，不算失败、不缩片；等之前存一下（短状态写着在等，顺带推锁的心跳——一直忙的时候
			// 锁不会因为没有心跳被别的进程收回）。
			r.busy = max(ae.RetryAfter, 1)
			if err := e.saveRun(t, f, r); errors.Is(err, ErrCancelled) {
				return err
			}
			if err := e.sleep(ctx, time.Duration(r.busy)*time.Second); err != nil {
				return err
			}
		case client.IsCode(err, "upload_offset"):
			// 偏移对不上：问平台收到多少再接着传。问来的和原来一样、又对不上（平台自相矛盾）时不能来回空打：算一次没有进展，
			// 走退避，连续 maxStuck 次停下。
			if err := e.retry(ctx, t, f, r, err, false); err != nil {
				return err
			}
			ask = true
		case retryable(ctx, err):
			if err := e.retry(ctx, t, f, r, err, true); err != nil {
				return err
			}
			ask = true
		default:
			return err
		}
	}
	file, err := e.Client.CompleteUpload(ctx, f.UploadID)
	if err != nil {
		return err
	}
	f.FileID, f.State = file.ID, FileDone
	return e.saveRun(t, f, r)
}
