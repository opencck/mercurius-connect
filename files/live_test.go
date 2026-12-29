package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAChangeInAFolderIsToldAndNoOther(t *testing.T) {
	p, root := edited(t)
	lay(t, root, "src/a.txt", "a")
	lay(t, root, "other/b.txt", "b")
	ctx, stop := context.WithCancel(context.Background())
	told, ended := make(chan struct{}, 16), make(chan struct{})
	go func() {
		WatchFolders(ctx, p, root, []string{"src", "no", "../away"}, func() { told <- struct{}{} })
		close(ended)
	}()
	time.Sleep(200 * time.Millisecond)
	lay(t, root, "other/b.txt", "changed")
	lay(t, root, "src/index.lock", "")
	select {
	case <-told:
		t.Fatal("nothing it watches has changed")
	case <-time.After(2500 * time.Millisecond):
	}
	lay(t, root, "src/new.txt", "x")
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("a new file was not told")
	}
	// the folder that is watched can be renamed with the one it lies in
	if err := os.Rename(filepath.Join(root, "src"), filepath.Join(root, "src2")); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("it goes on")
	}
}
