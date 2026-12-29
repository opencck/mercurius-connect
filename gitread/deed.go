package gitread

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/shell"
)

// Exits of a deed, those of the sandbox (GitDeed of the main repository).
const (
	nothing  = 5
	filtered = 6
	busy     = 7
	changed  = 9
	apart    = 10
	nobody   = 11
)

const (
	pathsMax = 5000
	netFor   = 110 * time.Second
	outMax   = 4000
	treeMax  = 64_000_000
)

var (
	remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	branchName = regexp.MustCompile("^[^\x00-\x20\x7f~^:?*\\[\\\\-][^\x00-\x20\x7f~^:?*\\[\\\\]*$")
	branchOdd  = regexp.MustCompile(`^/|(^|/)\.|\.\.|//|@\{|/$|\.$|\.lock(/|$)`)
	printable  = regexp.MustCompile(`^[\x21-\x7e]+$`)
	addresses  = func() []*regexp.Regexp {
		host := `[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?`
		return []*regexp.Regexp{
			regexp.MustCompile(`^https://` + host + `(:\d{1,5})?/[^?#\\]+$`),
			regexp.MustCompile(`^ssh://([A-Za-z0-9_][A-Za-z0-9._-]{0,63}@)?` + host + `(:\d{1,5})?/[^?#\\]+$`),
			regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}@` + host + `:[^:\\-][^\\]*$`),
		}
	}()
)

// Deed is what a person does to a repository from the app: Op is stage, unstage, restore, commit, remotes, remote.set,
// remote.drop, fetch, pull or push; the rest — what it needs.
type Deed struct {
	Op    string   `json:"op"`
	Repo  string   `json:"repo"`
	Paths []string `json:"paths"`
	// To of restore: index or head
	To      string `json:"to"`
	Message string `json:"message"`
	// Head is the commit the person saw; "" — none yet
	Head string `json:"head"`
	Name string `json:"name"`
	URL  string `json:"url"`
	// Branch and Staged of a commit: the branch the person saw, "" — none, and the print of the index told with the status
	Branch string `json:"branch"`
	Staged string `json:"staged"`
	// Author and Mail stand in a commit when this machine has no name of its own
	Author string `json:"author"`
	Mail   string `json:"mail"`
}

// Act does a deed in a repository below root and returns what git printed and the exit. The repository is as untrusted
// as in Read: no hook, filter or signature starts, a file with a filter is refused. What talks to a remote repository
// does it from a clean folder that borrows the objects: git with the access of the person never reads the settings of
// the repository.
//
// spec: brief/connections.md#действия-git-на-машине
// spec: brief/client-app.md#действия-git-и-удалённые-репозитории
func Act(ctx context.Context, p shell.Policy, root string, d Deed) (string, int, error) {
	git := Git()
	if git == "" {
		return "", 0, &shell.Refused{Reason: "no git on this machine"}
	}
	if !d.good() {
		return "", 0, &shell.Refused{Reason: "a bad deed on a repository"}
	}
	// git cut short in the middle leaves its lock: a deed here ends by itself, only the network is let go
	r := enter(context.WithoutCancel(ctx), p, git, root, d.Repo)
	if r == nil {
		return "", NoRepo, nil
	}
	if d.Op != "remotes" {
		if _, err := os.Lstat(filepath.Join(r.dir, "index.lock")); err == nil {
			return "", busy, nil
		}
	}
	var out string
	code := 0
	switch d.Op {
	case "stage":
		out, code = r.stage(d.Paths)
	case "unstage":
		out, code = r.unstage(d.Paths)
	case "restore":
		out, code = r.restore(d.Paths, d.To == "head")
	case "commit":
		out, code = r.record(d)
	case "remotes":
		out = r.remotes()
	case "remote.set":
		out, code = r.point(d.Name, d.URL)
	case "remote.drop":
		out, code = r.does(nil, "remote", "remove", d.Name)
	case "fetch", "pull":
		out, code = r.fetch(ctx, d.Name, d.URL, d.Op == "pull")
	case "push":
		out, code = r.push(ctx, d)
	}
	return out, code, nil
}

func (d Deed) good() bool {
	if _, err := files.Below(".", d.Repo); d.Repo != "" && err != nil {
		return false
	}
	switch d.Op {
	case "stage", "unstage", "restore":
		if len(d.Paths) == 0 || len(d.Paths) > pathsMax || (d.Op == "restore" && d.To != "index" && d.To != "head") {
			return false
		}
		for _, path := range d.Paths {
			if _, err := files.Below(".", path); path == "" || err != nil {
				return false
			}
		}
		return true
	case "commit":
		return strings.TrimSpace(d.Message) != "" && len(d.Message) <= messageMax && utf8.ValidString(d.Message) && !strings.ContainsRune(d.Message, 0) &&
			(d.Head == "" || hash.MatchString(d.Head)) && (d.Branch == "" || goodBranch(d.Branch)) && len(d.Staged) == 64 && ((d.Author == "" && d.Mail == "") || (word(d.Author) && word(d.Mail)))
	case "remotes":
		return true
	case "remote.drop":
		return goodName(d.Name)
	case "remote.set", "fetch", "pull":
		return goodName(d.Name) && goodURL(d.URL)
	case "push":
		return goodName(d.Name) && goodURL(d.URL) && goodBranch(d.Branch) && hash.MatchString(d.Head)
	}
	return false
}

func word(s string) bool {
	return s != "" && len(s) <= 400 && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) && !strings.ContainsAny(s, "<>")
}

func goodName(s string) bool {
	return remoteName.MatchString(s) && !strings.Contains(s, "..") && !strings.HasSuffix(s, ".lock") && !strings.HasSuffix(s, ".")
}

func goodBranch(s string) bool {
	return len(s) <= 200 && utf8.ValidString(s) && branchName.MatchString(s) && !branchOdd.MatchString(s) && s != "@" && s != "HEAD"
}

// goodURL — https or ssh, nothing that lets in, no program, no file.
func goodURL(s string) bool {
	if len(s) > 1000 || !printable.MatchString(s) {
		return false
	}
	for _, one := range addresses {
		if one.MatchString(s) {
			return true
		}
	}
	return false
}

// does runs a command that changes the repository: what it said, errors too, and 0 or 1.
func (r *repo) does(in []byte, args ...string) (string, int) {
	out, code := start(r.ctx, r.git, r.at, r.env, outMax, call{in: in, errors: true, time: netFor}, append(append([]string{}, r.args...), append([]string{"-c", "core.safecrlf=false"}, args...)...)...)
	if code != 0 {
		return string(out), 1
	}
	return "", 0
}

// each gives a command the paths by its input: a line of arguments is short on Windows.
func (r *repo) each(paths []string, args ...string) (string, int) {
	if len(paths) == 0 {
		return "", 0
	}
	return r.does([]byte(strings.Join(paths, "\x00")+"\x00"), append(args, "--pathspec-from-file=-", "--pathspec-file-nul")...)
}

// unfiltered — none of the paths has a filter.
func (r *repo) unfiltered(paths []string) bool {
	out, code := start(r.ctx, r.git, r.at, r.env, treeMax, call{in: []byte(strings.Join(paths, "\x00") + "\x00"), time: oneFor}, append(append([]string{}, r.args...), "check-attr", "-z", "--stdin", "filter")...)
	words := strings.Split(string(out), "\x00")
	if code != 0 || len(words) < 3*len(paths) {
		return false
	}
	for i := 2; i < len(words); i += 3 {
		if words[i] != "unspecified" && words[i] != "unset" {
			return false
		}
	}
	return true
}

// plain — no attribute of the commit names a filter.
func (r *repo) plain(commit string) bool {
	out, code := r.ask(treeMax, "ls-tree", "-r", "-z", "--name-only", commit)
	if code != 0 {
		return false
	}
	for _, path := range strings.Split(string(out), "\x00") {
		if path != ".gitattributes" && !strings.HasSuffix(path, "/.gitattributes") {
			continue
		}
		text, code := r.ask(textMax, "cat-file", "blob", commit+":"+path)
		if code != 0 || bytes.Contains(text, []byte("filter=")) {
			return false
		}
	}
	return true
}

func (r *repo) head() string { return r.line("rev-parse", "-q", "--verify", "HEAD") }

// through — a link or a file stands where a folder on the way to the file was.
func (r *repo) through(path string) bool {
	at := r.at
	parts := strings.Split(path, "/")
	for _, part := range parts[:len(parts)-1] {
		at = filepath.Join(at, part)
		if st, err := os.Lstat(at); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func (r *repo) stage(paths []string) (string, int) {
	if !r.unfiltered(paths) {
		return "", filtered
	}
	add, gone := []string{}, []string{}
	for _, path := range paths {
		if r.away(path) {
			return "", changed
		}
		if r.through(path) {
			gone = append(gone, path)
			continue
		}
		at := filepath.Join(r.at, filepath.FromSlash(path))
		// a folder where a file was: what lies in it was not asked for
		if st, err := os.Lstat(at); err == nil && st.IsDir() {
			if _, err := os.Lstat(filepath.Join(at, ".git")); err != nil {
				gone = append(gone, path)
				continue
			}
		}
		add = append(add, path)
	}
	if out, code := r.each(gone, "rm", "-q", "-f", "--cached", "--ignore-unmatch"); code != 0 {
		return out, code
	}
	return r.each(add, "add", "-A")
}

func (r *repo) unstage(paths []string) (string, int) {
	if r.head() == "" {
		return r.each(paths, "rm", "-q", "-f", "--cached", "--ignore-unmatch")
	}
	return r.each(paths, "reset", "-q", "HEAD")
}

func (r *repo) restore(paths []string, head bool) (string, int) {
	if !r.unfiltered(paths) {
		return "", filtered
	}
	// git makes way for a file by whatever it takes: a folder with something in it, or a file where a folder was, was not
	// asked for
	for _, path := range paths {
		at := filepath.Join(r.at, filepath.FromSlash(path))
		if r.away(path) || r.through(path) {
			return "", changed
		}
		if st, err := os.Lstat(at); err == nil && st.IsDir() {
			if _, err := os.Lstat(filepath.Join(at, ".git")); err != nil {
				if in, err := os.ReadDir(at); err != nil || len(in) > 0 {
					return "", changed
				}
			}
		}
	}
	if !head {
		return r.each(paths, "restore", "--worktree", "--no-recurse-submodules")
	}
	if r.head() == "" {
		return "", NoSuch
	}
	has := map[string]bool{}
	for from, size, i := 0, 0, 0; i <= len(paths); i++ {
		if i < len(paths) && size < 8000 {
			size += len(paths[i]) + 3
			continue
		}
		out, code := r.ask(treeMax, append([]string{"ls-tree", "-z", "--name-only", "HEAD", "--"}, paths[from:i]...)...)
		if code != 0 {
			return "", 1
		}
		for _, path := range strings.Split(string(out), "\x00") {
			has[path] = true
		}
		if i == len(paths) {
			break
		}
		from, size = i, len(paths[i])+3
	}
	there, added := []string{}, []string{}
	for _, path := range paths {
		if has[path] {
			there = append(there, path)
		} else {
			added = append(added, path)
		}
	}
	if out, code := r.each(added, "reset", "-q", "HEAD"); code != 0 {
		return out, code
	}
	return r.each(there, "restore", "--source=HEAD", "--staged", "--worktree", "--no-recurse-submodules")
}

func (r *repo) record(d Deed) (string, int) {
	if r.head() != d.Head || r.line("symbolic-ref", "-q", "--short", "HEAD") != d.Branch || r.mark() != d.Staged {
		return "", changed
	}
	if _, err := os.Lstat(filepath.Join(r.dir, "MERGE_HEAD")); err != nil {
		if _, code := r.ask(1000, "diff", "--cached", "--quiet", "--no-ext-diff", "--no-textconv", "--ignore-submodules=dirty"); code == 0 {
			return "", nothing
		}
	}
	name, mail := r.person("user.name"), r.person("user.email")
	if name == "" || mail == "" {
		if name, mail = d.Author, d.Mail; name == "" || mail == "" {
			return "", nobody
		}
	}
	one := *r
	one.env = append(append([]string{}, r.env...), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+mail, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+mail)
	return one.does([]byte(d.Message), "-c", "core.logAllRefUpdates=true", "commit", "-q", "--no-verify", "--no-gpg-sign", "--cleanup=whitespace", "-F", "-")
}

// person is a setting that names the person here: of the repository, else of the person, else of the system.
func (r *repo) person(key string) string {
	if s := r.line("config", "--get", key); s != "" {
		return s
	}
	for _, scope := range []string{"--global", "--system"} {
		if out, code := run(r.ctx, r.git, "", append(base(), "LC_ALL=C"), 1000, "config", scope, "--includes", "--get", key); code == 0 {
			if s := strings.TrimRight(string(out), "\r\n"); s != "" {
				return s
			}
		}
	}
	return ""
}

func (r *repo) remotes() string {
	var b strings.Builder
	names := strings.Split(r.line("remote"), "\n")
	for _, name := range names[:min(len(names), 50)] {
		if name = strings.TrimSpace(name); name != "" {
			url := r.line("config", "--get", "remote."+name+".url")
			b.WriteString(name + "\x00" + url[:min(len(url), 2000)] + "\x00")
		}
	}
	return b.String()
}

func (r *repo) point(name, url string) (string, int) {
	if _, code := r.ask(10_000, "config", "--get-regexp", `^remote\.`+regexp.QuoteMeta(name)+`\.`); code != 0 {
		return r.does(nil, "remote", "add", "--", name, url)
	}
	out, code := r.does(nil, "config", "--replace-all", "remote."+name+".url", url)
	if code == 0 {
		r.ask(1000, "config", "--unset-all", "remote."+name+".pushurl")
	}
	return out, code
}

// the address is the one that was shown: another may have written it since.
func (r *repo) shown(name, url string) bool {
	return r.line("config", "--get", "remote."+name+".url") == url
}

func (r *repo) fetch(ctx context.Context, name, url string, merge bool) (string, int) {
	if !r.shown(name, url) {
		return "", changed
	}
	dir, done, err := r.clean()
	if err != nil {
		return "", 1
	}
	defer done()
	if out, code := r.net(ctx, dir, "fetch", "-q", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", url, "+refs/heads/*:refs/new/*", "+refs/tags/*:refs/newtags/*"); code != 0 {
		return out, 1
	}
	to := "refs/remotes/" + name + "/"
	into := *r
	into.env = append(append([]string{}, r.env...), "GIT_ALLOW_PROTOCOL=file")
	// no setting of the repository gives this folder another address
	into.args = append(append([]string{}, r.args...), "-c", "url."+dir+".insteadOf="+dir)
	if out, code := into.does(nil, "fetch", "-q", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--prune", dir, "+refs/new/*:"+to+"*"); code != 0 {
		return strings.ReplaceAll(out, dir, ""), 1
	}
	// a tag that is here already stays as it is
	into.does(nil, "fetch", "-q", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", dir, "refs/newtags/*:refs/tags/*")
	if !merge {
		return "", 0
	}
	branch := r.line("symbolic-ref", "-q", "--short", "HEAD")
	if branch == "" {
		return "", NoSuch
	}
	up := strings.TrimPrefix(r.line("config", "--get", "branch."+branch+".merge"), "refs/heads/")
	if up == "" || r.line("config", "--get", "branch."+branch+".remote") != name {
		up = branch
	}
	commit := r.line("rev-parse", "-q", "--verify", to+up+"^{commit}")
	if commit == "" {
		return "", NoSuch
	}
	if r.head() != "" {
		if _, code := r.ask(1000, "merge-base", "--is-ancestor", commit, "HEAD"); code == 0 {
			return "", nothing
		}
		if _, code := r.ask(1000, "merge-base", "--is-ancestor", "HEAD", commit); code != 0 {
			return "", apart
		}
	}
	if !r.plain(commit) {
		return "", filtered
	}
	return r.does(nil, "-c", "core.logAllRefUpdates=true", "merge", "-q", "--ff-only", "--no-overwrite-ignore", "--no-verify-signatures", commit)
}

func (r *repo) push(ctx context.Context, d Deed) (string, int) {
	ref := "refs/heads/" + d.Branch
	if !r.shown(d.Name, d.URL) || r.line("rev-parse", "-q", "--verify", ref) != d.Head {
		return "", changed
	}
	if !r.plain(d.Head) {
		return "", filtered
	}
	dir, done, err := r.clean()
	if err != nil {
		return "", 1
	}
	defer done()
	if out, code := r.net(ctx, dir, "push", "-q", "--porcelain", d.URL, d.Head+":"+ref); code != 0 {
		return out, 1
	}
	r.ask(1000, "update-ref", "refs/remotes/"+d.Name+"/"+d.Branch, d.Head)
	if key := "branch." + d.Branch; r.line("config", "--get", key+".merge") == "" {
		r.ask(1000, "config", key+".remote", d.Name)
		r.ask(1000, "config", key+".merge", ref)
	}
	return "", 0
}

// clean makes a bare folder with nothing of the repository but its objects, and what removes it.
func (r *repo) clean() (string, func(), error) {
	common, err := filepath.EvalSymlinks(filepath.FromSlash(r.line("rev-parse", "--path-format=absolute", "--git-common-dir")))
	if err != nil {
		return "", nil, err
	}
	top, err := os.MkdirTemp("", "mercurius-git-")
	if err != nil {
		return "", nil, err
	}
	done := func() { _ = os.RemoveAll(top) }
	dir := filepath.Join(top, "n")
	if _, code := run(r.ctx, r.git, top, clean(), 1000, "init", "-q", "--bare", "--template=", "--object-format="+r.line("rev-parse", "--show-object-format"), dir); code != 0 {
		done()
		return "", nil, io.ErrUnexpectedEOF
	}
	info := filepath.Join(dir, "objects", "info")
	err = os.MkdirAll(info, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(info, "alternates"), []byte(filepath.ToSlash(filepath.Join(common, "objects"))+"\n"), 0o600)
	}
	if err != nil {
		done()
		return "", nil, err
	}
	if b, err := os.ReadFile(filepath.Join(common, "shallow")); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "shallow"), b, 0o600)
	}
	// what is here already need not come again
	out, _ := r.ask(200_000, "for-each-ref", "--count=2000", "--format=%(objectname)", "refs/heads", "refs/remotes", "refs/tags")
	var refs strings.Builder
	known := map[string]bool{}
	for _, one := range strings.Fields(string(out)) {
		if hash.MatchString(one) && !known[one] {
			known[one] = true
			refs.WriteString("create refs/old/" + one + " " + one + "\n")
		}
	}
	start(r.ctx, r.git, dir, clean(), 1000, call{in: []byte(refs.String()), time: oneFor}, "--git-dir=.", "update-ref", "--stdin")
	return dir, done, nil
}

// net runs git in the clean folder with the settings of the person, who gets in as they do: a helper of passwords, an
// agent of ssh. It asks nobody anything.
func (r *repo) net(ctx context.Context, dir string, args ...string) (string, int) {
	env := append(base(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GCM_INTERACTIVE=never", "GIT_ALLOW_PROTOCOL=https:ssh", "SSH_ASKPASS_REQUIRE=never", "NoDefaultCurrentDirectoryInExePath=1")
	if _, code := run(ctx, r.git, dir, env, 1000, "--git-dir=.", "config", "--get", "core.sshCommand"); code != 0 {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	out, code := start(ctx, r.git, dir, env, outMax, call{errors: true, time: netFor}, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "http.followRedirects=false",
		"-c", "http.lowSpeedLimit=100", "-c", "http.lowSpeedTime=30", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "push.gpgSign=false", "-c", "push.followTags=false", "-c", "fetch.fsckObjects=false", "--git-dir=."}, args...)...)
	return strings.ReplaceAll(string(out), dir, ""), code
}
