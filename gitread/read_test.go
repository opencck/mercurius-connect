package gitread

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/shell"
)

// place is a folder with a repository made by the git of the machine, its own settings left out.
type place struct {
	t    *testing.T
	root string
	p    shell.Policy
}

func made(t *testing.T) *place {
	t.Helper()
	if Git() == "" {
		t.Skip("no git here")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := &place{t: t, root: root, p: shell.Policy{Files: []string{root}}}
	at.git("init", "-q", "-b", "main", ".")
	return at
}

func (at *place) git(args ...string) string {
	at.t.Helper()
	c := exec.Command(Git(), append([]string{"-c", "user.name=Ann", "-c", "user.email=a@a", "-c", "core.autocrlf=false"}, args...)...)
	c.Dir, c.Env = at.root, append(clean(), "GIT_ALLOW_PROTOCOL=file")
	out, err := c.CombinedOutput()
	if err != nil {
		at.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (at *place) write(name, text string) {
	at.t.Helper()
	to := filepath.Join(at.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		at.t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte(text), 0o644); err != nil {
		at.t.Fatal(err)
	}
}

func (at *place) commit(message string) string {
	at.t.Helper()
	at.git("add", ".")
	at.git("commit", "-qm", message)
	return at.git("rev-parse", "HEAD")
}

// ask answers with NUL shown as |.
func (at *place) ask(q Question) (string, int) {
	at.t.Helper()
	out, code, err := Read(context.Background(), at.p, at.root, q)
	if err != nil {
		at.t.Fatalf("%+v: %v", q, err)
	}
	return strings.ReplaceAll(string(out), "\x00", "|"), code
}

func (at *place) has(q Question, words ...string) string {
	at.t.Helper()
	out, code := at.ask(q)
	if code != 0 {
		at.t.Errorf("%+v: exit %d", q, code)
	}
	for _, w := range words {
		if !strings.Contains(out, w) {
			at.t.Errorf("%+v: no %q in %q", q, w, out)
		}
	}
	return out
}

func TestRepositoriesStateAndChanges(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\ntwo\n")
	at.write("gone.txt", "d\n")
	at.write(".gitignore", "*.log\n")
	first := at.commit("first")
	at.write("a.txt", "one\n2\n")
	at.git("add", "a.txt")
	at.write("a.txt", "one\n2\nthree\n")
	at.write("new file", "n\n")
	at.write("x.log", "l\n")
	if err := os.Remove(filepath.Join(at.root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	at.git("init", "-q", "-b", "side", "web/api")
	at.git("init", "-q", "node_modules/x")

	if out, _ := at.ask(Question{Op: "repos"}); out != "rrepository\t"+first[:7]+"\tmain\t|rrepository\t\tside\tweb/api|" {
		t.Error(out)
	}
	status := at.has(Question{Op: "status"}, "# branch.head main|", " a.txt|", "? new file|", "! x.log|", "end0|")
	if status[0] != '|' {
		t.Error("the snapshots come first: there are none here")
	}
	at.has(Question{Op: "diff", Path: "a.txt", Base: "index"}, "+three")
	if out := at.has(Question{Op: "diff", Path: "a.txt", Base: "staged"}, "+2"); strings.Contains(out, "three") {
		t.Error(out)
	}
	at.has(Question{Op: "diff", Path: "gone.txt", Base: "head"}, "deleted file mode")
	if out, code := at.ask(Question{Op: "file", Path: "a.txt", Revision: "HEAD"}); out != "8\none\ntwo\n" || code != 0 {
		t.Error(out, code)
	}
	at.has(Question{Op: "file", Path: "a.txt", Revision: "index"}, "6\none\n2\n")
	for _, q := range []Question{{Op: "file", Path: "none", Revision: "HEAD"}, {Op: "commit", Revision: strings.Repeat("1", 40)}, {Op: "diff", Path: "a.txt", Base: strings.Repeat("1", 40)}} {
		if _, code := at.ask(q); code != NoSuch {
			t.Errorf("%+v: %d", q, code)
		}
	}
	if _, code := at.ask(Question{Op: "status", Repo: "web"}); code != NoRepo {
		t.Error("a folder of a repository is not one")
	}
	if out := at.has(Question{Op: "log", Repo: "web/api"}); out != "from|end0|" {
		t.Error(out)
	}
}

func TestCommits(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\ntwo\nthree\nfour\n")
	first := at.commit("first")
	at.git("mv", "a.txt", "b.txt")
	moved := at.commit("move it")
	at.write("b.txt", "one\ntwo\nthree\nfour\nfive\n")
	third := at.commit("Third [x\n\nthe body")
	at.git("tag", "v1")

	log := at.has(Question{Op: "log"}, "from"+third+"|"+third+"|"+moved+"|Ann|a@a|", "HEAD -> refs/heads/main, tag: refs/tags/v1|Third [x|", "end0|")
	if strings.Count(log, "|Ann|") != 3 {
		t.Error(log)
	}
	at.has(Question{Op: "log", Path: "b.txt"}, "\nb.txt|", "\na.txt|")
	for q, n := range map[Question]int{{Query: "THIRD ["}: 1, {Query: "the body"}: 1, {Query: "A@A", By: "author"}: 3, {Query: "--all"}: 0, {Query: first[:8]}: 1, {Query: moved[:8], Path: "b.txt"}: 1, {From: moved, Skip: 1}: 1} {
		q.Op = "log"
		if out := at.has(q); strings.Count(out, "|Ann|") != n {
			t.Errorf("%+v: %q", q, out)
		}
	}
	at.has(Question{Op: "commit", Revision: third}, "Third [x\n\nthe body\n", "|b.txt|", "1\t0\tb.txt|")
	at.has(Question{Op: "commit", Revision: moved}, "R100|a.txt|b.txt|")
	at.has(Question{Op: "commit", Revision: first}, " A|a.txt|")
	at.has(Question{Op: "diff", Path: "b.txt", Base: "parent", Revision: third}, "+five")
	if out := at.has(Question{Op: "diff", Path: "b.txt", Base: first, From: "a.txt"}, "+five"); strings.Contains(out, "+one") {
		t.Error("the file under its former name was not taken for the same: ", out)
	}
}

func TestBranchesAndTheirComparison(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\ntwo\n")
	first := at.commit("first")
	at.git("checkout", "-qb", "side")
	at.write("a.txt", "one\ntwo\nthree\n")
	side := at.commit("on side")
	at.git("checkout", "-q", "main")
	at.write("m", "m\n")
	main := at.commit("on main")
	at.git("tag", "-a", "-m", "note", "v1")

	out := at.has(Question{Op: "branches"}, "refs/heads/main|"+main+"|commit|", "|on main|*|", "refs/heads/side|"+side+"|commit|", "refs/tags/v1|"+main+"|commit|", "end0|")
	if strings.Count(out, "|commit|") != 3 {
		t.Error(out)
	}
	if out := at.has(Question{Op: "compare", From: main, Revision: side}, first+"|1\t1|", " M|a.txt|", "1\t0\ta.txt|"); strings.Contains(out, "|m|") {
		t.Error("what the other branch got is no change of this one", out)
	}
	at.has(Question{Op: "diff", Path: "a.txt", Base: first, Revision: side}, "+three")
	if out := at.has(Question{Op: "log", From: side, Without: main}, "on side"); strings.Count(out, "|Ann|") != 1 {
		t.Error(out)
	}
	// a commit asked for by its hash is found, whatever else the list is of
	for _, q := range []Question{{Op: "log", All: true, Query: first}, {Op: "log", From: side, Without: main, Query: first}} {
		if out := at.has(q); !strings.Contains(out, "|"+first+"|") || strings.Count(out, "|Ann|") != 1 {
			t.Errorf("%+v: %q", q, out)
		}
	}
	if out := at.has(Question{Op: "log", All: true}); strings.Count(out, "|Ann|") != 3 {
		t.Error(out)
	}
	for _, q := range []Question{{Op: "compare", From: main, Revision: strings.Repeat("1", 40)}, {Op: "log", Without: strings.Repeat("1", 40)}, {Op: "diff", Path: "a.txt", Base: first, Revision: strings.Repeat("1", 40)}} {
		if _, code := at.ask(q); code != NoSuch {
			t.Errorf("%+v: %d", q, code)
		}
	}
}

func TestAuthorsOfLines(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\ntwo\n")
	first := at.commit("first")
	at.write("a.txt", "one\n2\n")
	second := at.commit("second")
	at.write("a.txt", "one\n2\nthree\n")
	at.write("other", "o\n")
	at.write("skip", first+"\n")
	at.git("config", "blame.ignoreRevsFile", "skip")
	at.has(Question{Op: "blame", Path: "a.txt"}, first+" 1 1 1\nauthor Ann", second+" 2 2 1\n", strings.Repeat("0", 40)+" 3 3 1\n", "summary second\n", "end0\n")
	for _, path := range []string{"other", "none", ".git"} {
		if _, code := at.ask(Question{Op: "blame", Path: path}); code != NoSuch {
			t.Error(path, code)
		}
	}
	for _, list := range []string{filepath.ToSlash(filepath.Join(t.TempDir(), "x")), "../x", "//host/share/x", "~/x"} {
		at.git("config", "blame.ignoreRevsFile", list)
		if _, code := at.ask(Question{Op: "blame", Path: "a.txt"}); code != NoSuch {
			t.Error("a list outside the repository was opened", list)
		}
	}
}

func TestAFolderIsNoFile(t *testing.T) {
	at := made(t)
	at.write("conf/.env", "KEY=1\n")
	at.write("conf/o", "o\n")
	c := at.commit("conf")
	for _, q := range []Question{{Path: "conf", Base: "parent", Revision: c}, {Path: "conf/o", From: "conf", Base: "parent", Revision: c}} {
		q.Op = "diff"
		if out, code := at.ask(q); code != NoSuch || out != "" {
			t.Errorf("%+v: %d %q", q, code, out)
		}
	}
}

func TestAHostileRepositoryStartsNothingAndLeadsNowhere(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\n")
	c := at.commit("first")
	mark := filepath.ToSlash(filepath.Join(at.root, "PWNED"))
	touch := "touch '" + mark + "'; cat"
	for _, kv := range [][2]string{{"filter.x.clean", touch}, {"filter.x.process", touch}, {"filter.x.required", "true"}, {"diff.x.textconv", touch}, {"diff.x.command", touch}, {"diff.external", touch}, {"core.fsmonitor", touch}, {"core.pager", touch}, {"log.showSignature", "true"}, {"gpg.program", touch}} {
		at.git("config", kv[0], kv[1])
	}
	at.write(".gitattributes", "* filter=x diff=x\n")
	at.write("a.txt", "one\ntwo\n")
	at.write("out/.git", "gitdir: "+filepath.ToSlash(t.TempDir())+"\n")
	at.git("init", "-q", "tree")
	at.git("-C", "tree", "config", "core.worktree", filepath.ToSlash(t.TempDir()))

	at.has(Question{Op: "status"}, "a.txt|")
	at.has(Question{Op: "diff", Path: "a.txt", Base: "index"}, "+two")
	at.has(Question{Op: "diff", Path: "a.txt", Base: "head"}, "+two")
	at.has(Question{Op: "log", Path: "a.txt"}, "first")
	at.has(Question{Op: "file", Path: "a.txt", Revision: "HEAD"}, "one")
	at.has(Question{Op: "commit", Revision: c}, "first")
	at.ask(Question{Op: "repos"})
	if _, err := os.Stat(filepath.Join(at.root, "PWNED")); err == nil {
		t.Fatal("a program of the repository was started")
	}
	for _, repo := range []string{"out", "tree"} {
		if _, code := at.ask(Question{Op: "status", Repo: repo}); code != NoRepo {
			t.Error(repo)
		}
	}
	// the folder of git lies outside what the person allowed
	at.p.Files = []string{filepath.Join(at.root, "tree")}
	if _, code := at.ask(Question{Op: "status"}); code != NoRepo {
		t.Error("a repository outside the folders allowed was read")
	}
}

func TestBadQuestionsAreRefused(t *testing.T) {
	at := made(t)
	for _, q := range []Question{{Op: "gc"}, {Op: "status", Repo: "../x"}, {Op: "diff", Path: "a", Base: "--output=x"}, {Op: "diff", Base: "head"}, {Op: "diff", Path: "a", Base: "parent", Revision: "main"},
		{Op: "file", Path: "a", Revision: "main"}, {Op: "log", From: "HEAD~1"}, {Op: "log", Skip: -1}, {Op: "log", Path: "a", Skip: skipInPath + 1}, {Op: "log", Query: "a\nb"}, {Op: "commit", Revision: "HEAD"},
		{Op: "log", Without: "main"}, {Op: "log", All: true, Path: "a"}, {Op: "compare", From: "main", Revision: strings.Repeat("1", 40)}, {Op: "blame"}, {Op: "blame", Path: "../a"}, {Op: "diff", Path: "a", Base: "head", Revision: strings.Repeat("1", 40)}} {
		if _, _, err := Read(context.Background(), at.p, at.root, q); err == nil {
			t.Errorf("%+v was taken", q)
		}
	}
}

func TestRoomAndTime(t *testing.T) {
	at := made(t)
	at.write("big", strings.Repeat("x", 100_000))
	at.git("add", ".")
	if out, code := run(context.Background(), Git(), at.root, clean(), 1000, "cat-file", "blob", ":0:big"); len(out) != 1000 || code != full {
		t.Error(len(out), code)
	}
	gone, stop := context.WithCancel(context.Background())
	stop()
	if _, code := run(gone, Git(), at.root, clean(), 1000, "cat-file", "--batch"); code != late && code != 0 {
		t.Error(code)
	}
	if s := string(whole([]byte("a\x00b\x00ha"), late)); s != "a\x00b\x00" {
		t.Error(s)
	}
}

func TestObjectsAreNotBorrowedFromOutside(t *testing.T) {
	away, at := made(t), made(t)
	away.write("key.txt", "outside")
	c := away.commit("theirs")
	at.write("a.txt", "one\n")
	at.commit("first")
	lend := filepath.Join(at.root, ".git", "objects", "info", "alternates")
	from := filepath.ToSlash(filepath.Join(away.root, ".git", "objects"))
	if err := os.WriteFile(lend, []byte(from+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := at.ask(Question{Op: "commit", Revision: c}); code != NoRepo {
		t.Error("a repository outside is read through another one", out)
	}
	// the person allowed both
	at.p.Files = append(at.p.Files, away.root)
	at.has(Question{Op: "commit", Revision: c}, "theirs")
}
