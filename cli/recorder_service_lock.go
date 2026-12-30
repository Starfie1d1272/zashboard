package main

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
)

// This lock belongs to the account's desktop service, not a Controller
// profile, a config directory, or the command used to manage the service.
func recorderServiceWriteLock() (*os.File, *commandError) {
	var root string
	var err error
	switch runtime.GOOS {
	case "windows":
		root, err = stateHome() // Windows Known Folder LocalAppData; not $APPDATA
	case "linux", "darwin":
		var owner *user.User
		owner, err = user.LookupId(strconv.Itoa(os.Geteuid()))
		if err == nil {
			if runtime.GOOS == "darwin" {
				root = filepath.Join(owner.HomeDir, "Library", "Application Support")
			} else {
				root = filepath.Join(owner.HomeDir, ".local", "share")
			}
		}
	default:
		return nil, unsupported("No desktop service operation lock is supported on this platform")
	}
	if err != nil || !filepath.IsAbs(root) {
		return nil, failure("service_lock_unavailable", "Cannot identify the current account's private service lock directory")
	}
	return acquireRecorderServiceWriteLock(filepath.Join(root, "zashboard", "recorder-service"))
}

func acquireRecorderServiceWriteLock(dir string) (*os.File, *commandError) {
	unavailable := func() *commandError {
		return failure("service_lock_unavailable", "Cannot verify the private Recorder service operation lock; no service changes were made")
	}
	if err := stateDirectory(dir, true); err != nil {
		return nil, unavailable()
	}
	path := filepath.Join(dir, "operation.lock")
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || !privateStateFile(path, info) {
			return nil, unavailable()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, unavailable()
	}
	f, err := lockPrivateState(path)
	if err != nil {
		return nil, failure("service_busy", "Could not acquire the Recorder service operation lock; no changes made. Retry after the other operation finishes")
	}
	info, err = f.Stat()
	current, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, current) || !privateStateFile(path, current) {
		f.Close()
		return nil, unavailable()
	}
	// Do not unlink the lock file: the OS releases the lock on close or
	// termination. Removing a contended lock pathname could split the lock.
	return f, nil
}
