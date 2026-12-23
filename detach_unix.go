//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detach keeps cmd, and what it starts, running after the
// installer's terminal is closed.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
