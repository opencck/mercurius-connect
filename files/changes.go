package files

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opencck/mercurius-connect/shell"
)

// What a command may change is found by two looks at its folder, before and after: bounded, so a large folder costs the
// command nothing — past a bound there is no list of changes, the command runs all the same.
//
// spec: brief/client-app.md#подробности-шага (main repository)
const (
	// MaxWatched files in the folder and below; more — the folder is not watched.
	MaxWatched = 2000
	// MaxWatchedFile bytes of a file whose words are kept.
	MaxWatchedFile = 256 << 10
	// MaxWatchedTotal bytes kept of all of them.
	MaxWatchedTotal = 16 << 20
	// MaxChanges files told of one command, MaxChangesBytes of their words.
	MaxChanges      = 20
	MaxChangesBytes = 400 << 10
	// watchTime is the longest look.
	watchTime = 700 * time.Millisecond
)

// folders made by tools, not by hand
var unwatched = map[string]bool{".git": true, ".hg": true, ".svn": true, "node_modules": true, "vendor": true, "__pycache__": true, ".venv": true, "venv": true,
	".cache": true, ".idea": true, ".vs": true, "target": true, "dist": true, "build": true, ".next": true, ".nuxt": true,
	".ssh": true, ".aws": true, ".kube": true, ".gnupg": true, ".docker": true, "appdata": true}

// Change is a file a command made, wrote over or took away; Before and After are nil where there was no file, and both
// nil when its words are not told (too large, not a text, a place of secrets).
type Change struct {
	Path   string  `json:"path"`
	Before *string `json:"before"`
	After  *string `json:"after"`
}

type seen struct {
	size  int64
	mtime time.Time
	// the words, when they are kept
	text *string
}

// Watch is the folder of a command as it was.
type Watch struct {
	dir  string
	were map[string]seen
}

// NewWatch looks at the folder; nil — it is not watched (outside the allowed folders, too large, too slow).
func NewWatch(p shell.Policy, dir string) *Watch {
	real, err := existing(p, dir)
	if err != nil {
		return nil
	}
	were, ok := look(real, true)
	if !ok {
		return nil
	}
	return &Watch{dir: real, were: were}
}

// Changes looks again and tells what is different.
func (w *Watch) Changes() []Change {
	if w == nil {
		return nil
	}
	are, ok := look(w.dir, false)
	if !ok {
		return nil
	}
	var names []string
	for path, now := range are {
		if was, had := w.were[path]; !had || was.size != now.size || !was.mtime.Equal(now.mtime) {
			names = append(names, path)
		}
	}
	for path := range w.were {
		if _, left := are[path]; !left {
			names = append(names, path)
		}
	}
	sort.Strings(names)
	var out []Change
	total := 0
	for _, path := range names {
		if len(out) >= MaxChanges {
			break
		}
		was, had := w.were[path]
		now, has := are[path]
		c := Change{Path: path}
		if had {
			c.Before = was.text
		}
		if has && !secret(path) {
			c.After = words(path, now.size)
		}
		if c.Before != nil && c.After != nil && *c.Before == *c.After {
			continue // touched, not changed
		}
		if (had && c.Before == nil) || (has && c.After == nil) {
			c.Before, c.After = nil, nil // one side alone would lie about the other
		}
		size := 0
		for _, t := range []*string{c.Before, c.After} {
			if t != nil {
				size += len(*t)
			}
		}
		if total+size > MaxChangesBytes {
			c.Before, c.After, size = nil, nil, 0
		}
		total += size
		out = append(out, c)
	}
	return out
}

func look(dir string, keep bool) (map[string]seen, bool) {
	out := map[string]seen{}
	until := time.Now().Add(watchTime)
	var kept int64
	whole := true
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a folder that cannot be read is not watched
		}
		if d.IsDir() {
			if path != dir && unwatched[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // a link may lead out of the allowed folders
		}
		if len(out) >= MaxWatched || time.Now().After(until) {
			whole = false
			return filepath.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		s := seen{size: info.Size(), mtime: info.ModTime()}
		if keep && kept+s.size <= MaxWatchedTotal && !secret(path) {
			if s.text = words(path, s.size); s.text != nil {
				kept += s.size
			}
		}
		out[path] = s
		return nil
	})
	return out, whole
}

// words of a file that is a text of a kept size; nil — not told.
func words(path string, size int64) *string {
	if size > MaxWatchedFile {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > MaxWatchedFile || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return nil
	}
	s := string(b)
	return &s
}

// secret: a file of keys or passwords by its name; its change is told without its words.
func secret(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	for _, end := range []string{".pem", ".key", ".kdbx", ".p12", ".pfx"} {
		if strings.HasSuffix(name, end) {
			return true
		}
	}
	return strings.HasPrefix(name, ".env") || strings.HasPrefix(name, "id_") || name == ".netrc" || name == ".git-credentials" || name == ".npmrc" || name == ".pypirc"
}
