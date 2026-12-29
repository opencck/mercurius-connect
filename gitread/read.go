package gitread

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/shell"
)

// The bounds are those of the questions of the sandbox (GitReading of the main repository).
const (
	reposMax   = 50
	atOnce     = 4
	depth      = 3
	recordsMax = 5000
	textMax    = 524_288
	page       = 100
	messageMax = 16_384
	branchMax  = 300
	skipMax    = 100_000
	skipInPath = 5_000
	filtersMax = 200
	fields     = "%H%x00%P%x00%an%x00%ae%x00%at%x00%D%x00%s"
	// a tag stands for its commit
	branchFields = "%(refname)%00%(if)%(*objectname)%(then)%(*objectname)%00%(*objecttype)%00%(*committerdate:unix)%00%(*contents:subject)%(else)%(objectname)%00%(objecttype)%00%(committerdate:unix)%00%(contents:subject)%(end)%00%(HEAD)%00"
)

// Exits of a question: there is no such repository; there is no such file, commit or name.
const (
	NoRepo = 3
	NoSuch = 4
)

var (
	marks = []string{"--decorate=full", "--decorate-refs=HEAD", "--decorate-refs=refs/heads/*", "--decorate-refs=refs/tags/*", "--decorate-refs=refs/remotes/*", "--no-mailmap", "--no-show-signature", "--no-notes"}
	plain = []string{"--no-color", "--no-ext-diff", "--no-textconv"}
	hash  = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	begin = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	// folders no repository of a person is looked for in
	passed = []string{"node_modules", "vendor", ".cache", ".local", ".npm", ".venv"}
)

// Question of the explorer. Op is repos, status, diff, file, log, commit, branches, compare or blame; the rest — what the question needs.
type Question struct {
	Op       string `json:"op"`
	Repo     string `json:"repo"`
	Path     string `json:"path"`
	Base     string `json:"base"`
	Revision string `json:"revision"`
	From     string `json:"from"`
	Skip     int    `json:"skip"`
	Query    string `json:"query"`
	By       string `json:"by"`
	// of a log: down from every branch and tag; not what this commit has behind it
	All     bool   `json:"all"`
	Without string `json:"without"`
}

// repo is a repository entered: its folder and how git is asked there.
type repo struct {
	ctx  context.Context
	git  string
	at   string
	env  []string
	args []string
	dir  string
}

func (r *repo) ask(max int, args ...string) ([]byte, int) {
	return run(r.ctx, r.git, r.at, r.env, max, append(slices.Clone(r.args), args...)...)
}

// one line git answered with; "" — it failed.
func (r *repo) line(args ...string) string {
	out, code := r.ask(10_000, args...)
	if code != 0 {
		return ""
	}
	return strings.TrimRight(string(out), "\r\n")
}

// Read answers a question about the repositories below root, a real path inside the folders the policy allows: what the
// same question of the sandbox prints, and its exit.
func Read(ctx context.Context, p shell.Policy, root string, q Question) ([]byte, int, error) {
	git := Git()
	if git == "" {
		return nil, 0, &shell.Refused{Reason: "no git on this machine"}
	}
	if q.Op == "repos" {
		return repos(ctx, p, git, root), 0, nil
	}
	if !q.good() {
		return nil, 0, &shell.Refused{Reason: "a bad question about a repository"}
	}
	r := enter(ctx, p, git, root, q.Repo)
	if r == nil {
		return nil, NoRepo, nil
	}
	var out []byte
	code := 0
	switch q.Op {
	case "status":
		out = r.status()
	case "diff":
		out, code = r.diff(q)
	case "file":
		out, code = r.file(q)
	case "log":
		out, code = r.log(q)
	case "commit":
		out, code = r.commit(q)
	case "branches":
		out = r.branches()
	case "compare":
		out, code = r.compare(q)
	case "blame":
		out, code = r.blame(q)
	}
	return out, code, nil
}

