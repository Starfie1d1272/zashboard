//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func windowsRouteRoot() (string, error) {
	home, e := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if e != nil {
		return "", e
	}
	return filepath.Join(home, "mihomo", "route-overrides"), nil
}
func routePrivileged() bool { return windows.GetCurrentProcessToken().IsElevated() }
func routeCurrentOwner() (string, error) {
	s, e := currentSID()
	if e != nil {
		return "", e
	}
	return s.String(), nil
}
func routeValidOwner(owner string) bool {
	s, e := windows.StringToSid(owner)
	return e == nil && s.IsValid() && s.String() == owner
}
func routeAdminSID(s *windows.SID) bool {
	return s != nil && (s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid))
}

const routeWinChanging = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | 0x0040

func routeWinNoReparse(path string) bool {
	p, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return false
	}
	a, e := windows.GetFileAttributes(p)
	return e == nil && a&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
func routeCheckAncestors(path string) error {
	anchor, e := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if e != nil {
		return e
	}
	rel, e := filepath.Rel(anchor, path)
	if e != nil || !filepath.IsLocal(rel) || rel == "." {
		return errors.New("native root must be beneath ProgramData")
	}
	for d := path; !strings.EqualFold(d, anchor); d = filepath.Dir(d) {
		info, e := os.Lstat(d)
		if e != nil || !info.IsDir() || !routeWinNoReparse(d) {
			return errors.New("unsafe native route ancestor")
		}
		sd, e := windows.GetNamedSecurityInfo(d, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if e != nil {
			return e
		}
		owner, _, e := sd.Owner()
		if e != nil || !routeAdminSID(owner) {
			return errors.New("native ancestor not administrator-owned")
		}
		acl, _, e := sd.DACL()
		if e != nil || acl == nil {
			return errors.New("invalid native ancestor ACL")
		}
		for i := uint32(0); i < uint32(acl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if windows.GetAce(acl, i, &ace) != nil || ace == nil {
				return errors.New("invalid native ancestor ACE")
			}
			if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
				continue
			}
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
				return errors.New("unknown native ancestor ACE")
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !routeAdminSID(sid) && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 && ace.Mask&routeWinChanging != 0 {
				return errors.New("native ancestor allows replacement")
			}
		}
	}
	if !routeWinNoReparse(anchor) {
		return errors.New("unsafe ProgramData anchor")
	}
	return nil
}
func routeCheckAccess(path, owner string, role routeRole, dir bool) bool {
	info, e := os.Lstat(path)
	if e != nil || info.IsDir() != dir || !dir && !info.Mode().IsRegular() || !routeWinNoReparse(path) {
		return false
	}
	sd, e := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if e != nil {
		return false
	}
	actual, _, e := sd.Owner()
	if e != nil {
		return false
	}
	var bound *windows.SID
	if owner != "" {
		bound, e = windows.StringToSid(owner)
		if e != nil {
			return false
		}
	}
	if role == routeOwnerRequest {
		if bound == nil || !actual.Equals(bound) {
			return false
		}
		p, e := windows.UTF16PtrFromString(path)
		if e != nil {
			return false
		}
		h, e := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if e != nil {
			return false
		}
		defer windows.CloseHandle(h)
		var ni windows.ByHandleFileInformation
		if windows.GetFileInformationByHandle(h, &ni) != nil || ni.NumberOfLinks != 1 {
			return false
		}
	} else if !routeAdminSID(actual) {
		return false
	}
	acl, _, e := sd.DACL()
	if e != nil || acl == nil {
		return false
	}
	seen := false
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace == nil {
			return false
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if routeAdminSID(sid) {
			continue
		}
		if !sid.IsValid() || role == routePrivate || bound != nil && !sid.Equals(bound) || bound == nil && role != routeReadOnly {
			return false
		}
		if role == routeRequests && ace.Mask&(windows.GENERIC_ALL|windows.WRITE_DAC|windows.WRITE_OWNER) != 0 {
			return false
		}
		if role != routeRequests && role != routeOwnerRequest && ace.Mask&routeWinChanging != 0 {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 {
			seen = true
		}
	}
	return role == routePrivate || role == routeConfig || bound != nil && routeAdminSID(bound) || seen
}
func routePrepareFile(h *os.File, path, owner string, role routeRole) error {
	if role == routeOwnerRequest {
		return nil
	}
	// An elevated installer may have a user SID as default owner. Protect
	// the committed file by assigning the Administrators owner explicitly.
	sid, e := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if e != nil {
		return e
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, sid, nil, nil, nil)
}
func routeSyncDirectory(_ string) error { return nil } // MoveFileEx WRITE_THROUGH handles the replacement.
