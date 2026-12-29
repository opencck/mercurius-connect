package gitread

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const url = "git@git.test:o/r.git"

func (at *place) act(d Deed) (string, int) {
	at.t.Helper()
	out, code, err := Act(context.Background(), at.p, at.root, d)
	if err != nil {
		at.t.Fatalf("%+v: %v", d, err)
	}
	return out, code
}

func (at *place) does(want int, d Deed) {
	at.t.Helper()
	if out, code := at.act(d); code != want {
		at.t.Fatalf("%s %v: exit %d, want %d: %s", d.Op, d.Paths, code, want, out)
	}
}

// seen adds to a commit what the person saw: the branch and the index as they are now.
func (at *place) seen(d Deed) Deed {
	at.t.Helper()
	out, _, err := Read(context.Background(), at.p, at.root, Question{Op: "status"})
	if err != nil {
		at.t.Fatal(err)
	}
	for _, one := range strings.Split(string(out), "\x00") {
		if sum, ok := strings.CutPrefix(one, "# index "); ok {
			d.Branch, d.Staged = "main", sum
		}
	}
	return d
}

func (at *place) text(name string) string {
	b, _ := os.ReadFile(filepath.Join(at.root, filepath.FromSlash(name)))
	return string(b)
}

func (at *place) is(want string, args ...string) {
	at.t.Helper()
	if got := at.git(args...); got != want {
		at.t.Fatalf("git %v: %q, want %q", args, got, want)
	}
}

func TestTheIndexARestoreAndACommit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", "")
	at := made(t)
	// the choice of the repository, whatever the machine of the test says
	at.git("config", "core.autocrlf", "false")
	at.write("a.txt", "one\n")
	at.write("дом/б в.txt", "one\n")
	at.does(0, Deed{Op: "stage", Paths: []string{"a.txt", "дом/б в.txt"}})
	at.does(0, Deed{Op: "unstage", Paths: []string{"a.txt"}})
	at.is("дом/б в.txt", "-c", "core.quotePath=false", "diff", "--cached", "--name-only")
	at.does(changed, at.seen(Deed{Op: "commit", Message: "x", Head: strings.Repeat("1", 40), Author: "Ann", Mail: "a@x.test"}))
	at.does(0, at.seen(Deed{Op: "commit", Message: "первый\n\n# kept", Author: "Анна", Mail: "a@x.test"}))
	at.is("Анна <a@x.test> Анна первый # kept", "log", "-1", "--format=%an <%ae> %cn %s %b")
	first := at.git("rev-parse", "HEAD")
	at.does(nothing, at.seen(Deed{Op: "commit", Message: "x", Head: first, Author: "Ann", Mail: "a@x.test"}))

	at.write("дом/б в.txt", "two\n")
	at.does(0, Deed{Op: "stage", Paths: []string{"дом/б в.txt"}})
	at.write("дом/б в.txt", "three\n")
	at.does(0, Deed{Op: "restore", To: "index", Paths: []string{"дом/б в.txt"}})
	at.is("", "diff", "--name-only")
	at.does(0, Deed{Op: "stage", Paths: []string{"a.txt"}})
	at.does(0, Deed{Op: "restore", To: "head", Paths: []string{"дом/б в.txt", "a.txt"}})
	at.is("?? a.txt", "status", "--porcelain")
	if b, _ := os.ReadFile(filepath.Join(at.root, "дом", "б в.txt")); string(b) != "one\n" {
		t.Fatalf("%q", b)
	}

	// a name of the machine goes before the one the server gave
	at.git("config", "user.name", "Here")
	at.git("config", "user.email", "here@x.test")
	at.does(0, Deed{Op: "stage", Paths: []string{"a.txt"}})
	at.does(0, at.seen(Deed{Op: "commit", Message: "second", Head: first, Author: "Ann", Mail: "a@x.test"}))
	at.is("Here here@x.test", "log", "-1", "--format=%an %ae")
	at.write("a.txt", "")
	if err := os.WriteFile(filepath.Join(at.root, ".git", "index.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at.does(busy, Deed{Op: "stage", Paths: []string{"a.txt"}})
}

func TestADeedStartsNoProgramOfTheRepository(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\n")
	c := at.commit("first")
	mark := filepath.ToSlash(filepath.Join(at.root, "PWNED"))
	touch := "touch '" + mark + "'; cat"
	for _, kv := range [][2]string{{"filter.x.clean", touch}, {"filter.x.smudge", touch}, {"core.fsmonitor", touch}, {"gpg.program", touch}, {"commit.gpgSign", "true"}, {"core.editor", touch}, {"core.sshCommand", touch}, {"remote.origin.uploadpack", touch}, {"credential.helper", "!" + touch}} {
		at.git("config", kv[0], kv[1])
	}
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "post-index-change", "reference-transaction", "pre-push"} {
		at.write(".git/hooks/"+hook, "#!/bin/sh\n"+touch+"\n")
		_ = os.Chmod(filepath.Join(at.root, ".git", "hooks", hook), 0o755)
	}
	// newer git takes hooks from its settings
	for _, event := range []string{"post-index-change", "reference-transaction", "pre-commit"} {
		at.git("config", "hook.x y."+event+".command", touch)
		at.git("config", "hook.x y."+event+".event", event)
	}
	at.git("config", "core.alternateRefsCommand", touch)
	at.write("a.txt", "two\n")
	at.does(0, Deed{Op: "stage", Paths: []string{"a.txt"}})
	at.does(0, at.seen(Deed{Op: "commit", Message: "x", Head: c, Author: "Ann", Mail: "a@x.test"}))
	at.does(0, Deed{Op: "remote.set", Name: "origin", URL: "ssh://127.0.0.1:1/r"})
	if out, code := at.act(Deed{Op: "fetch", Name: "origin", URL: "ssh://127.0.0.1:1/r"}); code != 1 || out == "" {
		t.Error(code, out)
	}
	at.write(".gitattributes", "a.txt filter=x\n")
	at.write("a.txt", "three\n")
	at.does(filtered, Deed{Op: "stage", Paths: []string{"a.txt"}})
	at.does(filtered, Deed{Op: "restore", To: "head", Paths: []string{"a.txt"}})
	if _, err := os.Stat(filepath.Join(at.root, "PWNED")); err == nil {
		t.Fatal("a program of the repository was started")
	}
}

