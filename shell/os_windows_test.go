//go:build windows

package shell

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A program the command started on its own (start /b) dies with the command on timeout: it is in the job, not only
// in the tree taskkill follows.
func TestTheTimeoutEndsWhatTheCommandStartedOnItsOwn(t *testing.T) {
	// the inner cmd starts ping and exits at once: ping has no living parent for taskkill /T to follow
	cmd := `cmd /d /c start /b ping -n 30 127.0.0.1 ^>NUL & ping -n 30 127.0.0.1 >NUL`
	res, err := run(t, Request{Shell: "cmd", Command: cmd, Timeout: 2, Output: 4096}, Policy{})
	if err != nil || !res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
	time.Sleep(500 * time.Millisecond)
	out, _ := exec.Command("tasklist", "/fi", "imagename eq ping.exe", "/nh").Output()
	if strings.Contains(strings.ToLower(string(out)), "ping.exe") {
		t.Fatalf("a ping started by the command outlived it:\n%s", out)
	}
}

// Names in another script than Latin come back as they are, not as replacement characters of the OEM code page.
func TestOutputOfCmdAndPowerShellIsUTF8(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "привет"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := run(t, Request{Shell: "cmd", Command: "dir /b", Cwd: &dir, Timeout: 10, Output: 4096}, Policy{})
	if err != nil || !strings.Contains(res.Stdout, "привет") {
		t.Fatalf("cmd: %q %v", res.Stdout, err)
	}
	if _, err := program("powershell"); err == nil {
		res, err = run(t, Request{Shell: "powershell", Command: "Get-ChildItem -Name", Cwd: &dir, Timeout: 30, Output: 4096}, Policy{})
		if err != nil || !strings.Contains(res.Stdout, "привет") {
			t.Fatalf("powershell: %q %v", res.Stdout, err)
		}
	}
}

// The longest command of each shell starts: it fits into the one line Windows gives a process, quotes and all.
func TestTheLongestCommandOfEachShellStarts(t *testing.T) {
	for shell, parts := range map[string][2]string{"cmd": {"echo ", "\"x"}, "powershell": {"'", "x"}, "bash": {"echo '", "\""}} {
		if _, err := program(shell); err != nil && shell != "cmd" {
			continue
		}
		end := map[string]string{"cmd": "", "powershell": "'", "bash": "'"}[shell]
		text := parts[0] + strings.Repeat(parts[1], (MaxCommandOf(shell)-len(parts[0])-len(end))/len(parts[1])) + end
		res, err := run(t, Request{Shell: shell, Command: text, Timeout: 30, Output: 4096, Folder: true}, Policy{})
		if err != nil || res.Exit == nil || *res.Exit != 0 || res.Stdout == "" {
			t.Errorf("%s: %v %q", shell, err, res.Stderr)
		}
	}
}
