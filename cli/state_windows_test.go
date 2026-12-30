package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsStateRejectsForeignACL(t *testing.T) {
	home, err := stateHome()
	if err != nil {
		t.Fatal(err)
	}
	own, err := currentSID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, fmt.Sprintf("zashboard-cli-acl-test-%d", os.Getpid()))
	if err = stateDirectory(dir, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := store{dir}
	const name = "sample.json"
	var v map[string]bool
	if e := s.mutate(name, &v, func() *commandError {
		v = map[string]bool{"private": true}
		return nil
	}); e != nil {
		t.Fatalf("private state: %s", e.Message)
	}
	if err = s.read(name, &v); err != nil {
		t.Fatal(err)
	}
	// A second write reuses the lock and atomically replaces the data file.
	// In an elevated token both new files must still belong to the user.
	if e := s.mutate(name, &v, func() *commandError {
		v["second"] = true
		return nil
	}); e != nil {
		t.Fatalf("second private state write: %s", e.Message)
	}
	for _, file := range []string{name, name + ".lock"} {
		path := filepath.Join(dir, file)
		info, err := os.Lstat(path)
		if err != nil || !privateStateFile(path, info) {
			t.Fatalf("state file %s must belong to the current user", file)
		}
	}
	// Preserve the original Windows lock sharing: a held lock cannot be
	// renamed or removed, which would otherwise split the lock identity.
	lockPath := filepath.Join(dir, name+".lock")
	lock, err := lockPrivateState(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("held lock cannot be replaced", func(t *testing.T) {
		if err := os.Rename(lockPath, lockPath+".moved"); err == nil {
			t.Fatal("renamed a held state lock")
		}
		if err := os.Remove(lockPath); err == nil {
			t.Fatal("removed a held state lock")
		}
	})
	lock.Close()
	// A read-only Everyone grant is enough to break the promised private
	// state contract. Mutate only the synthetic fixture's DACL.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + own.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if s.read(name, &v) == nil {
		t.Fatal("shared ACL accepted")
	}
	if err = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if err = stateDirectory(strings.ToUpper(dir), false); err == nil {
		t.Fatal("shared ACL on state directory accepted for a differently cased path")
	} else if e := stateReadError(err); e.Code != "invalid_local_state" || !strings.Contains(e.Message, "not private") {
		t.Fatalf("private leaf diagnostic: %+v", e)
	}
}

// Even a private leaf cannot make an untrusted writable ancestor safe.
func TestWindowsStateReportsUnsafeAncestor(t *testing.T) {
	home, err := stateHome()
	if err != nil {
		t.Fatal(err)
	}
	own, err := currentSID()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(home, fmt.Sprintf("zashboard-cli-ancestor-test-%d", os.Getpid()))
	leaf := filepath.Join(parent, "private")
	if err = stateDirectory(leaf, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + own.String() + ")(A;;FW;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(parent, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	var data map[string]bool
	s := store{leaf}
	err = s.read("sample.json", &data)
	if err == nil {
		t.Fatal("private leaf below writable ancestor accepted")
	}
	if e := stateReadError(err); e.Code != "invalid_local_state" || !strings.Contains(e.Message, "ancestor") || strings.Contains(e.Message, parent) {
		t.Fatalf("unsafe ancestor read diagnostic: %+v", e)
	}
	e := s.mutate("sample.json", &data, func() *commandError {
		t.Fatal("unsafe ancestor mutation was attempted")
		return nil
	})
	if e == nil || e.Code != "state_unavailable" || !strings.Contains(e.Message, "ancestor") || strings.Contains(e.Message, parent) {
		t.Fatalf("unsafe ancestor write diagnostic: %+v", e)
	}
	if _, err = os.Stat(filepath.Join(leaf, "sample.json")); !os.IsNotExist(err) {
		t.Fatalf("state file written under unsafe ancestor: %v", err)
	}
}
