//go:build linux || darwin

package recorder

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func lockJournal(path string) (*os.File, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, errors.New("journal is already locked by another recorder")
	}
	return f, nil // Closing the handle or process death releases the OS lock.
}

// fsync the parent directory as well as the already-synced temporary file.
// A post-rename error is reported distinctly so in-memory offsets still
// follow the published file.
func publishJournal(src, dst string) (bool, error) {
	dir, e := os.Open(filepath.Dir(dst))
	if e != nil {
		return false, e
	}
	defer dir.Close()
	if e = os.Rename(src, dst); e != nil {
		return false, e
	}
	e = dir.Sync()
	if errors.Is(e, syscall.EINVAL) || errors.Is(e, syscall.ENOTSUP) {
		return true, nil
	}
	return true, e
}

func availableSpace(dir string) (uint64, error) {
	var stat syscall.Statfs_t
	if e := syscall.Statfs(dir, &stat); e != nil {
		return 0, e
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}
