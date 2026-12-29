package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func stateHome() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
}

func currentSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}

func windowsPrivate(path string, user *windows.SID) bool {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace == nil {
			return false
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.IsValid() || (!sid.Equals(user) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
				return false
			}
		default:
			// Fail closed for access-control entry formats this CLI cannot verify.
			return false
		}
	}
	return true
}

func privateStateFile(path string, _ os.FileInfo) bool {
	user, err := currentSID()
	return err == nil && windowsPrivate(path, user)
}

func mkdirPrivate(path string, user *windows.SID) error {
	s := user.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + s + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + s + ")")
	if err != nil {
		return err
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs := windows.SecurityAttributes{SecurityDescriptor: sd}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	return windows.CreateDirectory(ptr, &attrs)
}

func stateDirectory(path string, create bool) error {
	home, err := stateHome()
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return errors.New("Windows state directory must be under the account's LocalAppData")
	}
	user, err := currentSID()
	if err != nil {
		return err
	}
	// Check each path from the actual OS account folder, not an environment-
	// supplied APPDATA root. A private leaf alone does not protect against replacement.
	if !windowsPrivate(home, user) {
		return errors.New("Windows LocalAppData is not private")
	}
	dir := home
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = mkdirPrivate(dir, user); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(dir)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || !windowsPrivate(dir, user) {
			return errors.New("Windows CLI state path is not private")
		}
	}
	return nil
}
