//go:build !windows

package main

import (
	"bufio"
	"os"
	"os/exec"
)

// readSecretLine 关掉终端回显读一行（stty -echo）。
func readSecretLine() (string, error) {
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	if off.Run() == nil {
		defer func() {
			on := exec.Command("stty", "echo")
			on.Stdin = os.Stdin
			_ = on.Run()
		}()
	}
	return bufio.NewReader(os.Stdin).ReadString('\n')
}
