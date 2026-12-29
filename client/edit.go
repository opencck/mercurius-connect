package client

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/protocol"
)

// ExploreChanged is the notification of the client: something changed in the folders the explorer shows.
const ExploreChanged = "explore.changed"

// maxWatch is how long folders are watched after one request; the server asks again while a person looks.
const maxWatch = 120

// lives is what the explorer has watched, by the folder it starts from.
type lives struct {
	mu   sync.Mutex
	dirs map[string]*watching
}

type watching struct {
	paths []string
	s     *protocol.Session
	until *time.Timer
	stop  context.CancelFunc
}

// exploreEdit changes a file for the person at the app: each time it is told here, whatever it is.
//
// spec: brief/connections.md#правка-и-слежение-на-машине
func (e *Exec) exploreEdit(ctx context.Context, op string, params json.RawMessage) (any, error) {
	var p struct {
		Dir    string `json:"dir"`
		Path   string `json:"path"`
		To     string `json:"to"`
		Text   []byte `json:"text"`
		SHA256 string `json:"sha256"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	root, done, err := e.look(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	defer done()
	line := "the explorer: " + op + " " + visible(filepath.Join(p.Dir, p.Path))
	if op == "move" {
		line += " to " + visible(p.To)
	}
	e.tell(Event{Line: line})
	var state string
	switch op {
	case "write":
		state, err = files.Save(e.Policy, root, p.Path, p.Text, p.SHA256)
	case "folder":
		state, err = files.MakeFolder(e.Policy, root, p.Path)
	case "move":
		state, err = files.Move(e.Policy, root, p.Path, p.To)
	default:
		state, err = files.Drop(e.Policy, root, p.Path)
	}
	if err != nil {
		return nil, e.failure("the explorer", op, p.Path, err)
	}
	e.tell(Event{Done: true, Line: line + ": " + state})
	return map[string]string{"state": state}, nil
}

// exploreWatch tells the server for a while that something changed in folders, never what; no folders — no more. One
// folder is watched for one asking at a time: the server puts together what its people look at.
func (e *Exec) exploreWatch(s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Dir   string   `json:"dir"`
		Paths []string `json:"paths"`
		For   int      `json:"for"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if len(p.Paths) > files.MaxLive || p.For < 1 || p.For > maxWatch {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad paths"}
	}
	root, err := e.exploreRoot(p.Dir)
	if err != nil {
		return nil, err
	}
	paths := slices.Compact(slices.Sorted(slices.Values(p.Paths)))
	w := e.live
	w.mu.Lock()
	defer w.mu.Unlock()
	for dir, old := range w.dirs {
		gone := false
		select {
		case <-old.s.Done():
			gone = true
		default:
		}
		if dir != p.Dir && !gone {
			continue
		}
		// it goes on as it is; a timer that has just ended it makes a new one
		if dir == p.Dir && !gone && slices.Equal(old.paths, paths) && old.until.Reset(time.Duration(p.For)*time.Second) {
			return map[string]int{"for": p.For}, nil
		}
		old.stop()
		delete(w.dirs, dir)
	}
	if len(paths) == 0 {
		return map[string]int{"for": 0}, nil
	}
	ctx, stop := context.WithCancel(context.Background())
	w.dirs[p.Dir] = &watching{paths: paths, s: s, stop: stop, until: time.AfterFunc(time.Duration(p.For)*time.Second, stop)}
	go func() {
		select {
		case <-s.Done():
			stop()
		case <-ctx.Done():
		}
	}()
	go files.WatchFolders(ctx, e.Policy, root, paths, func() {
		if !e.paused.Load() {
			_ = s.Notify(ctx, ExploreChanged, map[string]string{"dir": p.Dir})
		}
	})
	return map[string]int{"for": p.For}, nil
}
