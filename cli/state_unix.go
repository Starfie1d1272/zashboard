//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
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

func stateDirectory(path string, create bool) error {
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
		if !info.IsDir() || !ok || (owner != 0 && owner != uid) ||
			(mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0) ||
			(i == 0 && (owner != uid || mode.Perm()&0077 != 0)) {
			return errors.New("unsafe state directory ownership, permissions, or symlink")
		}
	}
	return nil
}