// good — every word that goes to git is what it must be; paths are checked where they are joined.
func (q Question) good() bool {
	for _, path := range []string{q.Repo, q.Path, q.From} {
		if _, err := files.Below(".", path); path != "" && err != nil {
			return false
		}
	}
	switch q.Op {
	case "status", "branches":
		return true
	case "compare":
		return hash.MatchString(q.From) && hash.MatchString(q.Revision)
	case "blame":
		return q.Path != ""
	case "diff":
		if q.Path == "" {
			return false
		}
		if q.Base == "parent" {
			return hash.MatchString(q.Revision)
		}
		if q.Revision != "" {
			return hash.MatchString(q.Base) && hash.MatchString(q.Revision)
		}
		return q.Base == "index" || q.Base == "staged" || q.Base == "head" || hash.MatchString(q.Base)
	case "file":
		return q.Path != "" && (q.Revision == "index" || q.Revision == "HEAD" || hash.MatchString(q.Revision))
	case "log":
		most := skipMax
		if q.Path != "" {
			most = skipInPath
		}
		if q.Without != "" && !hash.MatchString(q.Without) || q.All && (q.Without != "" || q.Path != "") {
			return false
		}
		return (q.From == "" || hash.MatchString(q.From)) && q.Skip >= 0 && q.Skip <= most && len(q.Query) <= 800 && utf8.ValidString(q.Query) && !strings.ContainsFunc(q.Query, unicode.IsControl)
	case "commit":
		return hash.MatchString(q.Revision)
	}
	return false
}

func same(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

// enter goes into a repository; nil — it is none, is broken, is reached through a link, or its folder or that of git
// lies outside the folders allowed.
func enter(ctx context.Context, p shell.Policy, git, root, path string) *repo {
	at, err := files.Below(root, path)
	if err != nil {
		return nil
	}
	real, err := filepath.EvalSymlinks(at)
	if err != nil || (real != filepath.Clean(at) && !(runtime.GOOS == "windows" && strings.EqualFold(real, filepath.Clean(at)))) || !files.Inside(p, real) {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(real, ".git")); err != nil {
		return nil
	}
	args := []string{}
	for _, s := range settings {
		args = append(args, "-c", s)
	}
	r := &repo{ctx: ctx, git: git, at: real, env: clean(), args: append(args, "--no-pager")}
	if top := r.line("rev-parse", "--show-toplevel"); top == "" || !same(top, real) {
		return nil
	}
	r.dir = r.line("rev-parse", "--absolute-git-dir")
	for _, dir := range []string{r.dir, r.line("rev-parse", "--path-format=absolute", "--git-common-dir")} {
		if at, err := filepath.EvalSymlinks(filepath.FromSlash(dir)); dir == "" || err != nil || !files.Inside(p, at) {
			return nil
		}
	}
	if !lent(p, r.line("rev-parse", "--path-format=absolute", "--git-path", "objects"), 0) {
		return nil
	}
	// the filters of the repository are programs: each is left with no command; a hook may be a setting too, and
	// core.hooksPath is not about those
	out, code := r.ask(100_000, "config", "--name-only", "-z", "--get-regexp", `^(filter|hook)\.|`+inert)
	if code == late || code == full {
		return nil
	}
	n := 0
	chosen := map[string]bool{}
	for _, key := range strings.Split(string(out), "\x00") {
		value := ""
		switch {
		case strings.HasPrefix(key, "core."):
			chosen[key] = true
			continue
		case strings.HasPrefix(key, "hook."):
			at := strings.LastIndexByte(key, '.')
			if at < len("hook.") {
				continue
			}
			key, value = key[:at]+".enabled", "false"
		case strings.HasSuffix(key, ".clean"), strings.HasSuffix(key, ".smudge"), strings.HasSuffix(key, ".process"):
		case strings.HasSuffix(key, ".required"):
			value = "false"
		default:
			continue
		}
		i := strconv.Itoa(n)
		r.env = append(r.env, "GIT_CONFIG_KEY_"+i+"="+key, "GIT_CONFIG_VALUE_"+i+"="+value)
		if n++; n > filtersMax {
			return nil
		}
	}
	r.env = append(r.env, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
	// what the repository says itself goes before the settings of the person
	theirs := []string{}
	for _, one := range personal(ctx, git) {
		if key, _, _ := strings.Cut(one, "="); !chosen[key] {
			theirs = append(theirs, "-c", one)
		}
	}
	r.args = append(theirs, r.args...)
	return r
}

// lent — the folders the repository takes objects from lie inside the folders allowed: objects/info/alternates may name
// any repository of the machine, and those may take from others in turn.
func lent(p shell.Policy, objects string, deep int) bool {
	at, err := filepath.EvalSymlinks(filepath.FromSlash(objects))
	if objects == "" || err != nil || !files.Inside(p, at) || deep > 5 {
		return false
	}
	f, err := os.Open(filepath.Join(at, "info", "alternates"))
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 20_001))
	if err != nil || len(b) > 20_000 {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" || line[0] == '#' {
			continue
		}
		// a quoted name is written so by git for names with odd characters: it is not worth taking apart
		if line[0] == '"' {
			return false
		}
		from := filepath.FromSlash(line)
		if !filepath.IsAbs(from) {
			from = filepath.Join(at, from)
		}
		// one that is not there gives nothing
		if _, err := os.Stat(from); os.IsNotExist(err) {
			continue
		}
		if !lent(p, from, deep+1) {
			return false
		}
	}
	return true
}

