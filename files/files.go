// Package files moves files of this machine for the agent: a list of a folder, a file read out, a file written in —
// only inside the folders the client local policy allows, never half-written.
//
// spec: brief/connections.md#файлы-машины
// ref: references/hermes-agent/tools/file_tools.py@e96221fa:L173-L200 (_is_blocked_device) — the literal path and its
//
//	final real path are both checked, so a link is no way around the guard; here the guard is the allowed folders,
//	only regular files are read, and a write is a temporary file renamed after its sum matches
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/opencck/mercurius-connect/shell"
)

// MaxEntries of a folder list; more — cut.
const MaxEntries = 1000

// Entry is one name of a folder.
type Entry struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

func refused(reason string) error { return &shell.Refused{Reason: reason} }

// roots are the folders files may be in: the policy's, else the home of the user of the client.
func roots(p shell.Policy) []string {
	if len(p.Files) > 0 {
		return p.Files
	}
	if home, err := os.UserHomeDir(); err == nil {
		return []string{home}
	}
	return nil
}

// spelled refuses a path by how it is written: relative, with .., too long, or on another machine (Б27, Б30).
func spelled(path string) error {
	switch {
	case len(path) > 1024 || strings.ContainsRune(path, 0):
		return refused("a bad path")
	case len(path) >= 2 && (path[0] == '\\' || path[0] == '/') && (path[1] == '\\' || path[1] == '/'):
		return refused("a path on another machine or a device path")
	case !filepath.IsAbs(path):
		return refused("the path must be absolute")
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return refused("the path must not contain ..")
		}
	}
	return nil
}

// within: the real path is inside one of the allowed folders (by their real paths too).
func within(p shell.Policy, real string) error {
	for _, root := range roots(p) {
		if _, ok := below(root, real); ok {
			return nil
		}
	}
	return refused("the path is outside the folders this machine allows for files")
}

// below: real is the real path of root or of something in it; rel is the way from one to the other.
func below(root, real string) (rel string, ok bool) {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	rel, err = filepath.Rel(r, real)
	if err != nil {
		return "", false
	}
	if runtime.GOOS == "windows" {
		rel = strings.ToLower(rel)
	}
	return rel, rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

// apart are folders of a project whose files make a program run: what git reads and the skills. A write limited to the
// folder of the project does not reach them, by a link neither.
var apart = []string{".git", ".mercurius"}

// Where says whether a file written at path lands in root: by the real path of the nearest folder that exists, both in
// the allowed folders. A path that cannot be resolved does not.
//
// spec: brief/connections.md#разрешение-на-папку-машины
func Where(p shell.Policy, path, root string) (bool, error) {
	if err := spelled(path); err != nil {
		return false, err
	}
	if err := spelled(root); err != nil {
		return false, err
	}
	clean := filepath.Clean(path)
	at := filepath.Dir(clean)
	for {
		_, err := os.Lstat(at)
		if err == nil {
			break
		}
		parent := filepath.Dir(at)
		if !os.IsNotExist(err) || parent == at {
			return false, nil
		}
		at = parent
	}
	real, err := filepath.EvalSymlinks(at)
	if err != nil || within(p, real) != nil {
		return false, nil
	}
	// the folders still missing and the file itself keep their names
	rest, err := filepath.Rel(at, clean)
	if err != nil {
		return false, nil
	}
	rel, ok := below(root, filepath.Join(real, rest))
	if !ok || rel == "." {
		return false, nil
	}
	if rooted, err := filepath.EvalSymlinks(root); err != nil || within(p, rooted) != nil {
		return false, nil
	}
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		name, _, _ := strings.Cut(part, ":")
		name = strings.TrimRight(name, ". ")
		for _, a := range apart {
			if strings.EqualFold(name, a) {
				return false, nil
			}
		}
	}
	return true, nil
}

// existing resolves a path that must exist and lie inside the allowed folders.
func existing(p shell.Policy, path string) (string, error) {
	if err := spelled(path); err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", refused("no such file or folder")
	}
	return real, within(p, real)
}

