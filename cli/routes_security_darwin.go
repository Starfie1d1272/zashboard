//go:build darwin

package main

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
		if !ok || uid != 0 || info.Mode().Perm()&0022 != 0 || !darwinAncestorACL(d) {
			return errors.New("untrusted native route ancestor")
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return nil
}

// Read the actual named ACL on every trusted ancestor, not only POSIX
// mode bits (which do not encode extended macOS ACL write grants).
// Unknown ACEs/permissions fail closed; only root ownership and read/traverse
// allow entries are accepted. Native provisioner applies the same boundary.
func darwinAncestorACL(path string) bool {
	data, e := exec.Command("/bin/ls", "-lde", path).Output()
	if e != nil || len(data) > 8192 {
		return false
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) > 3 && fields[2] == "inherited" {
			fields = append(fields[:2], fields[3:]...)
		}
		if len(fields) < 4 || !strings.HasSuffix(fields[0], ":") {
			return false
		}
		if fields[2] == "deny" {
			continue
		}
		if fields[2] != "allow" {
			return false
		}
		for _, right := range strings.Split(strings.Join(fields[3:], ","), ",") {
			if !oneOf(right, "read", "list", "search", "execute", "readattr", "readextattr", "readsecurity", "file_inherit", "directory_inherit", "only_inherit", "limit_inherit", "inherited") {
				return false
			}
		}
	}
	return true
}

// macOS Native creates named ACLs using /bin/chmod, whose exact ACEs are
// visible through the standard /bin/ls -le interface. Never execute caller
// strings as a shell command; reject unfamiliar allow entries.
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
		st, ok := info.Sys().(*syscall.Stat_t)
		return e == nil && uid == n && ok && st.Nlink == 1 && info.Mode().Perm()&0022 == 0
	}
	if uid != 0 || info.Mode().Perm()&0077 != 0 {
		return false
	}
	var principal string
	if owner != "" && owner != "0" {
		u, e := user.LookupId(owner)
		if e != nil || strings.ContainsAny(u.Username, "\r\n,:") {
			return false
		}
		principal = "user:" + u.Username
	}
	data, e := exec.Command("/bin/ls", "-lde", path).Output()
	if e != nil || len(data) > 8192 {
		return false
	}
	seen := false
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) > 3 && fields[2] == "inherited" {
			fields = append(fields[:2], fields[3:]...)
		}
		if len(fields) < 4 || !strings.HasSuffix(fields[0], ":") {
			return false
		}
		if fields[2] == "deny" {
			continue
		}
		if fields[2] != "allow" || role == routePrivate || owner == "0" || seen || principal != "" && fields[1] != principal || !strings.HasPrefix(fields[1], "user:") {
			return false
		}
		seen = true
		permissions := map[string]bool{}
		for _, token := range strings.Split(strings.Join(fields[3:], ","), ",") {
			permissions[token] = true
			if !oneOf(token, "read", "list", "search", "execute", "readattr", "readextattr", "readsecurity", "file_inherit", "directory_inherit", "only_inherit", "limit_inherit", "inherited") && role != routeRequests {
				return false
			}
			if role == routeRequests && !oneOf(token, "read", "list", "search", "execute", "readattr", "readextattr", "readsecurity", "write", "append", "add_file", "add_subdirectory", "delete_child", "writeattr", "writeextattr", "file_inherit", "directory_inherit", "only_inherit", "limit_inherit", "inherited") {
				return false
			}
		}
		if (role == routeReadOnly || role == routeConfig) && !dir && !permissions["read"] {
			return false
		}
		if (role == routeRootDirectory || role == routeReadOnly && dir || role == routeRequests) && !permissions["search"] && !permissions["execute"] {
			return false
		}
		if role == routeRequests && !permissions["add_file"] && !permissions["write"] {
			return false
		}
	}
	return role == routePrivate || role == routeConfig || owner == "0" || owner == "" && role == routeReadOnly || seen
}
func routePrepareFile(h *os.File, _ string, _ string, _ routeRole) error { return h.Chmod(0600) }
func routeSyncDirectory(dir string) error {
	h, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer h.Close()
	return h.Sync()
}
