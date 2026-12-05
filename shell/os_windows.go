//go:build windows

package shell

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// systemCmd is cmd.exe of the system folder, not %COMSPEC%: the shell that runs is the one the classifier knows.
func systemCmd() (string, error) {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	p := filepath.Join(root, "System32", "cmd.exe")
	if _, err := os.Stat(p); err != nil {
		return "", exec.ErrNotFound
	}
	return p, nil
}

// cmdLine hands CMD its command line as it is: /d skips AutoRun, /s /c "…" runs the text between the outer quotes
// unchanged. Go's own quoting of arguments would change what CMD sees.
func cmdLine(c *exec.Cmd, path, text string) {
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + path + `" /d /s /c "` + text + `"`}
}

// tree: nothing to set up before the start on Windows; the tree is ended by taskkill (killTree).
func tree(c *exec.Cmd) {
}

// killTree ends the process and everything it started: taskkill /T /F is the tree-wide kill Windows offers.
func killTree(c *exec.Cmd) {
	if c.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	_ = kill.Run()
	_ = c.Process.Kill()
}
