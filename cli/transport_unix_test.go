//go:build !windows

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func fixtureListener(t *testing.T) (net.Listener, profile) {
	// Darwin sockaddr_un has a short path limit; avoid t.TempDir's long test name.
	dir, e := os.MkdirTemp("/tmp", "zs-sock-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := profile{ID: "fixture", Transport: "unix", Endpoint: filepath.Join(dir, "api.sock")}
	l, err := net.Listen("unix", p.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, p
}
