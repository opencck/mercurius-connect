package client

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

func native() string {
	if runtime.GOOS == "windows" {
		return "cmd"
	}
	return "bash"
}

func call(t *testing.T, h protocol.Handler, params string) (any, error) {
	t.Helper()
	return h(context.Background(), nil, "exec", json.RawMessage(params))
}

func TestExecRunsUnderThePolicyAndTellsWhatHappened(t *testing.T) {
	var events []Event
	ex := NewExec(shell.Policy{}, func(e Event) { events = append(events, e) })
	h := Handler(ex)

	res, err := call(t, h, `{"shell":"`+native()+`","command":"echo hi","timeout":10,"output":4096,"env":{"MC_SECRET":"v"},"stdin":"data"}`)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := res.(shell.Result)
	if !ok || !strings.Contains(r.Stdout, "hi") {
		t.Fatalf("%#v", res)
	}
	if len(events) != 2 || events[0].Done || !events[1].Done {
		t.Fatalf("start and end are told: %+v", events)
	}
	// the person at the machine sees the names of variables and the size of stdin, never their values (Б21)
	if strings.Contains(events[0].Line, "=v") || !strings.Contains(events[0].Line, "MC_SECRET") || strings.Contains(events[0].Line, "data") {
		t.Fatalf("%q", events[0].Line)
	}
}

func TestExecRefusalsCarryTheirCodes(t *testing.T) {
	h := Handler(NewExec(shell.Policy{Shells: []string{"powershell"}}, nil))
	var rpc *protocol.RPCError
	if _, err := call(t, h, `{"shell":"bash","command":"echo","timeout":10,"output":4096}`); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("policy: %v", err)
	}
	if _, err := call(t, h, `{"shell":"bash","command":"echo","timeout":10,"output":4096,"extra":1}`); !errors.As(err, &rpc) || rpc.Code != protocol.CodeInvalidParams {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := Handler(nil)(context.Background(), nil, "exec", json.RawMessage(`{}`)); !errors.Is(err, protocol.ErrMethodNotFound) {
		t.Fatalf("without exec the method is not there: %v", err)
	}
}

func TestExecIsLimitedToFourAtOnce(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	for i := 0; i < shell.MaxRunning; i++ {
		ex.slots <- struct{}{}
	}
	var rpc *protocol.RPCError
	if _, err := call(t, Handler(ex), `{"shell":"`+native()+`","command":"echo","timeout":10,"output":4096}`); !errors.As(err, &rpc) || rpc.Code != CodeBusy {
		t.Fatalf("%v", err)
	}
}

// A carriage return or an escape in a command cannot hide it from the person at the machine.
func TestTheLineShownHasNoControlCharacters(t *testing.T) {
	line := describe(shell.Request{Shell: "cmd", Command: "del x\r\x1b[2Kdir"})
	if strings.ContainsAny(line, "\r\x1b") {
		t.Fatalf("%q", line)
	}
}
