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
// unchanged. Go's own quoting of arguments would change what CMD sees. The console code page is switched to UTF-8
// first, so names in any script come back as they are; the command itself is not changed.
func cmdLine(c *exec.Cmd, path, text string) {
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + path + `" /d /s /c "chcp 65001>nul & ` + text + `"`}
}

// utf8Prefix makes PowerShell write UTF-8 to the pipe, whatever the code page of the console.
const utf8Prefix = "[Console]::OutputEncoding=[Text.Encoding]::UTF8;$OutputEncoding=[Text.Encoding]::UTF8;"

// tree: nothing before the start on Windows; the process goes into a job right after it (attach).
func tree(c *exec.Cmd) {}

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObject      = kernel32.NewProc("CreateJobObjectW")
	procAssignProcessToJob   = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject   = kernel32.NewProc("TerminateJobObject")
	processSetQuotaTerminate = uint32(0x0100 | 0x0001)
)

// job holds the command and everything it starts, even what outlives its own parent: taskkill /T follows parents and
// misses those (`cmd /c start /b …`).
type job struct{ handle syscall.Handle }

// attach puts the started command into a new job; nil — the job could not be made, the kill falls back to taskkill.
func attach(c *exec.Cmd) *job {
	if c.Process == nil {
		return nil
	}
	h, _, _ := procCreateJobObject.Call(0, 0)
	if h == 0 {
		return nil
	}
	proc, err := syscall.OpenProcess(processSetQuotaTerminate, false, uint32(c.Process.Pid))
	if err != nil {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil
	}
	defer syscall.CloseHandle(proc)
	if ok, _, _ := procAssignProcessToJob.Call(h, uintptr(proc)); ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil
	}
	return &job{handle: syscall.Handle(h)}
}

// end ends every process of the job (on a timeout or a cancel).
func (j *job) end() {
	if j != nil {
		_, _, _ = procTerminateJobObject.Call(uintptr(j.handle), 1)
	}
}

// release lets go of the job after the command: what the command started on purpose keeps running.
func (j *job) release() {
	if j != nil {
		_ = syscall.CloseHandle(j.handle)
	}
}

// killTree ends the process and everything it started: the job when there is one, and taskkill /T /F as well.
func killTree(c *exec.Cmd, j *job) {
	j.end()
	if c.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	_ = kill.Run()
	_ = c.Process.Kill()
}
