package files

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/opencck/mercurius-connect/shell"
)

const (
	// quiet is how long folders have to rest before a change is told, tellEvery — how often it is told at most
	quiet     = 300 * time.Millisecond
	tellEvery = time.Second
	// lookEvery is how often folders are looked at where the system does not tell
	lookEvery = 2 * time.Second
	// longest a busy folder keeps a change to itself
	busyFor = 3 * time.Second
)

// WatchFolders calls tell after something changed in folders below root, until ctx ends. A folder that is not there is left
// out. With a folder of a repository its .git is watched, for a commit made in a terminal.
//
// Windows holds a folder that is watched, and the person could not rename the one it lies in: there, and where the
// system lets no more folders be watched, the folders are looked at every now and then.
//
// spec: brief/connections.md#правка-и-слежение-на-машине
func WatchFolders(ctx context.Context, p shell.Policy, root string, paths []string, tell func()) {
	var dirs []string
	for _, path := range paths {
		real, err := under(p, root, path)
		if err != nil {
			continue
		}
		dirs = append(dirs, real)
		if git := filepath.Join(real, ".git"); plainFolder(git) {
			dirs = append(dirs, git)
		}
	}
	if len(dirs) == 0 {
		return
	}
	if runtime.GOOS != "windows" && listen(ctx, dirs, tell) {
		return
	}
	poll(ctx, dirs, tell)
}

func plainFolder(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

// passing is a file of git or of this client that is there for a moment.
func passing(name string) bool {
	return strings.HasSuffix(name, ".lock") || (strings.HasPrefix(name, ".mercurius-") && strings.HasSuffix(name, ".part"))
}

// listen says false when the system does not tell of all the folders.
func listen(ctx context.Context, dirs []string, tell func()) bool {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return false
	}
	defer w.Close()
	for _, d := range dirs {
		if w.Add(d) != nil {
			return false
		}
	}
	var first, told time.Time
	rest := time.NewTimer(time.Hour)
	rest.Stop()
	defer rest.Stop()
	for {
		select {
		case <-ctx.Done():
			return true
		case ev, ok := <-w.Events:
			if !ok {
				return false
			}
			if ev.Op == fsnotify.Chmod || passing(filepath.Base(ev.Name)) {
				continue
			}
			now := time.Now()
			if first.IsZero() {
				first = now
			}
			wait := max(quiet, tellEvery-now.Sub(told))
			if now.Sub(first) > busyFor {
				wait = 0
			}
			rest.Reset(wait)
		case _, ok := <-w.Errors:
			// too many changes at once: some were lost, so something did change
			if !ok {
				return false
			}
			if first.IsZero() {
				first = time.Now()
			}
			rest.Reset(tellEvery)
		case <-rest.C:
			first, told = time.Time{}, time.Now()
			tell()
		}
	}
}

func poll(ctx context.Context, dirs []string, tell func()) {
	last := stateOf(dirs)
	t := time.NewTicker(lookEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if now := stateOf(dirs); now != last {
				last = now
				tell()
			}
		}
	}
}

// stateOf is of the names in the folders, their sizes and times.
func stateOf(dirs []string) uint64 {
	h := fnv.New64a()
	for _, d := range dirs {
		_, _ = h.Write([]byte(d))
		list, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range list {
			if passing(e.Name()) {
				continue
			}
			_, _ = h.Write([]byte("\x00" + e.Name()))
			if st, err := e.Info(); err == nil && !st.IsDir() {
				_ = binary.Write(h, binary.LittleEndian, []int64{st.Size(), st.ModTime().UnixNano()})
			}
		}
	}
	return h.Sum64()
}