// List names what a folder holds, folders and files, sorted.
func List(p shell.Policy, path string) ([]Entry, bool, error) {
	real, err := existing(p, path)
	if err != nil {
		return nil, false, err
	}
	dir, err := os.ReadDir(real)
	if err != nil {
		return nil, false, refused("not a folder that can be read")
	}
	var out []Entry
	for _, d := range dir {
		if len(out) >= MaxEntries {
			return out, true, nil
		}
		e := Entry{Name: d.Name(), Type: "f"}
		if info, err := d.Info(); err == nil {
			e.Size, e.Mtime = info.Size(), info.ModTime().Unix()
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			e.Type = "l"
		case d.IsDir():
			e.Type, e.Size = "d", 0
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, false, nil
}

// Outgoing is a file checked, measured and hashed, ready to be sent.
type Outgoing struct {
	f    *os.File
	Size int64
	Sum  string
	// Offset is where the sending begins: 0, or what the other side has already
	Offset int64
}

// Open checks a file and hashes it before anything is sent: the answer to the server carries its size and sum, the
// bytes follow. max > 0 refuses a bigger file before reading; 0 — no limit.
func Open(ctx context.Context, p shell.Policy, path string, max int64) (*Outgoing, error) {
	real, err := existing(p, path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, refused("the file cannot be opened")
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, refused("not a regular file")
	}
	if max > 0 && st.Size() > max {
		_ = f.Close()
		return nil, refused("the file is bigger than allowed")
	}
	h := sha256.New()
	var from io.Reader = contextReader{ctx, f}
	if max > 0 {
		from = io.LimitReader(from, max+1)
	}
	n, err := io.Copy(h, from)
	if err != nil || (max > 0 && n > max) {
		_ = f.Close()
		return nil, refused("the file cannot be read or grew over the limit")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, refused("the file cannot be read")
	}
	return &Outgoing{f: f, Size: n, Sum: hex.EncodeToString(h.Sum(nil))}, nil
}

// OpenAt is Open for a file the other side has the beginning of: it goes on from offset when the whole file still has the
// sum expect, and from the beginning otherwise. The checks and the hash are those of Open.
//
// spec: brief/connections.md#докачка
func OpenAt(ctx context.Context, p shell.Policy, path string, max, offset int64, expect string) (*Outgoing, error) {
	o, err := Open(ctx, p, path, max)
	if err != nil || offset <= 0 || offset > o.Size || !strings.EqualFold(o.Sum, expect) {
		return o, err
	}
	if _, err := o.f.Seek(offset, io.SeekStart); err != nil {
		o.Close()
		return nil, refused("the file cannot be read")
	}
	o.Offset = offset
	return o, nil
}

// OpenPlain is Open for a path that must be the file itself: no link anywhere on the way, so a link planted in a
// cloned folder (a skill's file pointing at a secret) cannot send another file under an innocent name.
//
// spec: brief/skills-mcp.md#раскрытие-по-проводу
func OpenPlain(ctx context.Context, p shell.Policy, path string, max int64) (*Outgoing, error) {
	if err := spelled(path); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, refused("no such file or folder")
	}
	asked := filepath.Clean(path)
	same := real == asked
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(real, asked)
	}
	if !same {
		return nil, refused("the path goes through a link")
	}
	return Open(ctx, p, path, max)
}

// Send copies the file into w from Offset, exactly up to Size bytes: a file that changed after Open shows as a wrong sum on the other
// side. It closes the file.
func (o *Outgoing) Send(ctx context.Context, w io.Writer) error {
	defer o.f.Close()
	n, err := io.Copy(w, io.LimitReader(contextReader{ctx, o.f}, o.Size-o.Offset))
	if err == nil && n != o.Size-o.Offset {
		return refused("the file shrank while sent")
	}
	return err
}

// Close drops a file that is not sent.
func (o *Outgoing) Close() { _ = o.f.Close() }

// Read is Open and Send at once: the size and the sum.
func Read(ctx context.Context, p shell.Policy, path string, max int64, w io.Writer) (int64, string, error) {
	o, err := Open(ctx, p, path, max)
	if err != nil {
		return 0, "", err
	}
	if err := o.Send(ctx, w); err != nil {
		return 0, "", err
	}
	return o.Size, o.Sum, nil
}

