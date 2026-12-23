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

// startScriptCmd runs the start script the way the login item does.
func startScriptCmd(script string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: startCommand(script), CreationFlags: createNoWindow}
	return cmd
}