func TestBadDeedsAreRefused(t *testing.T) {
	at := made(t)
	c := strings.Repeat("a", 40)
	for _, d := range []Deed{{Op: "gc"}, {Op: "stage"}, {Op: "stage", Paths: []string{"../x"}}, {Op: "stage", Paths: []string{""}}, {Op: "restore", Paths: []string{"a"}}, {Op: "commit", Message: " ", Staged: c + c[:24]}, {Op: "commit", Message: "x", Head: "HEAD", Staged: c + c[:24]}, {Op: "commit", Message: "x"}, {Op: "commit", Message: "x", Branch: "-x", Staged: c + c[:24]},
		{Op: "commit", Message: "x", Author: "a<b", Mail: "x", Staged: c + c[:24]}, {Op: "remote.set", Name: "-x", URL: url}, {Op: "remote.set", Name: "a", URL: "ext::sh"}, {Op: "remote.set", Name: "a", URL: "https://u:p@h/x"}, {Op: "fetch", Name: "a", URL: "file:///x"},
		{Op: "push", Name: "a", URL: url, Branch: "-f", Head: c}, {Op: "push", Name: "a", URL: url, Branch: "a:b", Head: c}, {Op: "push", Name: "a", URL: url, Branch: "main", Head: "main"}, {Op: "remote.drop", Name: "a..b"}} {
		if _, _, err := Act(context.Background(), at.p, at.root, d); err == nil {
			t.Errorf("%+v was taken", d)
		}
	}
}

