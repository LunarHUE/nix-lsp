package eval

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// dataSlack is added to the hard limit on private memory. Nix reserves about
// 1.5 GB of it at the start without using it.
const dataSlack = 2 << 30

// isolate puts the child in its own process group, so that it can be killed
// together with what it starts, and has it killed when this process dies.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

func killGroup(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// interrupt stops what nix evaluates. The repl stays and keeps what is finished.
func interrupt(cmd *exec.Cmd) { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGINT) }

// restrain lowers the child's priority and limits its memory. The polled limit in
// watch is the exact one. This one also holds between two polls.
func restrain(pid int, memory int64) {
	_ = syscall.Setpriority(syscall.PRIO_PGRP, pid, 10)
	proc := "/proc/" + strconv.Itoa(pid)
	// When the whole machine runs out, this child should go first.
	_ = os.WriteFile(proc+"/oom_score_adj", []byte("1000"), 0)
	if memory > 0 {
		limit := syscall.Rlimit{Cur: uint64(memory) + dataSlack, Max: uint64(memory) + dataSlack}
		_, _, _ = syscall.RawSyscall6(syscall.SYS_PRLIMIT64, uintptr(pid), syscall.RLIMIT_DATA,
			uintptr(unsafe.Pointer(&limit)), 0, 0, 0)
	}
}

func residentBytes(pid int) int64 {
	text, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(text))
	if len(fields) < 2 {
		return 0
	}
	pages, _ := strconv.ParseInt(fields[1], 10, 64)
	return pages * int64(os.Getpagesize())
}
