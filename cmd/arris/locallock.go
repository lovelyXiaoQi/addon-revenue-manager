package main

import (
	"errors"
	"os"
	"path/filepath"
)

// localLockName 是数据目录里的锁文件：arris local 和 arris local user 拿着它的独占锁，同一个数据目录同时只有一个在用。
const localLockName = "local.lock"

// errDataDirBusy：数据目录的锁在别的进程手里。
var errDataDirBusy = errors.New("数据目录正被别的进程用着")

// lockDataDir 拿数据目录 dir 里锁文件的独占锁，不等。锁一直拿到返回的文件关掉为止；用的是操作系统的锁（Unix 的 flock、
// Windows 的 LockFileEx），进程退出、被杀的时候随之释放，不靠 PID 文件判断。别人拿着时返回 errDataDirBusy。
// dir 要已经存在。
func lockDataDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, localLockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
