package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

const stateLimit = 512 << 10

type store struct{ dir string }

func localStore() (store, *commandError) {
	if dir := os.Getenv("ZASHBOARD_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return store{}, usage("ZASHBOARD_CONFIG_DIR must be an absolute path")
		}
		return store{filepath.Clean(dir)}, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return store{}, failure("state_unavailable", "Cannot locate the user configuration directory")
	}
	return store{filepath.Join(dir, "zashboard", "cli")}, nil
}

func (s store) check(create bool) error {
	if create {
		if err := os.MkdirAll(s.dir, 0700); err != nil {
			return err
		}
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return errors.New("state directory must be private and not a symlink")
	}
	return nil
}

func (s store) read(name string, dst any) error {
	if err := s.check(false); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	path := filepath.Join(s.dir, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return errors.New("state file must be private and not a symlink")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, stateLimit+1))
	if err != nil || len(data) > stateLimit {
		return errors.New("state exceeds size limit or is unreadable")
	}
	return json.Unmarshal(data, dst)
}

func (s store) mutate(name string, dst any, change func() *commandError) *commandError {
	if err := s.check(true); err != nil {
		return failure("state_unavailable", "Cannot write the private CLI config directory; on Unix set its permissions to 0700")
	}
	lockPath := filepath.Join(s.dir, name+".lock")
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return failure("state_unavailable", "Cannot use a non-regular CLI lock file")
	}
	lock, err := lockState(lockPath)
	if err != nil {
		return failure("state_busy", "Cannot acquire the CLI state lock; retry after any other CLI writer exits")
	}
	defer lock.Close()
	if err := s.read(name, dst); err != nil {
		return stateReadError()
	}
	if err := change(); err != nil {
		return err
	}
	data, err := json.Marshal(dst)
	if err != nil || len(data)+1 > stateLimit {
		return failure("state_limit", "CLI state exceeds its size limit")
	}
	f, err := os.CreateTemp(s.dir, ".write-")
	if err != nil {
		return failure("state_unavailable", "Cannot create temporary CLI state in the private configuration directory")
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || replaceState(f.Name(), filepath.Join(s.dir, name)) != nil {
		return failure("state_unavailable", "Cannot save CLI state")
	}
	return nil
}

func stateReadError() *commandError {
	return failure("invalid_local_state", "CLI state is unreadable or invalid; verify the file and private permissions")
}
