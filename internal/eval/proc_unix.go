//go:build unix && !linux

package eval

import (
	"os/exec"
	"syscall"
)

func isolate(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killGroup(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// interrupt stops what nix evaluates. The repl stays and keeps what is finished.
func interrupt(cmd *exec.Cmd) { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGINT) }

// restrain lowers the child's priority. Only the polled limit in watch bounds its
// memory here.
func restrain(pid int, _ int64) { _ = syscall.Setpriority(syscall.PRIO_PGRP, pid, 10) }
