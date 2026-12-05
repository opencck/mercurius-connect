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

// utf8Prefix: pwsh outside Windows writes UTF-8 already.
const utf8Prefix = ""

// job: the process group does its work outside Windows.
type job struct{}

func attach(c *exec.Cmd) *job { return nil }
func (j *job) end()           {}
func (j *job) release()       {}

// killTree sends SIGKILL to the process group of the command: its children go with it.
func killTree(c *exec.Cmd, _ *job) {
	if c.Process == nil {
		return
	}
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
}
