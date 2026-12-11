package localpack

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// 每份提交同一时间只有一个上传任务：本进程里登记（Engine.subs），跨进程靠任务目录里的锁文件 sub-<提交>.lock。
//
//   - 建锁：先在同目录写好一个随机名的临时文件，再用 os.Link 挂到锁的名字上——挂上去的那一刻内容就是完整的，别的进程读不到
//     "建了、还没写内容"的空锁（偶发失败 TestTwoProcessesOneTask 的原因：原来是 O_EXCL 建空文件再写，另一个进程恰好在中间读到
//     空的锁，当成坏了删掉、自己也建了一把，两个进程同时传同一份提交，后建的上传会话把先建的顶掉，先传的那个拿到 404）。
//     文件系统不支持硬链接时退回 O_EXCL 建文件再写；这时读到"读不懂、刚建不久"的锁当成有人正在写，等一下再看，不收回。
//   - 心跳：存任务文件时推一下锁的修改时间。超过 lockStale 没有心跳、或者修改时间比现在晚 lockStale 以上（时钟往回调过）的锁
//     算持有者没了，可以收回。
//   - 收回：把锁改名挪到一个随机名下，读一下挪走的是不是刚才看到的那一把（锁里有每把不同的 nonce）；是就删掉，不是（别人刚好
//     收回了、建了新的）就挂回去，当作正在跑。
//   - 释放：只删自己那一把（nonce 对得上）。

// lockStale：锁文件多久没有心跳（每存一次任务文件推一次）算持有者没了、可以收回。
const lockStale = 2 * time.Minute

// lockWriting：读不懂的锁刚建多久之内当成持有者正在写内容（不收回、等一下再看）。
const lockWriting = 5 * time.Second

type lockInfo struct {
	Task    string `json:"task"`
	PID     int    `json:"pid"`
	Started int64  `json:"started"`
	Nonce   string `json:"nonce,omitempty"` // 每把锁不同：收回时核对挪走的是不是看到的那一把、释放时只删自己的
}

// 锁文件的样子。
const (
	lockFree   = iota // 没有
	lockHeld          // 有人持着（有心跳、读得懂）
	lockOrphan        // 持有者没了，可以收回
	lockBusy          // 一时说不准（刚建、还读不懂；或者一时读不了）：等一下再看
)

func (e *Engine) lockPath(dir string, sub int64) string {
	return filepath.Join(dir, fmt.Sprintf("sub-%d.lock", sub))
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// inspectLock 看锁文件 p：返回状态、读到的内容（收回时核对用）和锁的信息。
func inspectLock(p string) (int, []byte, lockInfo) {
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return lockFree, nil, lockInfo{}
	}
	if err != nil {
		return lockBusy, nil, lockInfo{}
	}
	age := time.Since(st.ModTime())
	stale := age > lockStale || age < -lockStale
	data, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return lockFree, nil, lockInfo{}
	case err != nil:
		return lockBusy, nil, lockInfo{}
	}
	var l lockInfo
	if json.Unmarshal(data, &l) != nil || !validTaskID(l.Task) {
		if stale || age > lockWriting {
			return lockOrphan, data, lockInfo{}
		}
		return lockBusy, data, lockInfo{}
	}
	if stale {
		return lockOrphan, data, l
	}
	return lockHeld, data, l
}

// readLock 读一份提交的锁文件：有人持着时 ok 为真。一时说不准（刚建、还读不懂）时等一下再看，最多 lockWriting。
func (e *Engine) readLock(sub int64) (lockInfo, bool) {
	d, err := e.dir()
	if err != nil {
		return lockInfo{}, false
	}
	p := e.lockPath(d, sub)
	for deadline := time.Now().Add(lockWriting); ; time.Sleep(10 * time.Millisecond) {
		state, _, l := inspectLock(p)
		if state != lockBusy || time.Now().After(deadline) {
			return l, state == lockHeld
		}
	}
}

// ActiveTask 是这份提交此刻在跑的上传任务（本进程里的，或者别的进程持着锁的）。
func (e *Engine) ActiveTask(sub int64) (string, bool) {
	e.mu.Lock()
	id, ok := e.subs[sub]
	e.mu.Unlock()
	if ok {
		return id, true
	}
	if l, ok := e.readLock(sub); ok {
		return l.Task, true
	}
	return "", false
}

// createLock 建锁文件 p，内容 data：写好临时文件再挂上去（见文件开头）。已经有了时返回 fs.ErrExist。
func createLock(p string, data []byte) error {
	tmp := p + ".new-" + randomHex(8)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	err := os.Link(tmp, p)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	// 不支持硬链接：O_EXCL 建了再写（读的一方见 inspectLock 的"刚建、还读不懂"）。
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(p)
	}
	return werr
}

// reclaimLock 收回持有者没了的锁 p（seen 是刚才看到的内容）：挪到随机名下，核对挪走的就是它才删；挪走的是别人刚建的新锁就挂回去。
func reclaimLock(p string, seen []byte) {
	moved := p + ".old-" + randomHex(8)
	if err := os.Rename(p, moved); err != nil {
		return // 已经被别人收回了，或者一时挪不动：回头再看
	}
	if got, err := os.ReadFile(moved); err != nil || !bytes.Equal(got, seen) {
		_ = os.Link(moved, p) // 挂回去；这时又有了一把（第三个进程刚建的）就算了，交给它
	}
	_ = os.Remove(moved)
}

// acquire 登记一个要跑的任务：本进程里这份提交已有任务在跑、或别的进程持着锁（还有心跳）时返回 *BusyError；没有心跳的收回。
func (e *Engine) acquire(t *Task) (*runHandle, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running == nil {
		e.running, e.subs = map[string]*runHandle{}, map[int64]string{}
	}
	if id, ok := e.subs[t.SubmissionID]; ok {
		return nil, &BusyError{TaskID: id}
	}
	d, err := e.dir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return nil, err
	}
	p := e.lockPath(d, t.SubmissionID)
	nonce := randomHex(16)
	data, _ := json.Marshal(lockInfo{Task: t.ID, PID: os.Getpid(), Started: time.Now().Unix(), Nonce: nonce})
	deadline := time.Now().Add(lockWriting + time.Second)
	for {
		err := createLock(p, data)
		if err == nil {
			break
		}
		state, seen, l := inspectLock(p)
		switch {
		case state == lockHeld:
			return nil, &BusyError{TaskID: l.Task}
		case time.Now().After(deadline):
			return nil, fmt.Errorf("拿不到这份提交的上传锁：%v", err)
		case state == lockOrphan:
			reclaimLock(p, seen)
		default: // 刚建还读不懂、一时读不了、刚被删掉：等一下再看
			time.Sleep(10 * time.Millisecond)
		}
	}
	h := &runHandle{done: make(chan struct{}), sub: t.SubmissionID, nonce: nonce}
	e.running[t.ID], e.subs[t.SubmissionID] = h, t.ID
	return h, nil
}

// release 撤掉登记、删掉自己的锁文件（nonce 对得上的那一把）。
func (e *Engine) release(t *Task, h *runHandle) {
	e.mu.Lock()
	delete(e.running, t.ID)
	if e.subs[t.SubmissionID] == t.ID {
		delete(e.subs, t.SubmissionID)
	}
	e.mu.Unlock()
	if d, err := e.dir(); err == nil {
		p := e.lockPath(d, t.SubmissionID)
		var l lockInfo
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &l) == nil && l.Task == t.ID && l.Nonce == h.nonce {
			_ = os.Remove(p)
		}
	}
	close(h.done)
}
