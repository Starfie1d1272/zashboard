package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const stateLimit = 512 << 10

type store struct{ dir string }

// A deliberately prepared, path-free permission diagnostic. Never expose raw
// OS errors, filesystem paths, account IDs, or ACL contents in command output.
type statePathError string

func (e statePathError) Error() string { return string(e) }

func statePathMessage(err error, fallback string) string {
	var problem statePathError
	if errors.As(err, &problem) {
		return problem.Error()
	}
	return fallback
}

func localStore() (store, *commandError) {
	if dir := os.Getenv("ZASHBOARD_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return store{}, usage("ZASHBOARD_CONFIG_DIR must be an absolute path")
		}
		return store{filepath.Clean(dir)}, nil
	}
	dir, err := stateHome()
	if err != nil {
		return store{}, failure("state_unavailable", "Cannot locate the user configuration directory")
	}
	return store{filepath.Join(dir, "zashboard", "cli")}, nil
}

func (s store) read(name string, dst any) error {
	if err := stateDirectory(s.dir, false); errors.Is(err, os.ErrNotExist) {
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
	if !info.Mode().IsRegular() || !privateStateFile(path, info) {
		return statePathError("CLI state file must be private, user-owned and regular, not a symlink")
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
	if err := stateDirectory(s.dir, true); err != nil {
		return failure("state_unavailable", statePathMessage(err, "Cannot write the private CLI config directory; verify its location, ownership and permissions"))
	}
	lockPath := filepath.Join(s.dir, name+".lock")
	if info, err := os.Lstat(lockPath); err == nil && (!info.Mode().IsRegular() || !privateStateFile(lockPath, info)) {
		return failure("state_unavailable", "Cannot use a non-private CLI lock file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return stateReadError()
	}
	lock, err := lockPrivateState(lockPath)
	if err != nil {
		return failure("state_busy", "Cannot acquire the CLI state lock; retry after any other CLI writer exits")
	}
	defer lock.Close()
	if err := s.read(name, dst); err != nil {
		return stateReadError(err)
	}
	if err := change(); err != nil {
		return err
	}
	data, err := json.Marshal(dst)
	if err != nil || len(data)+1 > stateLimit {
		return failure("state_limit", "CLI state exceeds its size limit")
	}
	f, err := createStateTemp(s.dir)
	if err != nil {
		return failure("state_unavailable", "Cannot create temporary CLI state in the private configuration directory")
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	info, statErr := os.Lstat(f.Name())
	if err != nil || closeErr != nil || statErr != nil || !privateStateFile(f.Name(), info) || replaceState(f.Name(), filepath.Join(s.dir, name)) != nil {
		return failure("state_unavailable", "Cannot save CLI state")
	}
	return nil
}

func stateReadError(errs ...error) *commandError {
	const fallback = "CLI state is unreadable or invalid; verify the file and private permissions"
	if len(errs) != 0 {
		return failure("invalid_local_state", statePathMessage(errs[0], fallback))
	}
	return failure("invalid_local_state", fallback)
}
