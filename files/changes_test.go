package files

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func shown(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func TestChangesTellWhatACommandDidInItsFolder(t *testing.T) {
	p, dir := policy(t)
	old := time.Now().Add(-time.Hour)
	for name, text := range map[string]string{"same.txt": "same", "edit.txt": "one", "gone.txt": "bye", ".env": "TOKEN=1", "touched.txt": "t", "bin.dat": "a\x00b", "node_modules/x.js": "1"} {
		put(t, filepath.Join(dir, name), text)
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	w := NewWatch(p, dir)
	if w == nil {
		t.Fatal("not watched")
	}
	put(t, filepath.Join(dir, "edit.txt"), "two")
	put(t, filepath.Join(dir, "sub", "new.txt"), "hello")
	put(t, filepath.Join(dir, ".env"), "TOKEN=2")
	put(t, filepath.Join(dir, "touched.txt"), "t")
	put(t, filepath.Join(dir, "bin.dat"), "a\x00c")
	put(t, filepath.Join(dir, "node_modules", "y.js"), "2")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, c := range w.Changes() {
		got[filepath.Base(c.Path)] = shown(c.Before) + " > " + shown(c.After)
	}
	want := map[string]string{"edit.txt": "one > two", "new.txt": "- > hello", "gone.txt": "bye > -", ".env": "- > -", "bin.dat": "- > -"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAFolderOutsideTheAllowedOrTooLargeIsNotWatched(t *testing.T) {
	p, dir := policy(t)
	if NewWatch(p, t.TempDir()) != nil {
		t.Fatal("a folder outside is watched")
	}
	for i := 0; i <= MaxWatched; i++ {
		put(t, filepath.Join(dir, fmt.Sprintf("f%d", i)), "")
	}
	if NewWatch(p, dir) != nil {
		t.Fatal("a folder of too many files is watched")
	}
	var none *Watch
	if none.Changes() != nil {
		t.Fatal("no watch tells nothing")
	}
}
