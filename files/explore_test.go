package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

func tree(t *testing.T, names ...string) (string, shell.Policy) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		at := filepath.Join(root, filepath.FromSlash(n))
		if strings.HasSuffix(n, "/") {
			if err := os.MkdirAll(at, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte("text of "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, shell.Policy{Files: []string{root}}
}

func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Skip("no links here: ", err)
	}
}

func TestExploreTellsFoldersFirstAndHidesGit(t *testing.T) {
	root, p := tree(t, "a.txt", "src/main.go", "lib/.git/HEAD", ".git/HEAD")
	got := Explore(p, root, []string{"", "src", "nowhere", "a.txt"})
	if len(got) != 4 || got[0].State != "ready" || !got[0].Repo || got[0].Count != 3 {
		t.Fatalf("%+v", got)
	}
	names := []string{}
	for _, i := range got[0].Items {
		names = append(names, fmt.Sprintf("%s:%s:%v", i.Name, i.Kind, i.Repo))
	}
	if s := strings.Join(names, " "); s != "lib:folder:true src:folder:false a.txt:file:false" {
		t.Fatal(s)
	}
	if got[1].Repo || got[1].Items[0].Size != int64(len("text of src/main.go")) || got[1].Items[0].Modified == 0 {
		t.Fatalf("%+v", got[1])
	}
	if got[2].State != "failed" || got[3].State != "failed" {
		t.Fatalf("%+v", got[2:])
	}
}

func TestExploreCountsWhatItDoesNotTell(t *testing.T) {
	root, p := tree(t, "z/")
	for i := range MaxFolderEntries + 5 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%05d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := Explore(p, root, []string{""})[0]
	if got.Count != MaxFolderEntries+6 || len(got.Items) != MaxFolderEntries || got.Items[0].Name != "z" {
		t.Fatal(got.Count, len(got.Items), got.Items[0])
	}
}

func TestBelowTakesOnlyNames(t *testing.T) {
	for _, bad := range []string{"..", "a/../..", "/etc", "a//b", "./a", "a\\b", "a\x00", "C:/x", "a/", strings.Repeat("a", 1025)} {
		if bad == "C:/x" && os.PathSeparator != '\\' {
			continue
		}
		if _, err := Below("/root", bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if _, err := Below("/root", "a b/.env"); err != nil {
		t.Error(err)
	}
}

func TestTellResolvesLinksAndRefusesWhatLiesOutside(t *testing.T) {
	root, p := tree(t, "keys/id_rsa", "bin.dat")
	outside, _ := tree(t, "secret.txt")
	p.Files = append(p.Files, outside)
	if err := os.WriteFile(filepath.Join(root, "bin.dat"), []byte{1, 0, 2}, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Tell(p, root, "bin.dat")
	if err != nil || got.Text || got.Size != 3 || got.Real != "bin.dat" {
		t.Fatal(got, err)
	}
	if _, err := Tell(p, root, "keys"); err == nil {
		t.Fatal("a folder is no file")
	}
	link(t, filepath.Join(root, "keys", "id_rsa"), filepath.Join(root, "notes.txt"))
	link(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "out.txt"))
	link(t, outside, filepath.Join(root, "outdir"))
	if got, err := Tell(p, root, "notes.txt"); err != nil || got.Real != "keys/id_rsa" || !got.Text {
		t.Fatal(got, err)
	}
	if _, err := Tell(p, root, "out.txt"); err == nil {
		t.Fatal("a link out of the root was followed")
	}
	if got := Explore(p, root, []string{"outdir"}); got[0].State != "failed" {
		t.Fatal("a folder outside was read")
	}
}

func TestTextMayBeCutInsideACharacter(t *testing.T) {
	long := []byte(strings.Repeat("я", headOfFile))[:headOfFile-1]
	if !text(long, headOfFile*2) || text(long, int64(len(long))) || text([]byte{0xff, 0xfe}, 2) || !text(nil, 0) {
		t.Fatal("a text was not told right")
	}
}

func TestFindLooksInNamesAndPaths(t *testing.T) {
	root, _ := tree(t, "src/App/Main.go", "docs/app.md", ".git/app", "x/y.txt")
	names := func(q string) string {
		got, _, err := Find(context.Background(), root, q, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		s := []string{}
		for _, f := range got {
			s = append(s, f.Path+":"+f.Kind)
		}
		return strings.Join(s, " ")
	}
	if s := names("APP"); s != "docs/app.md:file src/App:folder" {
		t.Error(s)
	}
	if s := names("app/ma"); s != "src/App/Main.go:file" {
		t.Error(s)
	}
	if got, more, _ := Find(context.Background(), root, "a", -time.Second); len(got) != 0 || !more {
		t.Error("the time was not kept")
	}
	if _, _, err := Find(context.Background(), root, "  ", time.Minute); err == nil {
		t.Error("an empty search was taken")
	}
}