// Incoming is a file about to be received: checked, with its temporary file in the target's folder.
type Incoming struct {
	tmp    *os.File
	target string
	size   int64
	sum    string
	// hash and offset are of what is in tmp from before
	hash   hash.Hash
	offset int64
	// parts keeps tmp when the link is lost; nil — nothing is kept
	parts *Parts
	// fresh: nothing may stand at the target; mode — the rights of the file that stands there, 0 — there is none
	fresh bool
	mode  os.FileMode
	// expect is the sum of the file the server means to replace; empty — it did not say
	expect string
}

// ChangedReason is told when the file at the target is not the one the server read.
const ChangedReason = "the file changed"

const existsReason = "the file exists; overwrite was not asked"

// Expect lets the write replace only the file with this sum: it is checked now and again right before the file is
// replaced. An empty sum asks for nothing. After a refusal the temporary file is gone.
//
// spec: brief/connections.md#запись-содержимого-и-точечная-правка
// ref: references/hermes-agent/tools/file_tools.py@e96221fa:L613 (_stale_overwrite_blocker) — hermes asks whether the
//
//	conversation has read the file; here the content itself is compared on the machine
func (in *Incoming) Expect(sum string) error {
	if sum == "" {
		return nil
	}
	var err error
	switch _, bad := hex.DecodeString(sum); {
	case bad != nil || len(sum) != 64 || in.fresh:
		err = refused("a bad sum of the prior content")
	case in.mode == 0:
		err = refused(ChangedReason)
	default:
		in.expect = strings.ToLower(sum)
		err = in.unchanged()
	}
	if err != nil {
		in.Drop()
	}
	return err
}

func (in *Incoming) unchanged() error {
	if in.expect == "" {
		return nil
	}
	if now, err := sumOf(in.target); err != nil || now != in.expect {
		return refused(ChangedReason)
	}
	return nil
}

// Offset is how much of the file is here from before.
func (in *Incoming) Offset() int64 { return in.offset }

// Prepare checks where a file goes before any byte comes: inside the allowed folders, not through a link, not over an
// existing file without overwrite (Б27). With dirs the missing folders on the way are made — only below a folder that
// exists, is not a link and lies inside the allowed folders.
func Prepare(p shell.Policy, path string, size int64, sum string, overwrite bool, dirs ...bool) (*Incoming, error) {
	return PrepareIn(p, path, "", size, sum, overwrite, dirs...)
}

// PrepareIn is Prepare for a file that must land in root, by the real path; an empty root asks for nothing more.
//
// spec: brief/connections.md#разрешение-на-папку-машины
func PrepareIn(p shell.Policy, path, root string, size int64, sum string, overwrite bool, dirs ...bool) (*Incoming, error) {
	if err := spelled(path); err != nil {
		return nil, err
	}
	if size < 0 || len(sum) != 64 {
		return nil, refused("a bad size or sum")
	}
	if err := rooted(p, path, root); err != nil {
		return nil, err
	}
	if len(dirs) > 0 && dirs[0] {
		if err := makeDirs(p, filepath.Dir(path)); err != nil {
			return nil, err
		}
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, refused("the folder does not exist")
	}
	if err := within(p, dir); err != nil {
		return nil, err
	}
	target := filepath.Join(dir, filepath.Base(path))
	// asked again by the folder the file is really made in: a link put on the way meanwhile does not lead out
	if err := rooted(p, target, root); err != nil {
		return nil, err
	}
	var mode os.FileMode
	if st, err := os.Lstat(target); err == nil {
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			return nil, refused("the target is a link")
		case !st.Mode().IsRegular():
			return nil, refused("the target is not a regular file")
		case !overwrite:
			return nil, refused(existsReason)
		}
		// a file the person may not write is not replaced by another one
		f, err := os.OpenFile(target, os.O_WRONLY, 0)
		if err != nil {
			return nil, refused("the file cannot be written")
		}
		_ = f.Close()
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".mercurius-*.part")
	if err != nil {
		return nil, refused("the folder cannot be written")
	}
	return &Incoming{tmp: tmp, target: target, size: size, sum: strings.ToLower(sum), hash: sha256.New(), fresh: !overwrite, mode: mode}, nil
}

func rooted(p shell.Policy, path, root string) error {
	if root == "" {
		return nil
	}
	in, err := Where(p, path, root)
	if err != nil {
		return err
	}
	if !in {
		return refused("the path is outside the folder of the project")
	}
	return nil
}

