package client

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/gitread"
	"github.com/opencck/mercurius-connect/protocol"
)

// MaxLooks of the explorer at once; the ones past them wait for their turn.
const MaxLooks = 4

// tellLooks is how often the person is told that the explorer looks at the folders: a tree on a screen reads itself
// again after every change. The content of a file is told each time.
const tellLooks = time.Minute

// look begins a look of the explorer: the real path of the folder it starts from, which is the working folder or a
// folder of a project and nothing else, and what lets the next one in.
//
// spec: brief/connections.md#чтение-git-на-машине
func (e *Exec) look(ctx context.Context, dir string) (string, func(), error) {
	root, err := e.exploreRoot(dir)
	if err != nil {
		return "", nil, err
	}
	select {
	case e.looks <- struct{}{}:
	case <-ctx.Done():
		return "", nil, &protocol.RPCError{Code: CodeCancelled, Message: "cancelled"}
	}
	now := time.Now().UnixMilli()
	if last := e.looked.Load(); now-last > tellLooks.Milliseconds() && e.looked.CompareAndSwap(last, now) {
		e.tell(Event{Done: true, Line: "the explorer looks at " + visible(dir)})
	}
	return root, func() { <-e.looks }, nil
}

func (e *Exec) exploreRoot(dir string) (string, error) {
	if err := e.held("explore"); err != nil {
		return "", err
	}
	if !e.knownFolder(dir) {
		return "", e.refuse("explore", "not the working folder or a folder of a project")
	}
	root, err := files.Root(e.Policy, dir)
	if err != nil {
		return "", e.failure("explore", "list", dir, err)
	}
	return root, nil
}

func (e *Exec) exploreList(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Dir   string   `json:"dir"`
		Paths []string `json:"paths"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Paths) == 0 || len(p.Paths) > files.MaxFolders {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad paths"}
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	defer done()
	return map[string]any{"folders": files.Explore(e.Policy, root, p.Paths)}, nil
}

func (e *Exec) exploreAbout(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Dir  string `json:"dir"`
		Path string `json:"path"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	defer done()
	about, err := files.Tell(e.Policy, root, p.Path)
	if err != nil {
		return nil, &protocol.RPCError{Code: CodeRefused, Message: "no such file"}
	}
	return about, nil
}

func (e *Exec) exploreFind(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Dir   string `json:"dir"`
		Query string `json:"query"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	defer done()
	found, more, err := files.Find(ctx, root, p.Query, files.FindFor)
	if err != nil {
		return nil, e.failure("search", "list", p.Dir, err)
	}
	return map[string]any{"items": found, "more": more}, nil
}

// exploreRead sends a file by the path explore.about told: the file itself, no link on the way below the root, so what
// was judged is what is sent.
func (e *Exec) exploreRead(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Dir    string `json:"dir"`
		Path   string `json:"path"`
		Stream uint32 `json:"stream"`
		Max    int64  `json:"max"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	return e.sendFile(ctx, s, p.Stream, 0, filepath.Join(p.Dir, p.Path), func(ctx context.Context) (*files.Outgoing, error) {
		root, err := e.exploreRoot(p.Dir)
		if err != nil {
			return nil, err
		}
		at, err := files.Below(root, p.Path)
		if err != nil {
			return nil, err
		}
		return files.OpenPlain(ctx, e.Policy, at, p.Max)
	})
}

// gitRead asks git and sends what it printed into the stream the server opened; the answer carries the exit and how
// many bytes come.
func (e *Exec) gitRead(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Dir    string `json:"dir"`
		Stream uint32 `json:"stream"`
		gitread.Question
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	defer done()
	if p.Op == "diff" || p.Op == "file" || p.Op == "blame" {
		// what a file holds is told each time, as when the file itself is sent
		e.tell(Event{Done: true, Line: "git " + p.Op + " of " + visible(filepath.Join(p.Dir, p.Repo, p.Path))})
	}
	out, exit, err := gitread.Read(ctx, e.Policy, root, p.Question)
	if err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, e.failure("git", "list", p.Dir, err)
	}
	bg := context.WithoutCancel(ctx)
	go func() {
		if _, err := (streamWriter{bg, st}).Write(out); err != nil {
			_ = st.Reset(bg, "failed")
			return
		}
		_ = st.CloseWrite(bg)
	}()
	return map[string]any{"exit": exit, "size": len(out)}, nil
}

// gitAct changes a repository for the person at the app: each deed is told here, whatever it is.
//
// spec: brief/connections.md#действия-git-на-машине
func (e *Exec) gitAct(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Dir string `json:"dir"`
		gitread.Deed
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	defer done()
	line := "git " + p.Op + " in " + visible(filepath.Join(p.Dir, p.Repo))
	if p.Op != "remotes" {
		about := ""
		if n := len(p.Paths); n > 0 {
			about = fmt.Sprintf(": %d files, %s", n, visible(p.Paths[0]))
		}
		if p.URL != "" {
			about = ": " + visible(p.URL)
		}
		e.tell(Event{Line: line + about})
	}
	out, exit, err := gitread.Act(ctx, e.Policy, root, p.Deed)
	if err != nil {
		return nil, e.failure("git", "write", p.Dir, err)
	}
	if p.Op != "remotes" {
		e.tell(Event{Done: true, Line: fmt.Sprintf("%s: exit %d", line, exit)})
	}
	return map[string]any{"exit": exit, "out": strings.ToValidUTF8(out, "?")}, nil
}
