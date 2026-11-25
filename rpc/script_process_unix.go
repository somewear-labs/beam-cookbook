//go:build darwin || linux

package main

import (
	"os/exec"
	"syscall"
)

func configureScriptProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
}