// maxNewDirs a write may make on its way.
const maxNewDirs = 8

// makeDirs makes the folders of dir that are missing: the nearest one that exists must be a real folder inside the
// allowed folders, and no more than maxNewDirs are made.
//
// spec: brief/skills-mcp.md#запись-скиллов-на-машину — a new skill folder is made by the write of its first file
func makeDirs(p shell.Policy, dir string) error {
	var missing []string
	at := filepath.Clean(dir)
	for {
		st, err := os.Lstat(at)
		if err == nil {
			if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return refused("a folder on the way is not a folder")
			}
			break
		}
		if !os.IsNotExist(err) {
			return refused("the folder cannot be read")
		}
		missing = append(missing, at)
		parent := filepath.Dir(at)
		if parent == at || len(missing) > maxNewDirs {
			return refused("too many folders to make")
		}
		at = parent
	}
	real, err := filepath.EvalSymlinks(at)
	if err != nil {
		return refused("the folder does not exist")
	}
	if err := within(p, real); err != nil {
		return err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil && !os.IsExist(err) {
			return refused("the folder cannot be made")
		}
		// a folder on the way swapped for a link meanwhile: the next one is not made through it
		made, err := filepath.EvalSymlinks(missing[i])
		if err != nil {
			return refused("the folder cannot be made")
		}
		if err := within(p, made); err != nil {
			return err
		}
	}
	return nil
}

// place puts the received file at its target: with the rights of the file it replaces, a new one with those the person's
// own files get. Where nothing may stand a link is made instead of a rename: it fails when a file came there meanwhile.
func (in *Incoming) place() error {
	mode := in.mode
	if mode == 0 {
		mode = 0o666 &^ umask
		if secret(in.target) {
			mode = 0o600
		}
	}
	if err := os.Chmod(in.tmp.Name(), mode); err != nil {
		return refused("the rights of the file cannot be set")
	}
	if err := in.unchanged(); err != nil {
		return err
	}
	if in.fresh {
		err := os.Link(in.tmp.Name(), in.target)
		if err == nil {
			_ = os.Remove(in.tmp.Name())
			return nil
		}
		// a file system without hard links: the name is looked at once more
		if _, there := os.Lstat(in.target); there == nil || os.IsExist(err) {
			return refused(existsReason)
		}
	}
	if err := os.Rename(in.tmp.Name(), in.target); err != nil {
		return refused("the file cannot be replaced")
	}
	return nil
}

// Receive writes the rest of the file, r, into the temporary file and puts it at the target only when the size and the sum match; it
// removes the temporary file otherwise, unless the link was lost and the file may go on.
func (in *Incoming) Receive(ctx context.Context, r io.Reader) (int64, error) {
	done := false
	var broke error
	defer func() {
		if !done {
			_ = in.tmp.Close()
			if in.parts == nil || broke == nil || !in.parts.keep(in, broke) {
				_ = os.Remove(in.tmp.Name())
			}
		}
	}()
	n, err := io.Copy(io.MultiWriter(in.tmp, in.hash), io.LimitReader(contextReader{ctx, r}, in.size-in.offset+1))
	n += in.offset
	if err != nil {
		broke = err
		return n, err
	}
	if n != in.size {
		return n, refused("the size does not match")
	}
	if hex.EncodeToString(in.hash.Sum(nil)) != in.sum {
		return n, refused("the sum does not match")
	}
	if err := in.tmp.Close(); err != nil {
		return n, err
	}
	if err := in.place(); err != nil {
		return n, err
	}
	done = true
	return n, nil
}

// Drop removes the temporary file of a transfer that does not happen.
func (in *Incoming) Drop() {
	_ = in.tmp.Close()
	_ = os.Remove(in.tmp.Name())
}

// Write is Prepare and Receive at once.
func Write(ctx context.Context, p shell.Policy, path string, size int64, sum string, overwrite bool, r io.Reader) (int64, error) {
	in, err := Prepare(p, path, size, sum, overwrite)
	if err != nil {
		return 0, err
	}
	return in.Receive(ctx, r)
}

// contextReader stops a copy once ctx ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(b)
	if errors.Is(err, context.Canceled) {
		return n, err
	}
	return n, err
}