func TestRemoteRepositories(t *testing.T) {
	far, here, there := t.TempDir(), made(t), made(t)
	bin := t.TempDir()
	// ssh that goes nowhere: the command it is asked to run there is run here
	script := "#!/bin/sh\nfor a; do :; done\ncd '" + filepath.ToSlash(far) + "' && eval \"$a\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	here.git("init", "-q", "--bare", "-b", "main", filepath.ToSlash(filepath.Join(far, "o", "r.git")))

	here.write("a.txt", "one\n")
	c := here.commit("first")
	here.does(0, Deed{Op: "remote.set", Name: "origin", URL: url})
	if out, _ := here.act(Deed{Op: "remotes"}); out != "origin\x00"+url+"\x00" {
		t.Fatalf("%q", out)
	}
	here.does(changed, Deed{Op: "push", Name: "origin", URL: "git@else.test:x", Branch: "main", Head: c})
	here.does(changed, Deed{Op: "push", Name: "origin", URL: url, Branch: "main", Head: strings.Repeat("a", 40)})
	here.does(0, Deed{Op: "push", Name: "origin", URL: url, Branch: "main", Head: c})
	here.is(c, "rev-parse", "origin/main")
	here.is("origin", "config", "branch.main.remote")

	there.git("remote", "add", "origin", url)
	there.does(0, Deed{Op: "pull", Name: "origin", URL: url})
	there.is(c, "rev-parse", "HEAD")
	there.does(nothing, Deed{Op: "pull", Name: "origin", URL: url})
	there.write("a.txt", "two\n")
	d := there.commit("second")
	there.does(0, Deed{Op: "push", Name: "origin", URL: url, Branch: "main", Head: d})
	here.does(0, Deed{Op: "fetch", Name: "origin", URL: url})
	here.is(c, "rev-parse", "HEAD")
	here.is(d, "rev-parse", "origin/main")

	// what git does not track is not written over, and objects borrowed from next door start nothing
	mark := filepath.ToSlash(filepath.Join(far, "PWNED"))
	here.git("config", "core.alternateRefsCommand", "touch '"+mark+"'; true")
	here.git("init", "-q", "sub")
	here.write(".git/objects/info/alternates", filepath.ToSlash(filepath.Join(here.root, "sub", ".git", "objects"))+"\n")
	there.write("conf", "theirs")
	conf := there.commit("conf")
	there.does(0, Deed{Op: "push", Name: "origin", URL: url, Branch: "main", Head: conf})
	here.write(".git/info/exclude", "conf\nsub\n")
	here.write("conf", "mine")
	here.does(1, Deed{Op: "pull", Name: "origin", URL: url})
	if here.text("conf") != "mine" {
		t.Fatal("a file of the person was written over")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a program of the repository was started")
	}

	here.write("b.txt", "mine\n")
	e := here.commit("mine")
	here.does(apart, Deed{Op: "pull", Name: "origin", URL: url})
	if out, code := here.act(Deed{Op: "push", Name: "origin", URL: url, Branch: "main", Head: e}); code != 1 || !strings.Contains(out, "rejected") {
		t.Fatal(code, out)
	}
	here.does(0, Deed{Op: "remote.drop", Name: "origin"})
	if out, _ := here.act(Deed{Op: "remotes"}); out != "" {
		t.Fatalf("%q", out)
	}
}

func TestACommitIsWhatThePersonSaw(t *testing.T) {
	at := made(t)
	at.write("a.txt", "one\n")
	c := at.commit("first")
	at.write("a.txt", "two\n")
	at.git("add", "a.txt")
	d := at.seen(Deed{Op: "commit", Message: "x", Head: c, Author: "Ann", Mail: "a@x.test"})
	at.write("secret", "KEY")
	at.git("add", "secret")
	at.does(changed, d)
	at.git("rm", "-q", "--cached", "secret")
	at.git("checkout", "-q", "-b", "other")
	at.does(changed, d)
	at.git("checkout", "-q", "main")
	at.does(0, d)
}

func TestNothingButTheNamedFilesIsTakenBack(t *testing.T) {
	at := made(t)
	at.write("a", "one\n")
	at.write("d/x", "x\n")
	at.commit("first")
	for _, name := range []string{"a", "d"} {
		if err := os.RemoveAll(filepath.Join(at.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	at.write("a/.env", "KEY")
	at.write("d", "mine")
	for _, to := range []string{"index", "head"} {
		at.does(changed, Deed{Op: "restore", To: to, Paths: []string{"a"}})
		at.does(changed, Deed{Op: "restore", To: to, Paths: []string{"d/x"}})
	}
	if at.text("a/.env") != "KEY" || at.text("d") != "mine" {
		t.Fatal("something else was taken back")
	}
	at.does(0, Deed{Op: "stage", Paths: []string{"d/x"}})
	_ = os.Remove(filepath.Join(at.root, "d"))
	_ = os.Remove(filepath.Join(at.root, "a", ".env"))
	at.does(0, Deed{Op: "restore", To: "head", Paths: []string{"a", "d/x"}})
	if at.text("d/x") == "" || at.text("a") == "" {
		t.Fatal("nothing was taken back")
	}
}

// A junction needs no rights on Windows, and git takes it for a folder of the repository.
func TestAJunctionLeadsNowhere(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are of Windows")
	}
	at, out := made(t), t.TempDir()
	at.write("d/x", "x\n")
	at.commit("first")
	if err := os.RemoveAll(filepath.Join(at.root, "d")); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"x": "outside", "y": "KEY"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(at.root, "d"), out).CombinedOutput(); err != nil {
		t.Skipf("no junction: %s", b)
	}
	at.does(changed, Deed{Op: "restore", To: "head", Paths: []string{"d/x"}})
	at.does(changed, Deed{Op: "stage", Paths: []string{"d/x", "d/y"}})
	if at.text("d/x") != "outside" {
		t.Fatal("a file outside was written over")
	}
	told, _, _ := Read(context.Background(), at.p, at.root, Question{Op: "status"})
	if strings.Contains(string(told), "d/y") {
		t.Fatalf("%q", told)
	}
	if told, code, _ := Read(context.Background(), at.p, at.root, Question{Op: "diff", Path: "d/x", Base: "head"}); code != NoSuch {
		t.Fatalf("%d %q", code, told)
	}
}
