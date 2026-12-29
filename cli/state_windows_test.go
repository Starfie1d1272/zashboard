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
	if stateDirectory(strings.ToUpper(dir), false) == nil {
		t.Fatal("shared ACL on state directory accepted for a differently cased path")
	}
}
