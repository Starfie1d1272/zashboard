package main

import (
	"os/exec"
	"syscall"
)

func protectedCoreChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func attachRequestCore(_ *exec.Cmd) (func(), error) { return nil, nil }
