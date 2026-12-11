//go:build !windows

package fileacl

import "os"

const restrictedTo = "当前用户"

// Restrict 把 path 的权限设成只有属主能访问：文件 0600，dir 为真时 0700。
func Restrict(path string, dir bool) error {
	mode := os.FileMode(0o600)
	if dir {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}

// Loose 说 path 的权限是不是比 Restrict 设的宽：组或其他人有任何权限。
func Loose(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.Mode().Perm()&0o077 != 0, nil
}
