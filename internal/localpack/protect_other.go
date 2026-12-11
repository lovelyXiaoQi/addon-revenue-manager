//go:build !windows

package localpack

import "os"

// 别的系统上令牌存成只有本人能读写的文件（0600，SaveCreds 写的），内容不另加密。

func protect(plain []byte) ([]byte, error) { return append([]byte(nil), plain...), nil }

func unprotect(sealed []byte) ([]byte, error) { return append([]byte(nil), sealed...), nil }

// fixPerms 把令牌文件改回只有本人能读写（0600）；改了返回真。
func fixPerms(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() == 0o600 {
		return false
	}
	return os.Chmod(path, 0o600) == nil
}
