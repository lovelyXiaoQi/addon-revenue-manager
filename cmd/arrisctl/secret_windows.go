//go:build windows

package main

import (
	"bufio"
	"os"
	"syscall"
	"unsafe"
)

// readSecretLine 关掉控制台回显读一行（Windows：SetConsoleMode 去掉 ENABLE_ECHO_INPUT）。
func readSecretLine() (string, error) {
	k := syscall.NewLazyDLL("kernel32.dll")
	get, set := k.NewProc("GetConsoleMode"), k.NewProc("SetConsoleMode")
	h := uintptr(syscall.Stdin)
	var mode uint32
	if r, _, _ := get.Call(h, uintptr(unsafe.Pointer(&mode))); r != 0 {
		set.Call(h, uintptr(mode&^0x4))
		defer set.Call(h, uintptr(mode))
	}
	return bufio.NewReader(os.Stdin).ReadString('\n')
}
