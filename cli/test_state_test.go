package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Let the CLI create its private state. Hosted Windows temp dirs can inherit
// shared ACLs, so create a fresh private directory below LocalAppData.
func isolatedTestState(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		home, e := stateHome()
		if e != nil {
			t.Fatal(e)
		}
		var id [16]byte
		if _, e = rand.Read(id[:]); e != nil {
			t.Fatal(e)
		}
		dir := filepath.Join(home, "zashboard-cli-fixture-"+hex.EncodeToString(id[:]))
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	dir := t.TempDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(dir, "state")
	}
	dir, e := filepath.EvalSymlinks(dir)
	if e != nil {
		t.Fatal(e)
	}
	return filepath.Join(dir, "state")
}
