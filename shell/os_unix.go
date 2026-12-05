//go:build !windows

package shell

import (
	"os/exec"
	"syscall"
)

func systemCmd() (string, error) { return "", exec.ErrNotFound }

func cmdLine(c *exec.Cmd, path, text string) {}

// tree puts the command into a process group of its own, so the whole group can be ended.
func tree(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree sends SIGKILL to the process group of the command: its children go with it.
func killTree(c *exec.Cmd) {
	if c.Process == nil {
		return
	}
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
}
