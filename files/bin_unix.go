//go:build !windows

package files

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// bin moves a path to the bin of the person: the folder .Trash of macOS, the one of the desktops of Linux elsewhere. A
// path of another disk is not copied there, so it stays.
//
// The layout is of the FreeDesktop.org Trash specification: files/<name> and info/<name>.trashinfo.
func bin(at string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return Unkept
	}
	if runtime.GOOS == "darwin" {
		return binned(at, filepath.Join(home, ".Trash"), "")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	trash := filepath.Join(data, "Trash")
	for _, d := range []string{"files", "info"} {
		if os.MkdirAll(filepath.Join(trash, d), 0o700) != nil {
			return Unkept
		}
	}
	return binned(at, filepath.Join(trash, "files"), filepath.Join(trash, "info"))
}

func binned(at, files, info string) string {
	base := filepath.Base(at)
	for i := 1; i < 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s.%d", base, i)
		}
		if exists(filepath.Join(files, name)) {
			continue
		}
		note := filepath.Join(info, name+".trashinfo")
		if info != "" {
			f, err := os.OpenFile(note, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if os.IsExist(err) {
				continue
			}
			if err != nil {
				return Unkept
			}
			_, err = fmt.Fprintf(f, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: at}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
			if e := f.Close(); err != nil || e != nil {
				_ = os.Remove(note)
				return Unkept
			}
		}
		if err := os.Rename(at, filepath.Join(files, name)); err != nil {
			if info != "" {
				_ = os.Remove(note)
			}
			return Unkept
		}
		return Done
	}
	return Unkept
}
