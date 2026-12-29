package files

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/shell"
)

// A junction needs no rights to be made, and Go does not count it for a link: a path through it leads out all the same.
//
// spec: clients/connect/BRIEF.md#методы-файлов
func TestAJunctionDoesNotLeadOutOfTheAllowedFolders(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, away := filepath.Join(base, "root"), filepath.Join(base, "away")
	for _, d := range []string{root, away, filepath.Join(root, "in")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(away, "key"), filepath.Join(root, "in", "a")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"j": away, "k": filepath.Join(root, "in")} {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, link), to).CombinedOutput(); err != nil {
			t.Skip("no junctions here: " + string(out))
		}
	}
	p := shell.Policy{Files: []string{root}}
	if _, _, err := List(p, filepath.Join(root, "j")); err == nil {
		t.Error("a folder outside is listed")
	}
	if o, err := Open(context.Background(), p, filepath.Join(root, "j", "key"), 100); err == nil {
		o.Close()
		t.Error("a file outside is read")
	}
	if in, err := Prepare(p, filepath.Join(root, "j", "new"), 1, strings.Repeat("0", 64), false); err == nil {
		in.Drop()
		t.Error("a file is written outside")
	}
	if _, err := Tell(p, root, "j/key"); err == nil {
		t.Error("a file outside is told of")
	}
	if f := Explore(p, root, []string{"j"}); f[0].State != "failed" {
		t.Error("a folder outside is explored")
	}
	if a, err := Tell(p, root, "k/a"); err != nil || a.Real != "in/a" {
		t.Error("a junction inside leads to the file itself", a, err)
	}
	if o, err := OpenPlain(context.Background(), p, filepath.Join(root, "k", "a"), 100); err == nil {
		o.Close()
		t.Error("a file through a junction is not the file itself")
	}
	if _, err := os.Stat(filepath.Join(root, "in", "a")); err != nil {
		t.Error(err)
	}
	// the root itself may be a junction of the person
	if _, _, err := List(shell.Policy{Files: []string{filepath.Join(root, "k")}}, filepath.Join(root, "k")); err != nil {
		t.Error("a junction the person allowed is refused", err)
	}
	if strings.Contains(root, "~") {
		t.Log("short names in the path")
	}
}
