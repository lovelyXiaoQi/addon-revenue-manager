//go:build windows

package localpack

import (
	"errors"
	"syscall"
	"unsafe"
)

// Windows 上令牌用 DPAPI（CryptProtectData，当前用户的密钥）加密后存盘：直接调 crypt32.dll，不加依赖。

var (
	crypt32              = syscall.NewLazyDLL("crypt32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procProtectData      = crypt32.NewProc("CryptProtectData")
	procUnprotectData    = crypt32.NewProc("CryptUnprotectData")
	procLocalFree        = kernel32.NewProc("LocalFree")
	errDPAPI             = errors.New("DPAPI 失败")
	cryptprotectUIForbid = uintptr(0x1)
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func newBlob(d []byte) *dataBlob {
	if len(d) == 0 {
		return &dataBlob{}
	}
	return &dataBlob{cbData: uint32(len(d)), pbData: &d[0]}
}

func (b *dataBlob) bytes() []byte {
	if b.pbData == nil {
		return nil
	}
	out := make([]byte, b.cbData)
	copy(out, unsafe.Slice(b.pbData, b.cbData))
	return out
}

func protect(plain []byte) ([]byte, error) {
	var out dataBlob
	r, _, _ := procProtectData.Call(uintptr(unsafe.Pointer(newBlob(plain))), 0, 0, 0, 0, cryptprotectUIForbid, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, errDPAPI
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return out.bytes(), nil
}

func unprotect(sealed []byte) ([]byte, error) {
	var out dataBlob
	r, _, _ := procUnprotectData.Call(uintptr(unsafe.Pointer(newBlob(sealed))), 0, 0, 0, 0, cryptprotectUIForbid, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, errDPAPI
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return out.bytes(), nil
}

// fixPerms：Windows 上令牌是 DPAPI 加密的，不看文件权限。
func fixPerms(string) bool { return false }
