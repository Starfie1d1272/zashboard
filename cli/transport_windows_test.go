package main

import (
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/Microsoft/go-winio"
)

func fixtureListener(t *testing.T) (net.Listener, profile) {
	p := profile{ID: "fixture", Transport: "pipe", Endpoint: fmt.Sprintf("\\\\.\\pipe\\zashboard-test-%d", os.Getpid())}
	l, err := winio.ListenPipe(p.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, p
}
