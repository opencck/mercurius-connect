package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

// PartTTL is how long a file broken half way waits for the rest, MaxParts — how many wait at once.
const (
	PartTTL  = 10 * time.Minute
	MaxParts = 4
)

// Parts are the files a lost link broke half way: the temporary file stays in the folder of its target and the next
// write of the very same file to the same place goes on from it. Every check of a write is made anew before a part is
// looked for, so nothing is continued where a write would be refused.
//
// spec: brief/connections.md#докачка
// The references have no transfer that goes on; the content is known by its sum, as If-Range does in HTTP.
type Parts struct {
	// Lost says that an error is the end of the link: only then a part is kept.
	Lost func(error) bool

	mu   sync.Mutex
	kept map[string]part
	now  func() time.Time
}

type part struct {
	name string
	size int64
	at   time.Time
}

func (ps *Parts) clock() time.Time {
	if ps.now != nil {
		return ps.now()
	}
	return time.Now()
}

func partKey(target string, size int64, sum string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", size, strings.ToLower(sum), target)))
	return hex.EncodeToString(h[:])
}

// Prepare is PrepareIn that goes on from a part of the same file, when there is one; Offset says from where.
func (ps *Parts) Prepare(ctx context.Context, p shell.Policy, path, root string, size int64, sum string, overwrite bool, dirs ...bool) (*Incoming, error) {
	ps.Sweep()
	in, err := PrepareIn(p, path, root, size, sum, overwrite, dirs...)
	if err != nil {
		// the place is refused now: what waits there for the same file goes too
		if dir, e := filepath.EvalSymlinks(filepath.Dir(path)); e == nil {
			ps.drop(partKey(filepath.Join(dir, filepath.Base(path)), size, sum))
		}
		return nil, err
	}
	in.parts = ps
	key := partKey(in.target, size, sum)
	ps.mu.Lock()
	old, ok := ps.kept[key]
	delete(ps.kept, key) // one writer of a part at a time
	ps.mu.Unlock()
	if !ok {
		return in, nil
	}
	f, err := reopen(ctx, old, filepath.Dir(in.target), size, in.hash)
	if err != nil {
		_ = os.Remove(old.name)
		in.hash.Reset()
		return in, nil
	}
	_ = in.tmp.Close()
	_ = os.Remove(in.tmp.Name())
	in.tmp, in.offset = f, old.size
	return in, nil
}

// reopen opens a part that is still the file left here: a regular one, of the same length, in the same folder. What is in
// it is hashed from the disk.
func reopen(ctx context.Context, old part, dir string, size int64, h io.Writer) (*os.File, error) {
	named, err := os.Lstat(old.name)
	if err != nil || !named.Mode().IsRegular() || named.Size() != old.size || old.size > size || filepath.Dir(old.name) != dir {
		return nil, refused("the part is not the one left")
	}
	f, err := os.OpenFile(old.name, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil && !os.SameFile(named, opened) {
		err = refused("the part is not the one left")
	}
	if err == nil {
		var n int64
		// reading it whole leaves the place of writing at its end
		if n, err = io.Copy(h, contextReader{ctx, f}); err == nil && n != old.size {
			err = refused("the part changed")
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// keep leaves the temporary file, closed already, for the next write; false — it is to be removed.
func (ps *Parts) keep(in *Incoming, why error) bool {
	if ps.Lost == nil || !ps.Lost(why) {
		return false
	}
	st, err := os.Lstat(in.tmp.Name())
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > in.size {
		return false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.kept == nil {
		ps.kept = map[string]part{}
	}
	key := partKey(in.target, in.size, in.sum)
	if old, ok := ps.kept[key]; ok {
		_ = os.Remove(old.name)
	}
	ps.kept[key] = part{name: in.tmp.Name(), size: st.Size(), at: ps.clock()}
	for len(ps.kept) > MaxParts {
		oldest := ""
		for k, v := range ps.kept {
			if oldest == "" || v.at.Before(ps.kept[oldest].at) {
				oldest = k
			}
		}
		_ = os.Remove(ps.kept[oldest].name)
		delete(ps.kept, oldest)
	}
	time.AfterFunc(PartTTL+time.Second, ps.Sweep)
	return true
}

func (ps *Parts) drop(key string) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if old, ok := ps.kept[key]; ok {
		_ = os.Remove(old.name)
		delete(ps.kept, key)
	}
}

// Sweep removes the parts nobody came back for.
func (ps *Parts) Sweep() { ps.remove(func(v part) bool { return ps.clock().Sub(v.at) >= PartTTL }) }

// Clear removes every part: the client stops.
func (ps *Parts) Clear() { ps.remove(func(part) bool { return true }) }

func (ps *Parts) remove(which func(part) bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for k, v := range ps.kept {
		if which(v) {
			_ = os.Remove(v.name)
			delete(ps.kept, k)
		}
	}
}
