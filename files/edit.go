package files

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/opencck/mercurius-connect/shell"
)

// MaxText is the largest text the explorer writes.
const MaxText = 512 << 10

// States an edit ends with; the explorer shows them in words.
const (
	Done       = "done"
	Changed    = "changed"    // the file is not the one the person began with
	Exists     = "exists"     // something has this name already
	Repository = "repository" // a repository of git: its folder is not moved or deleted here
	Unkept     = "unkept"     // the bin of this machine does not take it, so nothing was deleted
	Denied     = "denied"
	Gone       = "gone"
	Failed     = "failed"
)

// device is a name Windows takes for a device in any folder.
var device = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³]|conin\$|conout\$)$`)

// short is the name Windows makes of .git for programs that know no long names.
var short = regexp.MustCompile(`(?i)^(git|gi[0-9a-f]{4})~[0-9]+$`)

// named refuses a name nothing is made, moved or deleted by: one of git, and one a system reads as another name.
func named(part string) error {
	bare := strings.Map(func(r rune) rune {
		if (r >= 0x200c && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2060 && r <= 0x206f) || r == 0xfeff {
			return -1
		}
		return r
	}, part)
	bare, _, _ = strings.Cut(bare, ":")
	if bare = strings.TrimRight(bare, ". "); strings.EqualFold(bare, ".git") || short.MatchString(bare) {
		return refused("the files of git are not edited")
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	stem, _, _ := strings.Cut(part, ".")
	if part != strings.TrimRight(part, ". ") || device.MatchString(strings.TrimRight(stem, " ")) || strings.ContainsFunc(part, func(r rune) bool { return r < 32 || strings.ContainsRune(`<>:"|?*`, r) }) {
		return refused("Windows does not take this name")
	}
	return nil
}

func same(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// spot is where an edit goes: a name in a folder below root that is reached through no link, so what the server judged
// by the path is what is changed. Its state is not empty when there is no such folder.
func spot(p shell.Policy, root, path string) (string, string, error) {
	if path == "" {
		return "", "", refused("the folder itself is not edited")
	}
	at, err := Below(root, path)
	if err != nil {
		return "", "", err
	}
	for _, part := range strings.Split(path, "/") {
		if err := named(part); err != nil {
			return "", "", err
		}
	}
	if err := within(p, at); err != nil {
		return "", "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(at))
	if err != nil {
		return "", Gone, nil
	}
	if !same(dir, filepath.Dir(at)) {
		return "", "", refused("a link lies on the way")
	}
	// a short name of Windows is another spelling of a file: the server did not know what it judged
	if st, err := os.Lstat(at); err == nil && st.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
		if real, err := filepath.EvalSymlinks(at); err != nil || !same(real, at) {
			return "", "", refused("another name of a file")
		}
	}
	return at, "", nil
}

func ended(err error) string {
	switch {
	case err == nil:
		return Done
	case os.IsExist(err):
		return Exists
	case os.IsPermission(err):
		return Denied
	case os.IsNotExist(err):
		return Gone
	}
	return Failed
}

func sumOf(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Save makes text the content of a file: sum is of the text the person began with, empty — there must be no file. The
// new file takes the place of the old one at once and keeps its rights.
//
// spec: brief/connections.md#правка-и-слежение-на-машине
func Save(p shell.Policy, root, path string, text []byte, sum string) (string, error) {
	if len(text) > MaxText || !utf8.Valid(text) || strings.ContainsRune(string(text), 0) || (sum != "" && len(sum) != 64) {
		return "", refused("not a text to write")
	}
	at, state, err := spot(p, root, path)
	if err != nil || state != "" {
		return state, err
	}
	if sum == "" {
		f, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if _, there := os.Lstat(at); there == nil {
				return Exists, nil
			}
			return ended(err), nil
		}
		_, err = f.Write(text)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(at)
		}
		return ended(err), nil
	}
	st, err := os.Lstat(at)
	if err != nil {
		return ended(err), nil
	}
	if !st.Mode().IsRegular() {
		return Failed, nil
	}
	// a file the person may not write is not replaced by another one
	f, err := os.OpenFile(at, os.O_WRONLY, 0)
	if err != nil {
		return ended(err), nil
	}
	_ = f.Close()
	tmp, err := os.CreateTemp(filepath.Dir(at), ".mercurius-*.part")
	if err != nil {
		return ended(err), nil
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(text)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), st.Mode().Perm())
	}
	if err != nil {
		return ended(err), nil
	}
	if now, err := sumOf(at); err != nil || !strings.EqualFold(now, sum) {
		return Changed, nil
	}
	return ended(os.Rename(tmp.Name(), at)), nil
}

// MakeFolder makes one folder.
func MakeFolder(p shell.Policy, root, path string) (string, error) {
	at, state, err := spot(p, root, path)
	if err != nil || state != "" {
		return state, err
	}
	return ended(os.Mkdir(at, 0o755)), nil
}

// holds says whether a folder has something of git in it; tied — only the files that tie a repository to another folder.
func holds(at string, tied bool) bool {
	st, err := os.Lstat(at)
	if err != nil || !st.IsDir() {
		return false
	}
	found := false
	_ = filepath.WalkDir(at, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if strings.EqualFold(d.Name(), ".git") {
			if !tied || !d.IsDir() {
				found = true
				return filepath.SkipAll
			}
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

// Move gives a file or a folder another name or another place; what is there already stays.
func Move(p shell.Policy, root, path, to string) (string, error) {
	at, state, err := spot(p, root, path)
	if err != nil || state != "" {
		return state, err
	}
	next, state, err := spot(p, root, to)
	if err != nil || state != "" {
		return state, err
	}
	st, err := os.Lstat(at)
	if err != nil {
		return ended(err), nil
	}
	// the same name in other letters is no other file on a disk that does not tell them apart
	if there, err := os.Lstat(next); err == nil && (at == next || !os.SameFile(st, there)) {
		return Exists, nil
	}
	if holds(at, true) {
		return Repository, nil
	}
	return ended(os.Rename(at, next)), nil
}

// Drop puts a file or a folder into the bin of the machine; what the bin does not take stays.
func Drop(p shell.Policy, root, path string) (string, error) {
	at, state, err := spot(p, root, path)
	if err != nil || state != "" {
		return state, err
	}
	if _, err := os.Lstat(at); err != nil {
		return ended(err), nil
	}
	if holds(at, false) {
		return Repository, nil
	}
	return bin(at), nil
}
