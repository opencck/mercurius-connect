package client

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// kept are the params of a command that may outlive its call, waited for one second.
func kept(t *testing.T, command string, more map[string]any) json.RawMessage {
	t.Helper()
	p := map[string]any{"shell": native(), "command": command, "timeout": 7200, "output": 4096, "keep": true, "wait": 1, "key": key1}
	for k, v := range more {
		p[k] = v
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func peek(t *testing.T, h protocol.Handler, wait string) map[string]any {
	t.Helper()
	res, err := ask(h, "exec.peek", `{"key":"`+key1+`","wait":`+wait+`,"bytes":1000}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAKeptCommandOutlivesItsCallAndIsAskedByTheKey(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	h := Handler(ex)
	res, err := h(context.Background(), nil, "exec", kept(t, slow(filepath.Join(t.TempDir(), "ran.txt")), nil))
	if m, ok := res.(map[string]any); err != nil || !ok || m["running"] != true {
		t.Fatalf("%#v %v", res, err)
	}
	if ex.Busy() {
		t.Error("it holds no place among the commands of calls")
	}
	m := peek(t, h, "0")
	if m["running"] != true || m["ms"].(float64) < 500 {
		t.Fatalf("%v", m)
	}
	// a request that is cancelled leaves it running
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, _ = h(ctx, nil, "exec.peek", json.RawMessage(`{"key":"`+key1+`","wait":20,"bytes":0}`))
	m = peek(t, h, "10")
	result, ok := m["result"].(map[string]any)
	if m["running"] != false || !ok || result["exit"] != float64(0) {
		t.Fatalf("%v", m)
	}
	if _, err := ask(h, "exec.forget", `{"key":"`+key1+`"}`); err != nil {
		t.Fatal(err)
	}
	if m = peek(t, h, "0"); m["gone"] != true {
		t.Fatalf("%v", m)
	}
}

func TestTheOutputOfARunningCommandIsSeenAndItIsStopped(t *testing.T) {
	h := Handler(NewExec(shell.Policy{}, nil))
	command := "echo begun; sleep 30"
	if native() == "cmd" {
		command = "echo begun& ping -n 30 127.0.0.1 >nul"
	}
	if _, err := h(context.Background(), nil, "exec", kept(t, command, nil)); err != nil {
		t.Fatal(err)
	}
	if m := peek(t, h, "0"); !strings.Contains(m["stdout"].(string), "begun") {
		t.Fatalf("%v", m)
	}
	if _, err := ask(h, "exec.cancel", `{"key":"`+key1+`"}`); err != nil {
		t.Fatal(err)
	}
	m := peek(t, h, "10")
	if e, ok := m["error"].(map[string]any); !ok || e["code"] != float64(CodeCancelled) {
		t.Fatalf("%v", m)
	}
}

func TestAShortKeptCommandAnswersItsCall(t *testing.T) {
	h := Handler(NewExec(shell.Policy{}, nil))
	res, err := h(context.Background(), nil, "exec", kept(t, "echo hi", map[string]any{"wait": 20}))
	if r, ok := res.(execResult); err != nil || !ok || !strings.Contains(r.Stdout, "hi") {
		t.Fatalf("%#v %v", res, err)
	}
}

func TestKeepNeedsAKeyAndATerm(t *testing.T) {
	h := Handler(NewExec(shell.Policy{}, nil))
	for _, bad := range []map[string]any{{"key": ""}, {"wait": 0}, {"wait": 601}, {"keep": false}} {
		var rpc *protocol.RPCError
		if _, err := h(context.Background(), nil, "exec", kept(t, "echo hi", bad)); !errors.As(err, &rpc) || rpc.Code != protocol.CodeInvalidParams {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, err := h(context.Background(), nil, "exec", kept(t, "echo hi", map[string]any{"timeout": shell.MaxKeep + 1})); err == nil {
		t.Error("a life over the limit was taken")
	}
}

func TestTheEndOfTheClientEndsKeptCommands(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	h := Handler(ex)
	if _, err := h(context.Background(), nil, "exec", kept(t, slow(filepath.Join(t.TempDir(), "x")), nil)); err != nil {
		t.Fatal(err)
	}
	ex.EndCommands()
	if m := peek(t, h, "0"); m["running"] != false {
		t.Fatalf("%v", m)
	}
}
