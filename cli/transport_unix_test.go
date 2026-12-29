//go:build !windows

package main

import (
	"net"
	"path/filepath"
	"testing"
)

func fixtureListener(t *testing.T) (net.Listener, profile) {
	p := profile{ID: "fixture", Transport: "unix", Endpoint: filepath.Join(t.TempDir(), "api.sock")}
	l, err := net.Listen("unix", p.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, p
}
