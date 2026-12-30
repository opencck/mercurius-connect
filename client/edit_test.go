package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

func TestTheExplorerEditsAFolderOfAProjectAndThePersonIsTold(t *testing.T) {
	ex, server, project, other := explored(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if caps := ex.Capabilities(); !slices.Contains(caps, "explore.edit") || !slices.Contains(caps, "explore.watch") {
		t.Fatal(caps)
	}
	said := make(chan string, 32)
	ex.tell = func(ev Event) { said <- ev.Line }
	sum := sha256.Sum256([]byte("one\n"))
	var got struct{ State string }
	if err := server.Request(ctx, "explore.write", map[string]any{"dir": project, "path": "src/a.txt", "text": []byte("secret text\n"), "sha256": hex.EncodeToString(sum[:])}, &got); err != nil || got.State != "done" {
		t.Fatal(got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(project, "src", "a.txt")); string(b) != "secret text\n" {
		t.Fatal(string(b))
	}
	if err := server.Request(ctx, "explore.move", map[string]any{"dir": project, "path": "src/a.txt", "to": "b.txt"}, &got); err != nil || got.State != "done" {
		t.Fatal(got, err)
	}
	if err := server.Request(ctx, "explore.folder", map[string]any{"dir": project, "path": "src"}, &got); err != nil || got.State != "exists" {
		t.Fatal(got, err)
	}
	for _, dir := range []string{other, filepath.Join(project, "src")} {
		if err := server.Request(ctx, "explore.folder", map[string]any{"dir": dir, "path": "x"}, &got); err == nil {
			t.Fatal("not a folder of a project: ", dir)
		}
	}
	close(said)
	all := ""
	for line := range said {
		all += line + "\n"
	}
	if !strings.Contains(all, "write") || !strings.Contains(all, "b.txt") || strings.Contains(all, "secret text") {
		t.Fatal(all)
	}
}

func TestALongTextComesByParts(t *testing.T) {
	ex, server, project, other := explored(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !slices.Contains(ex.Capabilities(), "explore.parts") {
		t.Fatal(ex.Capabilities())
	}
	part := []byte(strings.Repeat("0123456\n", 48<<10))
	send := func(dir, id string, n int, text []byte) error {
		return server.Request(ctx, "explore.part", map[string]any{"dir": dir, "id": id, "n": n, "text": text}, nil)
	}
	var got struct{ State string }
	write := map[string]any{"dir": project, "path": "big.txt", "sha256": "", "parts": "one"}
	if err := server.Request(ctx, "explore.write", write, &got); err == nil {
		t.Fatal("nothing came")
	}
	for n := range 4 {
		if err := send(project, "one", n, part); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Request(ctx, "explore.write", write, &got); err != nil || got.State != "done" {
		t.Fatal(got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(project, "big.txt")); string(b) != strings.Repeat(string(part), 4) {
		t.Fatal(len(b))
	}
	if err := send(other, "one", 0, part); err == nil {
		t.Fatal("not a folder of a project")
	}
	if err := send(project, "one", 1, part); err == nil {
		t.Fatal("a part is missing")
	}
	var err error
	for n := 0; n < 40 && err == nil; n++ {
		err = send(project, "one", n, part)
	}
	if err == nil || len(ex.parts.texts) != 0 {
		t.Fatal("past the longest text", err)
	}
	for n := range maxHeld {
		if err := send(project, string(rune('a'+n)), 0, part); err != nil {
			t.Fatal(err)
		}
	}
	if err := send(project, "z", 0, part); err == nil {
		t.Fatal("too many at once")
	}
}

func TestTheServerIsToldThatAWatchedFolderChanged(t *testing.T) {
	project := t.TempDir()
	ex := NewExec(shell.Policy{Files: []string{project}, Projects: map[string]string{"3": project}}, nil)
	a, b := pipes()
	pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
	told := make(chan string, 8)
	server := protocol.NewSession(a, pol, func(_ context.Context, _ *protocol.Session, method string, params json.RawMessage) (any, error) {
		told <- method + string(params)
		return nil, nil
	})
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	for range 2 {
		if err := server.Request(ctx, "explore.watch", map[string]any{"dir": project, "paths": []string{"", ""}, "for": 60}, nil); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(project, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-told:
		if !strings.HasPrefix(got, "explore.changed") {
			t.Fatal(got)
		}
	case <-ctx.Done():
		t.Fatal("not told")
	}
	if err := server.Request(ctx, "explore.watch", map[string]any{"dir": project, "paths": []string{}, "for": 60}, nil); err != nil || len(ex.live.dirs) != 0 {
		t.Fatal(err)
	}
	if err := server.Request(ctx, "explore.watch", map[string]any{"dir": project, "paths": []string{""}, "for": 100000}, nil); err == nil {
		t.Fatal("too long")
	}
}
