//go:build !windows

package main

import (
	"context"
	"net"
	"os"
	"syscall"
)

func lockState(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func replaceState(from, to string) error { return os.Rename(from, to) }

func localDial(p profile) (func(context.Context, string, string) (net.Conn, error), *commandError) {
	if p.Transport != "unix" {
		return nil, unsupported("Windows named pipes require a Windows build")
	}
	d := &net.Dialer{}
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "unix", p.Endpoint)
	}, nil
}
