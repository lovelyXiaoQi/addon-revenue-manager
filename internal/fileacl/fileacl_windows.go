//go:build windows

package fileacl

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

const restrictedTo = "当前用户和 SYSTEM"

// fileAllAccess 是 FILE_ALL_ACCESS（x/sys 里没有这个常量）。用具体的权限而不是 GENERIC_ALL：目录上带继承的 GENERIC_ALL
// 会被系统拆成两条（一条管目录自己、一条只给里面的继承），具体的权限一条就够。
const fileAllAccess = 0x001F01FF

// Restrict 给 path 设一条显式的 DACL：只允许当前用户和 SYSTEM（完全控制），去掉从上级继承来的条目。dir 为真时这两条也让
// 目录里以后新建的文件、子目录继承。
func Restrict(path string, dir bool) error {
	user, system, err := sids()
	if err != nil {
		return err
	}
	inherit := uint32(windows.NO_INHERITANCE)
	if dir {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	entry := func(sid *windows.SID, kind windows.TRUSTEE_TYPE) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: fileAllAccess,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       inherit,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  kind,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		}
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		entry(user, windows.TRUSTEE_IS_USER),
		entry(system, windows.TRUSTEE_IS_WELL_KNOWN_GROUP),
	}, nil)
	if err != nil {
		return err
	}
	// PROTECTED：不再继承上级目录的条目（原来继承来的一并去掉）。
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// Loose 说 path 的访问控制是不是比 Restrict 设的宽：DACL 还在继承上级的、没有 DACL（谁都能访问），或者有允许当前用户和
// SYSTEM 以外的账号、组访问的条目。拒绝访问的条目不算放宽；认不出的条目类型按放宽算。
func Loose(path string) (bool, error) {
	user, system, err := sids()
	if err != nil {
		return false, err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	control, _, err := sd.Control()
	if err != nil {
		return false, err
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return true, nil
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || err == nil && dacl == nil {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false, err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.Equals(user) && !sid.Equals(system) {
				return true, nil
			}
		default:
			return true, nil
		}
	}
	return false, nil
}

// sids 是当前进程的用户和 SYSTEM 的 SID。
func sids() (user, system *windows.SID, err error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, err
	}
	if user, err = tu.User.Sid.Copy(); err != nil {
		return nil, nil, err
	}
	if system, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid); err != nil {
		return nil, nil, err
	}
	return user, system, nil
}
