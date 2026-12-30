//go:build darwin

package main

import (
	"os/exec"
	"testing"
)

func TestRouteDarwinAncestorACLRejectsWrite(t *testing.T) {
	path := t.TempDir()
	if out, e := exec.Command("/bin/chmod", "+a", "group:everyone allow list,search,readattr", path).CombinedOutput(); e != nil {
		t.Fatalf("fixture read ACL: %v %s", e, out)
	}
	if !darwinAncestorACL(path) {
		t.Fatal("read-only named ACL rejected")
	}
	if out, e := exec.Command("/bin/chmod", "+a", "group:everyone allow add_file,delete_child", path).CombinedOutput(); e != nil {
		t.Fatalf("fixture write ACL: %v %s", e, out)
	}
	if darwinAncestorACL(path) {
		t.Fatal("unsafe extended write ACL accepted despite unchanged POSIX mode")
	}
}
