package files

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/shell"
)

func edited(t *testing.T) (shell.Policy, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	return shell.Policy{Files: []string{root}}, root
}

func lay(t *testing.T, root, path, text string) {
	t.Helper()
	at := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func is(t *testing.T, want string) func(string, error) {
	t.Helper()
	return func(state string, err error) {
		t.Helper()
		if err != nil || state != want {
			t.Fatalf("%q %v, want %q", state, err, want)
		}
	}
}

func TestATextIsWrittenOnlyOverTheOneThatWasRead(t *testing.T) {
	p, root := edited(t)
	lay(t, root, "src/a.txt", "one\n")
	sum, _ := sumOf(filepath.Join(root, "src", "a.txt"))
	is(t, Done)(Save(p, root, "src/a.txt", []byte("two\n"), sum))
	is(t, Changed)(Save(p, root, "src/a.txt", []byte("three\n"), sum))
	is(t, Exists)(Save(p, root, "src/a.txt", nil, ""))
	is(t, Gone)(Save(p, root, "src/no.txt", nil, sum))
	is(t, Gone)(Save(p, root, "no/a.txt", nil, ""))
	is(t, Done)(Save(p, root, "src/новый.txt", []byte("x"), ""))
	if b, _ := os.ReadFile(filepath.Join(root, "src", "a.txt")); string(b) != "two\n" {
		t.Fatal(string(b))
	}
	if left, _ := filepath.Glob(filepath.Join(root, "src", ".mercurius-*")); len(left) != 0 {
		t.Fatal(left)
	}
	for _, bad := range []string{"a\x00b", "\xff", strings.Repeat("x", MaxText+1)} {
		if _, err := Save(p, root, "b.txt", []byte(bad), ""); err == nil {
			t.Fatal("not a text was written")
		}
	}
}

func TestNothingOfGitIsEditedByItsPath(t *testing.T) {
	p, root := edited(t)
	lay(t, root, "repo/.git/config", "[core]\n")
	lay(t, root, "tied/.git", "gitdir: ../repo/.git\n")
	lay(t, root, "a.txt", "a")
	for _, path := range []string{"repo/.git/hooks/pre-commit", "repo/.GIT/config", ".git", "x/.git./y", ".git ", "git~1/x", "GI7E29~1", ".g\u200cit", ".git::$INDEX_ALLOCATION/x", "", "..", "a/../b", "/x"} {
		if state, err := Save(p, root, path, nil, ""); err == nil {
			t.Fatalf("%q %s", path, state)
		}
		if state, err := Move(p, root, "a.txt", path); err == nil {
			t.Fatalf("%q %s", path, state)
		}
		if state, err := Drop(p, root, path); err == nil {
			t.Fatalf("%q %s", path, state)
		}
	}
	is(t, Repository)(Drop(p, root, "repo"))
	is(t, Repository)(Move(p, root, "tied", "away"))
	is(t, Done)(Move(p, root, "repo", "moved"))
}

func TestAMoveLeavesWhatIsThere(t *testing.T) {
	p, root := edited(t)
	lay(t, root, "a.txt", "a")
	lay(t, root, "b.txt", "b")
	is(t, Exists)(Move(p, root, "a.txt", "b.txt"))
	is(t, Exists)(Move(p, root, "a.txt", "a.txt"))
	is(t, Gone)(Move(p, root, "c.txt", "d.txt"))
	is(t, Done)(MakeFolder(p, root, "dir"))
	is(t, Exists)(MakeFolder(p, root, "dir"))
	is(t, Done)(Move(p, root, "a.txt", "dir/a.txt"))
	is(t, Done)(Move(p, root, "dir/a.txt", "dir/A.txt"))
}

func TestAnEditGoesThroughNoLink(t *testing.T) {
	p, root := edited(t)
	lay(t, root, ".ssh/key", "k")
	if err := os.Symlink(filepath.Join(root, ".ssh"), filepath.Join(root, "keys")); err != nil {
		t.Skip(err)
	}
	if state, err := Save(p, root, "keys/new", nil, ""); err == nil {
		t.Fatal(state)
	}
	if state, err := Drop(p, root, "keys/key"); err == nil {
		t.Fatal(state)
	}
}

func TestNamesOfWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("another system")
	}
	p, root := edited(t)
	for _, name := range []string{"CON", "nul.txt", "com1", "a:b", "a.", "a ", "a?b", "x\ty"} {
		if state, err := Save(p, root, name, nil, ""); err == nil {
			t.Fatalf("%q %s", name, state)
		}
	}
}

func TestWhatIsDeletedGoesToTheBin(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the bin of the person is not for tests")
	}
	p, root := edited(t)
	lay(t, root, "d/a b.txt", "a")
	is(t, Done)(Drop(p, root, "d"))
	is(t, Gone)(Drop(p, root, "d"))
	if b, err := os.ReadFile(filepath.Join(root, "data", "Trash", "files", "d", "a b.txt")); err != nil || string(b) != "a" {
		t.Fatal(string(b), err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "data", "Trash", "info", "d.trashinfo")); !strings.Contains(string(b), "Path="+root+"/d\n") {
		t.Fatal(string(b))
	}
}
