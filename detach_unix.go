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

// startScriptCmd runs the start script on its own.
func startScriptCmd(script string) *exec.Cmd {
	cmd := exec.Command(script)
	detach(cmd)
	return cmd
}
