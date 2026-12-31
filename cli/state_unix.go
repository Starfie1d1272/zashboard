//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func lockPrivateState(path string) (*os.File, error) { return lockState(path) }

func createStateTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".write-") }

func stateHome() (string, error) { return os.UserConfigDir() }

func unixOwner(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

func privateStateFile(_ string, info os.FileInfo) bool {
	uid, ok := unixOwner(info)
	return ok && uid == os.Geteuid() && info.Mode().Perm()&0077 == 0
}

// macOS exposes its root-owned system temp locations through /var and /tmp.
// Resolve only those stable aliases, never symlinks controlled by a user.
func physicalStatePath(path string) (string, error) {
	if runtime.GOOS != "darwin" {
		return path, nil
	}
	name, tail, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !oneOf(name, "var", "tmp") {
		return path, nil
	}
	alias := "/" + name
	info, err := os.Lstat(alias)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	owner, ok := unixOwner(info)
	target, err := os.Readlink(alias)
	if !ok || owner != 0 || err != nil || !oneOf(target, "private/"+name, "/private/"+name) {
		return "", statePathError("CLI state path contains an untrusted system alias")
	}
	return filepath.Join("/private", name, tail), nil
}

func stateDirectory(path string, create bool) error {
	path, err := physicalStatePath(path)
	if err != nil {
		return err
	}
	// A writable, non-sticky ancestor cannot safely contain credential references.
	// Validate top down before making any directory or following any symlink.
	var chain []string
	for dir := path; ; dir = filepath.Dir(dir) {
		chain = append(chain, dir)
		if dir == filepath.Dir(dir) {
			break
		}
	}
	uid := os.Geteuid()
	for i := len(chain) - 1; i >= 0; i-- {
		dir := chain[i]
		info, err := os.Lstat(dir)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(dir)
		}
		if err != nil {
			return err
		}
		owner, ok := unixOwner(info)
		mode := info.Mode()
		if !info.IsDir() {
			return statePathError("CLI state path contains a symlink or non-directory component")
		}
		if i == 0 && (!ok || owner != uid || mode.Perm()&0077 != 0) {
			return statePathError("CLI state directory must be owned by the current user and private (mode 0700)")
		}
		if !ok || (owner != 0 && owner != uid) || (mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0) {
			return statePathError("CLI state path has an untrusted owner or writable ancestor")
		}
	}
	return nil
}
