//go:build !unix

package eval

import "os/exec"

// There is no Nix for these systems, so nothing is ever started here.

func isolate(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) { _ = cmd.Process.Kill() }

func interrupt(*exec.Cmd) {}

func restrain(int, int64) {}

func residentBytes(int) int64 { return 0 }
