package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecorderServiceWriteLockContention(t *testing.T) {
	dir := isolatedTestState(t)
	first, e := acquireRecorderServiceWriteLock(dir)
	if e != nil {
		t.Fatal(e.Message)
	}
	defer first.Close()
	got, e := acquireRecorderServiceWriteLock(dir)
	if got != nil {
		got.Close()
		t.Fatal("two simultaneous service mutations could hold the operation lock")
	}
	if e == nil || e.Code != "service_busy" {
		t.Fatalf("unexpected contention result: %+v", e)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// The sentinel remains but is not treated as a stale lock.
	if _, err := os.Stat(filepath.Join(dir, "operation.lock")); err != nil {
		t.Fatal(err)
	}
	next, e := acquireRecorderServiceWriteLock(dir)
	if e != nil {
		t.Fatal(e.Message)
	}
	next.Close()
}