// repos names the repositories of a folder, the nearest first.
func repos(ctx context.Context, p shell.Policy, git, root string) []byte {
	type place struct {
		path  string
		depth int
	}
	at := []place{}
	until := time.Now().Add(5 * time.Second)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil || time.Now().After(until) {
			return filepath.SkipAll
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		deep := strings.Count(rel, "/") + 1
		if rel == "." {
			rel, deep = "", 0
		}
		if d.Name() == ".git" && rel != "" {
			at = append(at, place{strings.TrimSuffix(strings.TrimSuffix(rel, ".git"), "/"), deep})
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && rel != "" && (deep > depth || slices.Contains(passed, d.Name())) {
			return filepath.SkipDir
		}
		return nil
	})
	sort.SliceStable(at, func(i, j int) bool { return at[i].depth < at[j].depth })
	at = at[:min(len(at), reposMax)]
	told := make([]string, len(at))
	tell := func(i int) {
		one := at[i]
		r := enter(ctx, p, git, root, one.path)
		if r == nil {
			return
		}
		kind := "repository"
		if st, err := os.Lstat(filepath.Join(r.at, ".git")); err == nil && !st.IsDir() {
			kind = "submodule"
		}
		told[i] = "r" + kind + "\t" + r.line("rev-parse", "-q", "--verify", "--short", "HEAD") + "\t" + r.line("symbolic-ref", "-q", "--short", "HEAD") + "\t" + one.path + "\x00"
	}
	// a repository takes several commands, and starting one is slow on Windows
	var all sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i := range at {
		all.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; all.Done() }()
			tell(i)
		}()
	}
	all.Wait()
	return []byte(strings.Join(told, ""))
}

// whole cuts what was printed by half at the end: only the records that ended stay.
func whole(out []byte, code int) []byte {
	if code == late || code == full {
		return out[:bytes.LastIndexByte(out, 0)+1]
	}
	return out
}

func end(code int) string { return "end" + strconv.Itoa(code) + "\x00" }

// mark is a print of what is in the index and not in the commit; "" — git did not tell.
func (r *repo) mark() string {
	out, code := r.ask(treeMax, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-abbrev", "--no-ext-diff", "--no-textconv", "--ignore-submodules=dirty")
	if code != 0 {
		return ""
	}
	sum := sha256.Sum256(out)
	return hex.EncodeToString(sum[:])
}

// away — on Windows a folder on the way to the path, or the path itself, is a junction or a link: git takes a junction
// for a folder and goes through it, wherever it leads.
func (r *repo) away(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	at := r.at
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		at = filepath.Join(at, part)
		if st, err := os.Stat(at); err != nil || !st.IsDir() {
			return false
		}
		if st, err := os.Lstat(at); err == nil && st.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return true
		}
	}
	return false
}

// inside leaves out the new files behind a junction: they are not of this repository.
func (r *repo) inside(out []byte) []byte {
	if runtime.GOOS != "windows" {
		return out
	}
	known, kept := map[string]bool{}, make([]byte, 0, len(out))
	for _, one := range bytes.SplitAfter(out, []byte{0}) {
		if bytes.HasPrefix(one, []byte("? ")) || bytes.HasPrefix(one, []byte("! ")) {
			dir := string(one[2 : len(one)-1])
			dir = dir[:strings.LastIndexByte(strings.TrimSuffix(dir, "/"), '/')+1]
			gone, seen := known[dir]
			if !seen {
				gone = dir != "" && r.away(dir)
				known[dir] = gone
			}
			if gone {
				continue
			}
		}
		kept = append(kept, one...)
	}
	return kept
}

