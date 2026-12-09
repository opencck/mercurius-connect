package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/opencck/mercurius-connect/network"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// Errors of the method exec, as the server reads them.
const (
	// CodeRefused — the client local policy or a bad request; the message is the reason.
	CodeRefused = -32010
	// CodeBusy — shell.MaxRunning commands already run.
	CodeBusy = -32011
	// CodeNoShell — this machine has no such shell.
	CodeNoShell = -32012
	// CodeCancelled — the server cancelled the command ($/cancel).
	CodeCancelled = -32013
)

// Event is what the person at the machine is told about a command: before it runs and when it ends.
type Event struct {
	Done bool
	Line string
}

// Exec runs the commands of the agent under the client local policy, at most shell.MaxRunning at once, telling each one.
//
// spec: brief/connections.md#команды-на-машине
type Exec struct {
	Policy shell.Policy
	tell   func(Event)
	slots  chan struct{}
	// transfers of files at once
	transfers chan struct{}
	// connections through the network of the machine at once, and the directions allowed
	conns    chan struct{}
	rules    network.Rules
	rulesErr error
	// the screen, when the client started with --screen
	screen *screenState
}

// NewExec — tell may be nil.
func NewExec(p shell.Policy, tell func(Event)) *Exec {
	if tell == nil {
		tell = func(Event) {}
	}
	rules, err := network.Parse(p.Network)
	return &Exec{Policy: p, tell: tell, slots: make(chan struct{}, shell.MaxRunning), transfers: make(chan struct{}, MaxTransfers), conns: make(chan struct{}, MaxConns), rules: rules, rulesErr: err}
}

// Capabilities are what the client says in hello: exec:<shell> for every shell it would run.
func (e *Exec) Capabilities() []string {
	var out []string
	for _, s := range e.Policy.Available() {
		out = append(out, "exec:"+s)
	}
	out = append(out, "files")
	if len(e.rules) > 0 {
		out = append(out, "net")
	}
	if e.screen != nil && !e.screen.off.Load() {
		out = append(out, "screen")
	}
	return out
}

func (e *Exec) run(ctx context.Context, params json.RawMessage) (any, error) {
	var r shell.Request
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params of exec"}
	}
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d commands already run here", shell.MaxRunning)}
	}
	e.tell(Event{Line: describe(r)})
	res, err := shell.Run(ctx, r, e.Policy)
	var refused *shell.Refused
	var noShell *shell.NoShell
	switch {
	case errors.As(err, &refused):
		e.tell(Event{Done: true, Line: "refused: " + refused.Reason})
		return nil, &protocol.RPCError{Code: CodeRefused, Message: refused.Reason}
	case errors.As(err, &noShell):
		e.tell(Event{Done: true, Line: "no shell " + noShell.Shell})
		return nil, &protocol.RPCError{Code: CodeNoShell, Message: "no shell " + noShell.Shell + " on this machine"}
	case err != nil:
		e.tell(Event{Done: true, Line: "cancelled by the agent"})
		return nil, &protocol.RPCError{Code: CodeCancelled, Message: "cancelled"}
	}
	e.tell(Event{Done: true, Line: outcome(res)})
	return res, nil
}

// describe is the line a person reads before a command runs: the shell, the folder, the masked command, the names of
// the variables and the size of stdin — never their values (Б21).
func describe(r shell.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s", r.Shell)
	if r.Cwd != nil {
		fmt.Fprintf(&b, " in %s", *r.Cwd)
	}
	fmt.Fprintf(&b, ": %s", visible(shell.Mask(r.Command)))
	if len(r.Env) > 0 {
		names := make([]string, 0, len(r.Env))
		for n := range r.Env {
			names = append(names, n)
		}
		slices.Sort(names)
		fmt.Fprintf(&b, " [env %s]", strings.Join(names, ", "))
	}
	if r.Stdin != nil {
		fmt.Fprintf(&b, " [stdin %d bytes]", len(*r.Stdin))
	}
	return b.String()
}

// visible shows control characters as marks: a carriage return or an escape in a command cannot overwrite the line
// the person at the machine reads.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '·'
		}
		return r
	}, s)
}

func outcome(r shell.Result) string {
	switch {
	case r.TimedOut:
		return fmt.Sprintf("stopped by the timeout after %d ms", r.Ms)
	case r.Exit == nil:
		return fmt.Sprintf("ended after %d ms", r.Ms)
	}
	return fmt.Sprintf("exit %d after %d ms", *r.Exit, r.Ms)
}
