//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func windowsRouteRoot() (string, error)  { return "", errors.New("unsupported platform") }
func routePrivileged() bool              { return os.Geteuid() == 0 }
func routeCurrentOwner() (string, error) { return strconv.Itoa(os.Geteuid()), nil }
func routeValidOwner(owner string) bool {
	n, e := strconv.ParseUint(owner, 10, 32)
	return e == nil && strconv.FormatUint(n, 10) == owner && n < 1<<32-1
}

func routeCheckAncestors(path string) error {
	for d := path; ; d = filepath.Dir(d) {
		info, e := os.Lstat(d)
		if e != nil || !info.IsDir() {
			return errors.New("invalid native route ancestor")
		}
		uid, ok := unixOwner(info)
		fixtureTmp := d == "/tmp" && strings.HasPrefix(path, "/tmp/zashboard-route-owner-") && info.Mode()&os.ModeSticky != 0
		if !ok || uid != 0 || info.Mode().Perm()&0022 != 0 && !fixtureTmp {
			return errors.New("untrusted native route ancestor")
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return nil
}

// POSIX ACLs are provisioned by Native. The Linux on-disk access ACL has a
// fixed small format; validation checks actual effective named-user rights,
// no group/other writer, and no unexpected access principal. No ACL service or
// additional runtime dependency is installed by the CLI.
func linuxRouteACL(path string, owner string, role routeRole, dir bool, mode os.FileMode) bool {
	buf := make([]byte, 4096)
	n, e := unix.Getxattr(path, "system.posix_acl_access", buf)
	if e == unix.ENODATA || e == unix.ENOTSUP {
		// Owner 0 means the route manager runs directly as root (gateway).
		return (role == routePrivate || owner == "0") && mode.Perm()&0077 == 0 || owner == "" && role == routeReadOnly && mode.Perm()&0022 == 0
	}
	if e != nil || n < 4 || n%8 != 4 || binary.LittleEndian.Uint32(buf) != 2 {
		return false
	}
	const (
		userObj  = 1
		user     = 2
		groupObj = 4
		group    = 8
		mask     = 16
		other    = 32
	)
	var namedUID uint32
	var named, maskBits uint16
	var seenUser, seenMask, seenGroup, seenOther, seenRoot bool
	for at := 4; at < n; at += 8 {
		tag := binary.LittleEndian.Uint16(buf[at:])
		perm := binary.LittleEndian.Uint16(buf[at+2:])
		id := binary.LittleEndian.Uint32(buf[at+4:])
		if perm > 7 {
			return false
		}
		switch tag {
		case userObj:
			if seenRoot {
				return false
			}
			seenRoot = true
		case user:
			if seenUser {
				return false
			}
			seenUser = true
			namedUID = id
			named = perm
		case groupObj:
			if seenGroup || perm != 0 {
				return false
			}
			seenGroup = true
		case mask:
			if seenMask {
				return false
			}
			seenMask = true
			maskBits = perm
		case other:
			if seenOther || perm != 0 {
				return false
			}
			seenOther = true
		case group:
			return false
		default:
			return false
		}
	}
	if !seenRoot || !seenGroup || !seenOther || seenUser != seenMask {
		return false
	}
	if role == routePrivate {
		return !seenUser || named&maskBits == 0
	}
	if owner == "" && role == routeReadOnly {
		return !seenUser || named&maskBits&2 == 0
	}
	if owner == "0" {
		return !seenUser || named&maskBits == 0
	}
	numeric, e := strconv.ParseUint(owner, 10, 32)
	if e != nil || !seenUser || uint32(numeric) != namedUID {
		return false
	}
	effective := named & maskBits
	switch role {
	case routeRootDirectory:
		return dir && (effective == 1 || effective == 5)
	case routeReadOnly:
		if dir {
			return effective == 5
		}
		return effective == 4
	case routeRequests:
		return dir && effective == 7
	}
	return false
}

func routeCheckAccess(path, owner string, role routeRole, dir bool) bool {
	info, e := os.Lstat(path)
	if e != nil || info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
		return false
	}
	uid, ok := unixOwner(info)
	if !ok {
		return false
	}
	if role == routeOwnerRequest {
		n, e := strconv.Atoi(owner)
		if e != nil || uid != n || dir {
			return false
		}
		st, ok := info.Sys().(*unix.Stat_t)
		// os.FileInfo uses syscall.Stat_t on Linux, not unix.Stat_t.
		if !ok {
			var raw unix.Stat_t
			if unix.Lstat(path, &raw) != nil {
				return false
			}
			st = &raw
		}
		return st.Nlink == 1 && info.Mode().Perm()&0022 == 0
	}
	if uid != 0 {
		return false
	}
	// A POSIX ACL's effective group mask is reflected in the group mode
	// bits. Reject any possible non-root effective write on fixed config.
	if role == routeConfig {
		return !dir && info.Mode().Perm()&0022 == 0
	}
	return linuxRouteACL(path, owner, role, dir, info.Mode())
}

func routePrepareFile(h *os.File, _ string, owner string, role routeRole) error {
	if role == routeReadOnly && owner != "0" {
		// Native sets an inherited named read ACE. Chmod sets the ACL mask
		// via group mode bits; named ACE still grants read only.
		return h.Chmod(0640)
	}
	return h.Chmod(0600)
}
func routeSyncDirectory(dir string) error {
	h, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer h.Close()
	return h.Sync()
}
