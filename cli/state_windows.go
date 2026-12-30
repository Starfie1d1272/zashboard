package main

import (
	"crypto/rand"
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

func trustedPrincipal(sid, user *windows.SID) bool {
	return sid != nil && sid.IsValid() && (sid.Equals(user) ||
		sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
}

func safeWindowsState(path string, user *windows.SID, private bool) bool {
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
	if err != nil || !trustedPrincipal(owner, user) || (private && !owner.Equals(user)) {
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
			// Ancestors may grant other principals read/traverse access. They
			// cannot grant the ability to replace the path or alter its DACL.
			const changingRights = windows.GENERIC_ALL | windows.GENERIC_WRITE |
				windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
				windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
				windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | 0x0040 // FILE_DELETE_CHILD
			if !sid.IsValid() || (!trustedPrincipal(sid, user) && (private ||
				(ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 && ace.Mask&changingRights != 0))) {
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
	return err == nil && safeWindowsState(path, user, true)
}

// Create state files with the same explicit owner and trusted principals as
// their directory. Elevated Windows tokens otherwise default new file owners
// to Administrators, which fails the user's private-file contract.
func openPrivateStateFile(path string, disposition uint32) (*os.File, error) {
	user, err := currentSID()
	if err != nil {
		return nil, err
	}
	s := user.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + s + "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + s + ")")
	if err != nil {
		return nil, err
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	attrs := windows.SecurityAttributes{SecurityDescriptor: sd}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		&attrs, disposition, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func createStateTemp(dir string) (*os.File, error) {
	return openPrivateStateFile(filepath.Join(dir, ".write-"+rand.Text()), windows.CREATE_NEW)
}

func lockPrivateState(path string) (*os.File, error) {
	f, err := openPrivateStateFile(path, windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	current, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, current) || !privateStateFile(path, current) {
		f.Close()
		return nil, errors.New("unsafe private state lock")
	}
	return lockOpenedState(f)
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
		return statePathError("Windows CLI state must be under the actual account’s LocalAppData; use a new direct child directory")
	}
	user, err := currentSID()
	if err != nil {
		return err
	}
	// Check each path from the actual OS account folder, not an environment-
	// supplied APPDATA root. A private leaf alone does not protect against replacement.
	if !safeWindowsState(home, user, false) {
		return statePathError("Windows LocalAppData ownership or permissions are unsafe; use the normal account and have its existing permissions reviewed")
	}
	dir := home
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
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
		if !info.IsDir() || !safeWindowsState(dir, user, i == len(parts)-1) {
			if i == len(parts)-1 {
				return statePathError("Windows CLI state directory is not private; select a new direct LocalAppData child and let the CLI create it")
			}
			return statePathError("An ancestor of the Windows CLI state directory is unsafe; choose a new direct LocalAppData child instead of a shared Temp directory")
		}
	}
	return nil
}
