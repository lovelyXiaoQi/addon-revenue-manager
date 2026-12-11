//go:build windows

package fileacl

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// allowed 读出 path 的 DACL：是不是受保护的（不继承），以及允许访问的条目各给了哪个 SID、带不带继承标记。
func allowed(t *testing.T, path string) (protected bool, sids []string, inheritable []bool) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("第 %d 条不是允许访问的条目：类型 %d", i, ace.Header.AceType)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
		inheritable = append(inheritable, ace.Header.AceFlags&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) != 0)
	}
	return control&windows.SE_DACL_PROTECTED != 0, sids, inheritable
}

func wantOnlyUserAndSystem(t *testing.T, path string, wantInherit bool) {
	t.Helper()
	user, system, err := sids()
	if err != nil {
		t.Fatal(err)
	}
	protected, got, inherit := allowed(t, path)
	if !protected {
		t.Fatalf("%s 的 DACL 还在继承上级的", path)
	}
	want := map[string]bool{user.String(): true, system.String(): true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] || got[0] == got[1] {
		t.Fatalf("%s 允许访问的是 %v，应该正好是当前用户 %s 和 SYSTEM %s", path, got, user, system)
	}
	for i, in := range inherit {
		if in != wantInherit {
			t.Fatalf("%s 第 %d 条的继承标记是 %v，应为 %v", path, i, in, wantInherit)
		}
	}
	if loose, err := Loose(path); err != nil || loose {
		t.Fatalf("收紧之后 Loose = %v, %v，应为 false", loose, err)
	}
}

func TestRestrictFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	if err := os.WriteFile(path, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 临时目录里新建的文件继承上级的条目（至少还有 Administrators）：算放宽。
	if loose, err := Loose(path); err != nil || !loose {
		t.Fatalf("刚建的文件 Loose = %v, %v，应为 true", loose, err)
	}
	if err := Restrict(path, false); err != nil {
		t.Fatal(err)
	}
	wantOnlyUserAndSystem(t, path, false)
	// 收紧之后自己照样能读写。
	if err := os.WriteFile(path, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "key" {
		t.Fatalf("收紧之后读回 %q, %v", b, err)
	}
}

func TestRestrictDirIsInherited(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "arris-data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Restrict(dir, true); err != nil {
		t.Fatal(err)
	}
	wantOnlyUserAndSystem(t, dir, true)
	// 目录里以后新建的文件只继承这两条。
	child := filepath.Join(dir, "arris.db")
	if err := os.WriteFile(child, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, got, _ := allowed(t, child)
	user, system, _ := sids()
	want := map[string]bool{user.String(): true, system.String(): true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] {
		t.Fatalf("目录里新建的文件允许访问的是 %v，应该只有当前用户和 SYSTEM", got)
	}
}

// 受保护、但多给了 Everyone 读的：算放宽，收紧之后去掉。
func TestLooseExtraEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	if err := os.WriteFile(path, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restrict(path, false); err != nil {
		t.Fatal(err)
	}
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(everyone)},
	}}, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if loose, err := Loose(path); err != nil || !loose {
		t.Fatalf("多给了 Everyone 的 Loose = %v, %v，应为 true", loose, err)
	}
	if err := Restrict(path, false); err != nil {
		t.Fatal(err)
	}
	wantOnlyUserAndSystem(t, path, false)
}
