package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// shells are those of this machine whose folder is told, with the words of one command in each.
func shells() []string {
	var out []string
	for _, s := range []string{"bash", "powershell"} {
		if _, err := program(s); err == nil && (s == "bash" || runtime.GOOS == "windows") {
			out = append(out, s)
		}
	}
	return out
}

func real(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTheFolderComesBesideTheOutput(t *testing.T) {
	root := real(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "sub", "имя 2"), 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	for _, c := range []struct {
		shell, command, folder string
		exit                   int
	}{
		{"bash", "cd sub", sub, 0},
		{"bash", "cd sub; exit 3", sub, 3},
		{"bash", "set -e; cd sub; false", sub, 1},
		{"bash", "cd 'sub/имя 2'", filepath.Join(sub, "имя 2"), 0},
		{"bash", "(cd sub)", root, 0},
		{"bash", "echo /evil", root, 0},
		{"bash", "exec true", "", 0},
		{"bash", "trap : EXIT; cd sub", "", 0},
		{"powershell", "cd sub", sub, 0},
		{"powershell", "cd sub; exit 3", sub, 3},
		{"powershell", "cd sub; throw 'x'", sub, 1},
		{"powershell", "'C:\\evil'", root, 0},
	} {
		for _, s := range shells() {
			if s != c.shell {
				continue
			}
			ask := Request{Shell: s, Command: c.command, Cwd: &root, Timeout: 30, Output: 4096}
			plain, err := run(t, ask, Policy{})
			if err != nil {
				t.Fatal(err)
			}
			ask.Folder = true
			res, err := run(t, ask, Policy{})
			if err != nil || res.Exit == nil || *res.Exit != c.exit || plain.Exit == nil || *plain.Exit != c.exit || plain.Folder != "" {
				t.Errorf("%s %q: %+v %v", s, c.command, res, err)
				continue
			}
			if res.Folder != c.folder || res.FolderOut || res.Stdout != plain.Stdout {
				t.Errorf("%s %q ended in %q (%v), want %q; %q", s, c.command, res.Folder, res.FolderOut, c.folder, res.Stdout)
			}
		}
	}
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "mercurius-folder-*"))
	if len(left) != 0 {
		t.Errorf("reports stay: %v", left)
	}
}

func TestAFolderOutsideThePolicyIsToldAsOut(t *testing.T) {
	root, other := real(t, t.TempDir()), real(t, t.TempDir())
	for _, s := range shells() {
		res, err := run(t, Request{Shell: s, Command: "cd '" + filepath.ToSlash(other) + "'", Cwd: &root, Timeout: 30, Output: 4096, Folder: true}, Policy{Cwd: []string{root}})
		if err != nil || res.Folder != "" || !res.FolderOut {
			t.Errorf("%s: %+v %v", s, res, err)
		}
	}
}

func TestNobodySetsTheReportAndNoWrapperIsShown(t *testing.T) {
	if _, err := run(t, Request{Shell: native(), Command: "echo", Env: map[string]string{folderVar: "x"}, Timeout: 10, Output: 4096}, Policy{}); err == nil {
		t.Error("the variable of the report was taken")
	}
	if _, err := program("bash"); err != nil {
		t.Skip("no bash")
	}
	res, err := run(t, Request{Shell: "bash", Command: "echo 'x", Timeout: 10, Output: 4096, Folder: true}, Policy{})
	if err != nil || res.Exit == nil || *res.Exit == 0 || strings.Contains(res.Stderr, folderVar) {
		t.Errorf("%+v %v", res, err)
	}
}

func TestATimeoutTellsNoFolder(t *testing.T) {
	if _, err := program("bash"); err != nil {
		t.Skip("no bash")
	}
	root := t.TempDir()
	res, err := run(t, Request{Shell: "bash", Command: "cd /; sleep 20", Cwd: &root, Timeout: 1, Output: 4096, Folder: true}, Policy{})
	if err != nil || !res.TimedOut || res.Folder != "" || res.FolderOut {
		t.Errorf("%+v %v", res, err)
	}
}
