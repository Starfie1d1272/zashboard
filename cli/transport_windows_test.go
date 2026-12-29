package main

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"
)

var pipeFixtureID atomic.Uint64

func fixtureListener(t *testing.T) (net.Listener, profile) {
	p := profile{ID: "fixture", Transport: "pipe", Endpoint: fmt.Sprintf("\\\\.\\pipe\\zashboard-test-%d-%d", os.Getpid(), pipeFixtureID.Add(1))}
	l, err := winio.ListenPipe(p.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, p
}