// status — the first part is the snapshots of a repository: on a machine there are none.
func (r *repo) status() []byte {
	mark := r.mark()
	out, code := r.ask(roomMax, "status", "--porcelain=v2", "-z", "--branch", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=dirty", "--find-renames")
	out = r.inside(whole(out, code))
	for i, n := 0, 0; i < len(out); i++ {
		if out[i] == 0 {
			if n++; n > recordsMax {
				out = out[:i+1]
				break
			}
		}
	}
	return slices.Concat([]byte("\x00# index "+mark+"\x00"), out, []byte(end(code)))
}

// parents finds a commit by its hash and its first parent, the empty tree before the first one.
func (r *repo) parents(hash string) (string, string) {
	c := r.line("rev-parse", "-q", "--verify", hash+"^{commit}")
	if c == "" {
		return "", ""
	}
	if p := r.line("rev-parse", "-q", "--verify", c+"^1"); p != "" {
		return c, p
	}
	return c, r.empty()
}

// empty is the tree with nothing in it.
func (r *repo) empty() string { return r.line("hash-object", "-t", "tree", "--stdin") }

func (r *repo) diff(q Question) ([]byte, int) {
	against := []string{}
	switch q.Base {
	case "index":
	case "staged", "head":
		head := r.line("rev-parse", "-q", "--verify", "HEAD")
		if head == "" {
			head = r.empty()
		}
		if q.Base == "staged" {
			against = append(against, "--cached")
		}
		against = append(against, head)
	case "parent":
		c, p := r.parents(q.Revision)
		if c == "" {
			return nil, NoSuch
		}
		against = append(against, p, c)
	default:
		c, _ := r.parents(q.Base)
		if c == "" {
			return nil, NoSuch
		}
		against = append(against, c)
		if q.Revision != "" {
			to, _ := r.parents(q.Revision)
			if to == "" {
				return nil, NoSuch
			}
			against = append(against, to)
		}
	}
	if q.Base != "staged" && q.Revision == "" && r.away(q.Path) {
		return nil, NoSuch
	}
	names := []string{q.Path}
	renames := []string{"--no-renames"}
	if q.From != "" {
		names, renames = []string{q.From, q.Path}, []string{"-M", "-l400"}
	}
	ask := func(max int, more ...string) ([]byte, int) {
		return r.ask(max, slices.Concat([]string{"diff"}, plain, renames, []string{"--no-relative", "--submodule=short", "--ignore-submodules=dirty", "--src-prefix=a/", "--dst-prefix=b/", "-U3", "--inter-hunk-context=0"},
			more, against, []string{"--"}, names)...)
	}
	// a path that means more than the file asked for is no file: what lies in a folder was not judged as a place of secrets
	told, _ := ask(roomMax, "--name-only", "-z")
	listed := strings.Split(strings.TrimSuffix(string(told), "\x00"), "\x00")
	for _, name := range listed {
		if name != "" && name != q.Path && (q.From == "" || name != q.From) {
			return nil, NoSuch
		}
	}
	// git did not take the two for one file under a new name
	if len(listed) > 1 {
		names = []string{q.Path}
	}
	out, _ := ask(textMax + 1)
	return out, 0
}

func (r *repo) file(q Question) ([]byte, int) {
	of := q.Revision
	if of == "index" {
		of = ":0"
	}
	object := of + ":" + q.Path
	if r.line("cat-file", "-t", object) != "blob" {
		return nil, NoSuch
	}
	size := r.line("cat-file", "-s", object)
	out, _ := r.ask(textMax, "cat-file", "blob", object)
	return append([]byte(size+"\n"), out...), 0
}

func (r *repo) log(q Question) ([]byte, int) {
	from := q.From
	if from == "" {
		from = "HEAD"
	}
	first := r.line("rev-parse", "-q", "--verify", from+"^{commit}")
	if first == "" {
		if q.From == "" {
			return []byte("from\x00" + end(0)), 0
		}
		return nil, NoSuch
	}
	args := slices.Concat([]string{"log", "-z", "--format=" + fields}, marks, plain)
	// under a path git skips by the commits it walks, not by those it shows: the server leaves out the first ones
	which := []string{first, "--skip=" + strconv.Itoa(q.Skip), "-n", strconv.Itoa(page + 1)}
	if q.Path != "" {
		which = []string{first, "-n", strconv.Itoa(q.Skip + page + 1)}
	}
	if q.Query != "" {
		in := "--grep="
		if q.By == "author" {
			in = "--author="
		}
		which = append(which, "-i", "--fixed-strings", in+q.Query)
	}
	if q.All {
		which = append(which, "HEAD", "--branches", "--remotes", "--tags")
	}
	if q.Without != "" {
		c := r.line("rev-parse", "-q", "--verify", q.Without+"^{commit}")
		if c == "" {
			return nil, NoSuch
		}
		which = append(which, "^"+c)
	}
	if q.Query != "" {
		// a commit asked for by its hash is found whatever else the list is of
		if begin.MatchString(q.Query) {
			if c := r.line("rev-parse", "-q", "--verify", q.Query+"^{commit}"); c != "" {
				which = []string{c, "-n", "1", "--skip=" + strconv.Itoa(q.Skip)}
				if q.Path != "" {
					which = []string{c + "^!"}
				}
			}
		}
	}
	args = append(args, which...)
	if q.Path != "" {
		if st, err := os.Stat(filepath.Join(r.at, filepath.FromSlash(q.Path))); err != nil || !st.IsDir() {
			args = append(args, "--follow", "--name-only")
		}
		args = append(args, "--", q.Path)
	}
	out, code := r.ask(roomMax, args...)
	return slices.Concat([]byte("from"+first+"\x00"), whole(out, code), []byte(end(code))), 0
}

func (r *repo) commit(q Question) ([]byte, int) {
	c, p := r.parents(q.Revision)
	if c == "" {
		return nil, NoSuch
	}
	about, _ := r.ask(100_000, slices.Concat([]string{"log", "-z", "-n", "1", "--no-walk", "--format=" + fields}, marks, []string{c})...)
	message, _ := r.ask(messageMax+1, "log", "-n", "1", "--no-walk", "--format=%B", "--no-mailmap", c)
	changed, _ := r.ask(roomMax, slices.Concat([]string{"diff-tree", "-r", "-z", "-M", "-l400", "--raw", "--numstat", "--no-commit-id"}, plain, []string{"--ignore-submodules=dirty", p, c})...)
	return slices.Concat(about, message, []byte{0}, changed), 0
}

// branches are told with the tags, the latest first.
func (r *repo) branches() []byte {
	out, code := r.ask(1_000_000, "for-each-ref", "--sort=-creatordate", "--count="+strconv.Itoa(branchMax+1), "--format="+branchFields, "refs/heads", "refs/remotes", "refs/tags")
	return append(whole(out, code), []byte(end(code))...)
}

// compare tells what came to the revision since it went its own way from the other commit.
func (r *repo) compare(q Question) ([]byte, int) {
	from, _ := r.parents(q.From)
	to, _ := r.parents(q.Revision)
	if from == "" || to == "" {
		return nil, NoSuch
	}
	found, code := r.ask(10_000, "merge-base", from, to)
	if code > 1 {
		// not found in time is not the same as none
		return nil, NoSuch
	}
	base, _, _ := strings.Cut(strings.TrimRight(string(found), "\r\n"), "\n")
	counts := r.line("rev-list", "--left-right", "--count", from+"..."+to)
	against := base
	if against == "" {
		against = from
	}
	changed, _ := r.ask(roomMax, slices.Concat([]string{"diff-tree", "-r", "-z", "-M", "-l400", "--raw", "--numstat", "--no-commit-id"}, plain, []string{"--ignore-submodules=dirty", against, to})...)
	return slices.Concat([]byte(base+"\x00"+counts+"\x00"), changed), 0
}

// blame tells who wrote each line of a file as it lies here. A list of names is a file anywhere, so none is read; git
// opens every list of commits to pass over that the repository names, so one that is not a path inside it ends the
// question.
func (r *repo) blame(q Question) ([]byte, int) {
	at := filepath.Join(r.at, filepath.FromSlash(q.Path))
	if st, err := os.Lstat(at); err != nil || !st.Mode().IsRegular() || st.Size() > textMax || r.away(q.Path) {
		return nil, NoSuch
	}
	if _, code := r.ask(10_000, "ls-files", "--error-unmatch", "--", q.Path); code != 0 {
		return nil, NoSuch
	}
	lists, code := r.ask(10_000, "config", "-z", "--get-all", "blame.ignoreRevsFile")
	if code > 1 {
		return nil, NoSuch
	}
	for _, list := range strings.Split(string(lists), "\x00") {
		if _, err := files.Below(".", list); list != "" && (err != nil || list[0] == '~' || list[0] == '%' || r.away(filepath.ToSlash(list))) {
			return nil, NoSuch
		}
	}
	out, code := r.ask(roomMax, "-c", "blame.ignoreRevsFile=", "-c", "mailmap.file="+os.DevNull, "-c", "mailmap.blob=", "blame", "--incremental", "--no-textconv", "--", q.Path)
	if code == late || code == full {
		out = out[:bytes.LastIndexByte(out, '\n')+1]
	}
	return append(out, []byte("end"+strconv.Itoa(code)+"\n")...), 0
}
