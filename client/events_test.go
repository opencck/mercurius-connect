package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

type recorded struct {
	name   string
	fields map[string]any
}

type recorder struct {
	mu  sync.Mutex
	all []recorded
}

func (r *recorder) add(name string, f map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, recorded{name, f})
}

func (r *recorder) named(name string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	for _, e := range r.all {
		if e.name == name {
			out = append(out, e.fields)
		}
	}
	return out
}

func TestPauseRefusesEveryRequestUntilResume(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	rec := &recorder{}
	ex.OnEvent(rec.add)
	h := Handler(ex)
	ex.SetPaused(true)
	var rpc *protocol.RPCError
	if _, err := call(t, h, `{"shell":"`+native()+`","command":"echo hi","timeout":10,"output":4096}`); !errors.As(err, &rpc) || rpc.Code != CodeRefused || rpc.Message != PausedReason {
		t.Fatalf("exec while paused: %v", err)
	}
	if _, err := h(context.Background(), nil, "file.list", json.RawMessage(`{"path":"/"}`)); !errors.As(err, &rpc) || rpc.Message != PausedReason {
		t.Fatalf("file.list while paused: %v", err)
	}
	if _, err := h(context.Background(), nil, "ping", nil); err != nil {
		t.Fatalf("ping keeps the link: %v", err)
	}
	refused := rec.named("refused")
	if len(refused) != 2 || refused[0]["what"] != "exec" || refused[1]["what"] != "file" || refused[0]["reason"] != PausedReason {
		t.Fatalf("refused events %v", refused)
	}
	// a reload keeps the pause: the new policy shares the state of the old one
	next := ex.WithPolicy(shell.Policy{})
	if !next.Paused() {
		t.Fatal("the pause was lost by a reload")
	}
	ex.SetPaused(false)
	if next.Paused() {
		t.Fatal("resume did not reach the reloaded policy")
	}
	if _, err := call(t, Handler(next), `{"shell":"`+native()+`","command":"echo hi","timeout":10,"output":4096}`); err != nil {
		t.Fatalf("after resume: %v", err)
	}
}

func TestExecEventsCarryTheIdAndTheMaskedCommand(t *testing.T) {
	a, b := pipes()
	pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
	server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
		return nil, protocol.ErrMethodNotFound
	})
	ex := NewExec(shell.Policy{}, nil)
	rec := &recorder{}
	ex.OnEvent(rec.add)
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	if err := server.Request(ctx, "exec", map[string]any{"shell": native(), "command": "echo --password=hunter2", "timeout": 10, "output": 4096}, nil); err != nil {
		t.Fatal(err)
	}
	execs := rec.named("exec")
	if len(execs) != 2 || execs[0]["phase"] != "start" || execs[1]["phase"] != "end" {
		t.Fatalf("exec events %v", execs)
	}
	start, end := execs[0], execs[1]
	if start["id"] == "" || start["id"] != end["id"] || start["shell"] != native() {
		t.Fatalf("start %v end %v", start, end)
	}
	if c, _ := start["command"].(string); strings.Contains(c, "hunter2") || !strings.Contains(c, "echo") {
		t.Fatalf("command %q", c)
	}
	if end["exit"] != 0 {
		t.Fatalf("end %v", end)
	}
	if _, ok := start["exit"]; !ok || start["exit"] != nil {
		t.Fatalf("start has no exit yet: %v", start)
	}
}

func TestFileEventsTellTheOperation(t *testing.T) {
	root := t.TempDir()
	ex := NewExec(shell.Policy{Files: []string{root}}, nil)
	rec := &recorder{}
	ex.OnEvent(rec.add)
	if _, err := Handler(ex)(context.Background(), nil, "file.list", json.RawMessage(`{"path":`+quote(root)+`}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Handler(ex)(context.Background(), nil, "file.list", json.RawMessage(`{"path":"relative"}`)); err == nil {
		t.Fatal("a relative path was listed")
	}
	files := rec.named("file")
	if len(files) != 4 || files[0]["op"] != "list" || files[1]["ok"] != true || files[3]["ok"] != false {
		t.Fatalf("file events %v", files)
	}
	if r := rec.named("refused"); len(r) != 1 || r[0]["what"] != "file" {
		t.Fatalf("refused %v", r)
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestScreenOffStopsTheSharingAndSaysSo(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	rec := &recorder{}
	ex.OnEvent(rec.add)
	if ex.StopScreen() {
		t.Fatal("stopped a screen that is not shared")
	}
	ex.EnableScreen(&fakeDisplay{})
	if _, err := Handler(ex)(context.Background(), nil, "screen.act", json.RawMessage(`{"action":"move","x":1,"y":1,"space":{"w":10,"h":10}}`)); err != nil {
		t.Fatal(err)
	}
	if !ex.StopScreen() || ex.StopScreen() {
		t.Fatal("screen-off works once")
	}
	screens := rec.named("screen")
	if len(screens) != 3 || screens[0]["phase"] != "start" || screens[1]["phase"] != "act" || screens[1]["action"] != "move" || screens[2]["phase"] != "stop" {
		t.Fatalf("screen events %v", screens)
	}
	for _, c := range ex.Capabilities() {
		if c == "screen" {
			t.Fatal("hello still names the screen")
		}
	}
}
