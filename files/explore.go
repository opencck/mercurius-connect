package files

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opencck/mercurius-connect/shell"
)

// Bounds of the explorer: a person looks at the folders of the machine in the app of the agent.
const (
	// MaxLive is how many folders of the explorer are watched at once
	MaxLive = 64
	// MaxFolders one call reads
	MaxFolders = 16
	// MaxFolderEntries told of one folder; the rest is counted
	MaxFolderEntries = 1000
	// MaxFound names of a search, and how long it goes
	MaxFound   = 200
	FindFor    = 10 * time.Second
	findDepth  = 32
	maxQuery   = 200
	answerMax  = 700_000
	folderMax  = 600_000
	headOfFile = 8192
)

// Item is an entry of a folder as the explorer shows it.
type Item struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	// Repo — a folder with a repository of its own
	Repo bool `json:"repo,omitempty"`
}

// Folder is one level of a folder: State is ready or failed; Count — how many entries it has, told or not.
type Folder struct {
	State string `json:"state"`
	Repo  bool   `json:"repo"`
	Count int    `json:"count"`
	Items []Item `json:"items"`
}

// About is what a file is: Real — where it lies from the root, links resolved.
type About struct {
	Real     string `json:"real"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	Text     bool   `json:"text"`
}

// Found is a name a search found.
type Found struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// Inside — a real path lies in the folders the policy allows for files.
func Inside(p shell.Policy, real string) bool { return within(p, real) == nil }

// Root is the real path of a folder the explorer starts from.
func Root(p shell.Policy, dir string) (string, error) { return existing(p, dir) }

// Below checks a path from the root, written with /, and joins it: every part is a name, none a step up, a drive or a
// stream of a file.
func Below(root, path string) (string, error) {
	if path == "" {
		return root, nil
	}
	if len(path) > 1024 || !utf8.ValidString(path) || strings.ContainsAny(path, "\x00\\") {
		return "", refused("a bad path")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || !filepath.IsLocal(part) || (os.PathSeparator == '\\' && strings.Contains(part, ":")) {
			return "", refused("a bad path")
		}
	}
	return filepath.Join(root, filepath.FromSlash(path)), nil
}

// under resolves a path from the root; what lies outside the root, or outside the folders allowed, is refused.
func under(p shell.Policy, root, path string) (string, error) {
	at, err := Below(root, path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(at)
	if err != nil {
		return "", refused("no such file or folder")
	}
	if within(shell.Policy{Files: []string{root}}, real) != nil {
		return "", refused("the path leads out of the folder")
	}
	return real, within(p, real)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Explore reads one level of several folders below root. A folder that cannot be read is failed; the list is shorter
// than asked when the answer is full.
//
// spec: brief/client-app.md#протокол-обозревателя
func Explore(p shell.Policy, root string, paths []string) []Folder {
	out := []Folder{}
	size := 0
	for _, path := range paths {
		f := level(p, root, path)
		b, _ := json.Marshal(f)
		if size > 0 && size+len(b) > answerMax {
			break
		}
		size += len(b)
		out = append(out, f)
	}
	return out
}

func level(p shell.Policy, root, path string) Folder {
	failed := Folder{State: "failed", Items: []Item{}}
	real, err := under(p, root, path)
	if err != nil {
		return failed
	}
	dir, err := os.ReadDir(real)
	if err != nil {
		return failed
	}
	repo := false
	dir = slices.DeleteFunc(dir, func(d os.DirEntry) bool {
		if strings.EqualFold(d.Name(), ".git") {
			repo = true
			return true
		}
		return false
	})
	// folders first, so a bound leaves out files; os.ReadDir gives the names in order
	slices.SortStableFunc(dir, func(a, b os.DirEntry) int { return rank(a) - rank(b) })
	f := Folder{State: "ready", Repo: repo, Count: len(dir), Items: []Item{}}
	size := 0
	for _, d := range dir {
		if len(f.Items) >= MaxFolderEntries || size > folderMax {
			break
		}
		if !utf8.ValidString(d.Name()) {
			continue
		}
		it := Item{Name: d.Name(), Kind: kind(d.Type())}
		if info, err := d.Info(); err == nil {
			it.Size, it.Modified = info.Size(), info.ModTime().Unix()
		}
		if it.Kind == "folder" {
			it.Size, it.Repo = 0, exists(filepath.Join(real, d.Name(), ".git"))
		}
		b, _ := json.Marshal(it)
		size += len(b) + 1
		f.Items = append(f.Items, it)
	}
	return f
}

func rank(d os.DirEntry) int {
	if d.IsDir() {
		return 0
	}
	return 1
}

func kind(m os.FileMode) string {
	switch {
	case m&(os.ModeSymlink|os.ModeIrregular) != 0:
		return "link"
	case m.IsDir():
		return "folder"
	}
	return "file"
}

// Tell says what a file below root is.
func Tell(p shell.Policy, root, path string) (About, error) {
	real, err := under(p, root, path)
	if err != nil {
		return About{}, err
	}
	// a pipe or a device is not opened: it would wait
	st, err := os.Lstat(real)
	if err != nil || !st.Mode().IsRegular() {
		return About{}, refused("not a regular file")
	}
	f, err := os.Open(real)
	if err != nil {
		return About{}, refused("the file cannot be opened")
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, headOfFile))
	if err != nil {
		return About{}, refused("the file cannot be read")
	}
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return About{}, refused("the path leads out of the folder")
	}
	return About{Real: filepath.ToSlash(rel), Size: st.Size(), Modified: st.ModTime().Unix(), Text: text(head, st.Size())}, nil
}

// text — an editor can show it: no NUL and UTF-8, though the last character of the beginning may be cut.
func text(head []byte, size int64) bool {
	if slices.Contains(head, 0) {
		return false
	}
	for cut := 0; cut <= 3 && cut <= len(head); cut++ {
		if utf8.Valid(head[:len(head)-cut]) {
			return true
		}
		if size <= int64(len(head)) {
			return false
		}
	}
	return false
}

// Find looks for names with the text in them, any case, from the root down; a text with a slash is looked for in the
// path. more — not everything: the bound or the time.
func Find(ctx context.Context, root, query string, limit time.Duration) ([]Found, bool, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || len(query) > maxQuery || !utf8.ValidString(query) {
		return nil, false, refused("a bad search")
	}
	inPath := strings.Contains(query, "/")
	out := []Found{}
	more := false
	until := time.Now().Add(limit)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(until) {
			more = true
			return filepath.SkipAll
		}
		if err != nil {
			// a folder that cannot be read is passed by
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == root {
			return nil
		}
		if strings.EqualFold(d.Name(), ".git") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !utf8.ValidString(rel) {
			return nil
		}
		rel = filepath.ToSlash(rel)
		in := d.Name()
		if inPath {
			in = rel
		}
		if strings.Contains(strings.ToLower(in), query) && len(rel) <= 1024 {
			if len(out) >= MaxFound {
				more = true
				return filepath.SkipAll
			}
			out = append(out, Found{Path: rel, Kind: kind(d.Type())})
		}
		if d.IsDir() && strings.Count(rel, "/") >= findDepth-1 {
			return filepath.SkipDir
		}
		return nil
	})
	return out, more, err
}
