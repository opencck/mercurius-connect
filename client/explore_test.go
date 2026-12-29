package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/gitread"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// explored is a client with a folder of a project and one the explorer must not reach, and the server's end of its link.
func explored(t *testing.T) (*Exec, *protocol.Session, string, string) {
	t.Helper()
	home := t.TempDir()
	project, other := filepath.Join(home, "project"), filepath.Join(home, "other")
	for name, text := range map[string]string{"src/a.txt": "one\n", ".env": "KEY=1\n"} {
		at := filepath.Join(project, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	ex := NewExec(shell.Policy{Files: []string{home}, Projects: map[string]string{"3": project}}, nil)
	a, b := pipes()
	pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
	server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
		return nil, protocol.ErrMethodNotFound
	})
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return ex, server, project, other
}

func all(t *testing.T, ctx context.Context, st *protocol.Stream) string {
	t.Helper()
	var got bytes.Buffer
	for {
		chunk, err := st.Read(ctx)
		if errors.Is(err, io.EOF) {
			return got.String()
		}
		if err != nil {
			t.Fatal(err)
		}
		got.Write(chunk)
	}
}

func TestTheExplorerReadsAFolderOfAProjectAndNoOther(t *testing.T) {
	ex, server, project, other := explored(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if caps := ex.Capabilities(); !slices.Contains(caps, "explore") || slices.Contains(NewExec(shell.Policy{}, nil).Capabilities(), "explore") {
		t.Fatal(caps)
	}

	var list struct{ Folders []files.Folder }
	if err := server.Request(ctx, "explore.list", map[string]any{"dir": project, "paths": []string{"", "src"}}, &list); err != nil || len(list.Folders) != 2 || list.Folders[1].Items[0].Name != "a.txt" {
		t.Fatal(list, err)
	}
	var found struct{ Items []files.Found }
	if err := server.Request(ctx, "explore.find", map[string]any{"dir": project, "query": "A.TX"}, &found); err != nil || found.Items[0].Path != "src/a.txt" {
		t.Fatal(found, err)
	}
	var about files.About
	if err := server.Request(ctx, "explore.about", map[string]any{"dir": project, "path": "src/a.txt"}, &about); err != nil || about.Real != "src/a.txt" || !about.Text {
		t.Fatal(about, err)
	}
	st, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Request(ctx, "explore.read", map[string]any{"dir": project, "path": about.Real, "stream": 1, "max": 100}, nil); err != nil {
		t.Fatal(err)
	}
	if s := all(t, ctx, st); s != "one\n" {
		t.Fatal(s)
	}

	for method, params := range map[string]map[string]any{
		"explore.list": {"dir": other, "paths": []string{""}}, "explore.about": {"dir": other, "path": "a"}, "explore.find": {"dir": other, "query": "a"},
		"explore.read": {"dir": project, "path": "../other/a", "stream": 3, "max": 0}, "git.read": {"dir": other, "op": "repos", "stream": 5},
		"git.act": {"dir": other, "op": "stage", "paths": []string{"a"}},
	} {
		if n, ok := params["stream"].(int); ok {
			_, _ = server.OpenStream(uint32(n))
		}
		if err := server.Request(ctx, method, params, nil); err == nil || !strings.Contains(err.Error(), "-32010") {
			t.Errorf("%s: %v", method, err)
		}
	}
	ex.SetPaused(true)
	if err := server.Request(ctx, "explore.list", map[string]any{"dir": project, "paths": []string{""}}, nil); err == nil {
		t.Error("the pause does not hold the explorer")
	}
	if err := server.Request(ctx, "git.act", map[string]any{"dir": project, "op": "stage", "paths": []string{"src/a.txt"}}, nil); err == nil || !strings.Contains(err.Error(), "-32010") {
		t.Error("the pause does not hold git", err)
	}
}

func TestGitIsReadThroughAStream(t *testing.T) {
	if gitread.Git() == "" {
		t.Skip("no git here")
	}
	_, server, project, _ := explored(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := exec.Command(gitread.Git(), "init", "-q", "-b", "main", project)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	ask := func(id uint32, params map[string]any) (int, string) {
		st, err := server.OpenStream(id)
		if err != nil {
			t.Fatal(err)
		}
		params["dir"], params["stream"] = project, id
		var answer struct{ Exit, Size int }
		if err := server.Request(ctx, "git.read", params, &answer); err != nil {
			t.Fatal(err)
		}
		out := all(t, ctx, st)
		if len(out) != answer.Size {
			t.Errorf("%d of %d", len(out), answer.Size)
		}
		return answer.Exit, out
	}
	if exit, out := ask(1, map[string]any{"op": "status"}); exit != 0 || !strings.Contains(out, "? src/a.txt\x00") {
		t.Error(exit, out)
	}
	var done struct {
		Exit int
		Out  string
	}
	if err := server.Request(ctx, "git.act", map[string]any{"dir": project, "op": "stage", "paths": []string{"src/a.txt"}}, &done); err != nil || done.Exit != 0 {
		t.Error(done, err)
	}
	if _, out := ask(7, map[string]any{"op": "status"}); !strings.Contains(out, "1 A. ") {
		t.Error(out)
	}
	if exit, out := ask(3, map[string]any{"op": "status", "repo": "src"}); exit != gitread.NoRepo || out != "" {
		t.Error(exit, out)
	}
}
