package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// 同一个机器人（AppID）同时只许一个探测在跑：两个探测各自预扣会话、各自往群里发，配额和条数都会失控。
// 数据目录里放一个独占创建的锁文件，里面写进程号、开始时刻和一个随机标记。只有记录的进程确实不在了，才当是异常退出
// 留下的、接管它；释放时核对锁里的内容还是自己的才删（不会删掉别人接管之后的锁）。
// 锁在数据目录里：换一个 --data 文件夹不受它限制（帮助文字里写明了）。

type lockInfo struct {
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Nonce   string    `json:"nonce"`
}

var errLocked = errors.New("另一个探测正在运行")

func lockPath(dir, appID string) string {
	sum := sha256.Sum256([]byte("qqprobe\x00" + appID))
	return filepath.Join(dir, "qqprobe-"+hex.EncodeToString(sum[:6])+".lock")
}

// acquireLock 拿锁。拿不到时返回 errLocked 和持锁的进程信息。
func acquireLock(dir, appID string, now time.Time) (release func(), holder lockInfo, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, lockInfo{}, err
	}
	path := lockPath(dir, appID)
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	mine := lockInfo{PID: os.Getpid(), Started: now, Nonce: hex.EncodeToString(nonce)}
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			data, _ := json.Marshal(mine)
			_, werr := f.Write(data)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				_ = os.Remove(path)
				return nil, lockInfo{}, errors.Join(werr, cerr)
			}
			return func() { releaseLock(path, mine) }, lockInfo{}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, lockInfo{}, err
		}
		holder, stale := readLock(path, now)
		if !stale || attempt > 0 {
			return nil, holder, errLocked
		}
		_ = os.Remove(path) // 记录的进程已经不在：异常退出留下的，接管
	}
	return nil, lockInfo{}, errLocked
}

// releaseLock 只删自己的锁（内容还是自己写的那份）。
func releaseLock(path string, mine lockInfo) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cur lockInfo
	if json.Unmarshal(data, &cur) == nil && cur.PID == mine.PID && cur.Nonce == mine.Nonce && cur.Started.Equal(mine.Started) {
		_ = os.Remove(path)
	}
}

// readLock 读锁文件，判断是不是陈旧的：只有记录的进程确实不在了才算；内容坏了（写到一半崩了）而且文件已经放了一分钟以上
// 也算（读不出进程号，没法核对）。
func readLock(path string, now time.Time) (lockInfo, bool) {
	var info lockInfo
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &info) != nil || info.PID <= 0 {
		st, serr := os.Stat(path)
		return info, serr == nil && now.Sub(st.ModTime()) > time.Minute
	}
	return info, !processAlive(info.PID)
}

// processAlive：Windows 上 FindProcess 打不开不存在的进程；别的系统发信号 0 试一下。
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		_ = p.Release()
		return true
	}
	return p.Signal(syscall.Signal(0)) == nil
}
