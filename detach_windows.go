//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// createNoWindow gives a program a console of its own that is never
// shown. Programs sharing the installer's console are ended when
// its window is closed.
const createNoWindow = 0x08000000

// detach keeps cmd, and what it starts, running after the
// installer's window is closed.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
