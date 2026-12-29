//go:build !linux && !windows

package main

import "os/exec"

func protectedCoreChild(_ *exec.Cmd) {}

func attachRequestCore(_ *exec.Cmd) (func(), error) { return nil, nil }
