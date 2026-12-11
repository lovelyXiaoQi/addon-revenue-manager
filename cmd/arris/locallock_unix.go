//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// lockFile 拿 f 的独占 flock，不等：别人拿着时返回 errDataDirBusy。
func lockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errDataDirBusy
	}
	return err
}
