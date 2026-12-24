package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

const key1 = "0123456789abcdef0123456789abcdef"

// slow is a command that takes about two seconds and then writes a line to the file.
func slow(file string) string {
	if runtime.GOOS == "windows" {
		return `ping -n 3 127.0.0.1 >nul & echo ran>>"` + file + `"`
	}
	return `sleep 2; echo ran >> "` + file + `"`
}

func execParams(t *testing.T, command, key string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"shell": native(), "command": command, "timeout": 20, "output": 4096, "key": key})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// deadSession is a session whose connection is already lost.
func deadSession() *protocol.Session {
	s := protocol.NewSession(nopConn{}, protocol.DefaultPolicy(), nil)
	s.Close()
	return s
}

type nopConn struct{}

func (nopConn) WriteText(context.Context, []byte) error   { return nil }
func (nopConn) WriteBinary(context.Context, []byte) error { return nil }
func (nopConn) Read(ctx context.Context) (bool, []byte, error) {
	<-ctx.Done()
	return false, nil, ctx.Err()
}
func (nopConn) Close(int, string) error { return nil }
func ask(h protocol.Handler, method, params string) (any, error) {
	return h(context.Background(), nil, method, json.RawMessage(params))
}

// A lost link does not stop a command with a key: it runs once, and its result waits for the server.
func TestACommandWithAKeyOutlivesTheLink(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran.txt")
	ex := NewExec(shell.Policy{}, nil)
	h := Handler(ex)
	ctx, lose := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); lose() }()
	params := execParams(t, slow(file), key1)
	if _, err := h(ctx, deadSession(), "exec", params); err == nil {
		t.Fatal("the lost link has no answer")
	}
	if !ex.Busy() {
		t.Fatal("the command goes on")
	}
	// the server comes back: the same key joins the command, it does not start another one
	res, err := h(context.Background(), nil, "exec.result", json.RawMessage(`{"key":"`+key1+`"}`))
	if r, ok := res.(execResult); err != nil || !ok || r.Exit == nil || *r.Exit != 0 {
		t.Fatalf("%#v %v", res, err)
	}
	if _, err := h(context.Background(), nil, "exec", params); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(file)
	if n := strings.Count(string(b), "ran"); n != 1 {
		t.Fatalf("ran %d times", n)
	}
}

// $/cancel of the server (the link is there) and exec.cancel after a loss both end the command.
func TestACommandWithAKeyIsCancelled(t *testing.T) {
	for name, stop := range map[string]func(h protocol.Handler, cancel context.CancelFunc){
		"by the request": func(_ protocol.Handler, cancel context.CancelFunc) { cancel() },
		"by the key": func(h protocol.Handler, _ context.CancelFunc) {
			if res, err := ask(h, "exec.cancel", `{"key":"`+key1+`"}`); err != nil || !res.(map[string]any)["known"].(bool) {
				t.Errorf("%v %v", res, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "ran.txt")
			h := Handler(NewExec(shell.Policy{}, nil))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { time.Sleep(300 * time.Millisecond); stop(h, cancel) }()
			live := protocol.NewSession(nopConn{}, protocol.DefaultPolicy(), nil)
			_, err := h(ctx, live, "exec", execParams(t, slow(file), key1))
			var rpc *protocol.RPCError
			if !errors.As(err, &rpc) || rpc.Code != CodeCancelled {
				t.Fatalf("%v", err)
			}
			time.Sleep(2500 * time.Millisecond)
			if _, err := os.Stat(file); err == nil {
				t.Fatal("the command went on after the cancel")
			}
		})
	}
}

// An unknown key says how long the client runs: the server repeats a change only when the client could not have run it.
func TestAnUnknownKeyIsTold(t *testing.T) {
	h := Handler(NewExec(shell.Policy{}, nil))
	time.Sleep(20 * time.Millisecond)
	res, err := ask(h, "exec.result", `{"key":"`+key1+`"}`)
	m, _ := res.(map[string]any)
	if err != nil || m["known"] != false || m["up_ms"].(int64) < 10 {
		t.Fatalf("%v %v", res, err)
	}
	var rpc *protocol.RPCError
	for _, bad := range []string{`{"key":"x"}`, `{}`, `{"key":"` + key1 + `","more":1}`} {
		if _, err := ask(h, "exec.result", bad); !errors.As(err, &rpc) || rpc.Code != protocol.CodeInvalidParams {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if _, err := h(context.Background(), nil, "exec", execParams(t, "echo hi", "short")); !errors.As(err, &rpc) || rpc.Code != protocol.CodeInvalidParams {
		t.Fatalf("a bad key: %v", err)
	}
}

// A result that is not kept any more is told as gone, never as unknown: the server would run the command again.
func TestAnOldResultIsGoneNotUnknown(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	h := Handler(ex)
	if _, err := h(context.Background(), nil, "exec", execParams(t, "echo hi", key1)); err != nil {
		t.Fatal(err)
	}
	ex.jobs.now = func() time.Time { return time.Now().Add(resultKept + time.Minute) }
	res, err := ask(h, "exec.result", `{"key":"`+key1+`"}`)
	if m, _ := res.(map[string]any); err != nil || m["known"] != true || m["gone"] != true {
		t.Fatalf("%v %v", res, err)
	}
	// nor does the same key run again
	if res, err := h(context.Background(), nil, "exec", execParams(t, "echo hi", key1)); err != nil || res.(map[string]any)["gone"] != true {
		t.Fatalf("%v %v", res, err)
	}
}

func TestAPauseHoldsTheResultAndTheEndStopsTheCommands(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ran.txt")
	ex := NewExec(shell.Policy{}, nil)
	h := Handler(ex)
	ctx, lose := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); lose() }()
	_, _ = h(ctx, deadSession(), "exec", execParams(t, slow(file), key1))
	ex.SetPaused(true)
	var rpc *protocol.RPCError
	if _, err := ask(h, "exec.result", `{"key":"`+key1+`"}`); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("paused: %v", err)
	}
	ex.SetPaused(false)
	ex.EndCommands()
	if ex.Busy() {
		t.Fatal("a command outlived the client")
	}
	if _, err := h(context.Background(), nil, "exec", execParams(t, "echo hi", strings.Repeat("a", 32))); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("a command after the end: %v", err)
	}
}

func TestTheRightsAndTheResumeAreNamed(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	has := func(c string) bool { return strings.Contains(" "+strings.Join(ex.Capabilities(), " ")+" ", " "+c+" ") }
	if !has("resume") || has("admin") {
		t.Fatalf("%v", ex.Capabilities())
	}
	ex.Admin = true
	if !has("admin") {
		t.Fatalf("%v", ex.Capabilities())
	}
}
