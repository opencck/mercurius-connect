package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/gitread"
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

// PausedReason is the refusal of every request while the person at the machine holds the client paused.
const PausedReason = "paused by the person on this machine"

// Exec runs the commands of the agent under the client local policy, at most shell.MaxRunning at once, telling each one.
//
// spec: brief/connections.md#команды-на-машине
type Exec struct {
	Policy shell.Policy
	// Work is the working folder of the client: the server may ask the skills of it and of the folders of projects
	Work string
	// NoSkills — the person turned the skills of this machine off (--no-skills): skills is not named, the folders are
	// neither listed nor watched. The switch is the consent; the server does not change it.
	// spec: brief/skills-mcp.md#согласие-и-проверка
	NoSkills bool
	// home answers the home folder of the person; nil — the one of the system
	home func() (string, error)
	// NoMCP — the person turned the MCP entries of the folders off (--no-mcp): mcp is not named, nothing is listed,
	// started or asked. The switch is the consent; the server does not change it.
	// spec: brief/skills-mcp.md#согласие-и-что-видит-сервер
	NoMCP bool
	// MCPKey makes the print of an entry: it stays on this machine, so the server cannot try values against a print
	MCPKey []byte
	// processes of MCP entries at once, and the ones running now (a pause ends them)
	mcpSlots chan struct{}
	mcp      *mcpRunning
	tell     func(Event)
	slots    chan struct{}
	// transfers of files at once
	transfers chan struct{}
	// looks of the explorer at once: the ones past them wait
	looks chan struct{}
	// looked is when the person was last told that the folders are looked at
	looked *atomic.Int64
	// the folders the explorer has watched
	live *lives
	// a long text of the explorer that comes by parts
	parts *parts
	// connections through the network of the machine at once, and the directions allowed
	conns    chan struct{}
	rules    network.Rules
	rulesErr error
	// the screen, when the client started with --screen
	screen *screenState
	// the microphone, when the client started with --audio
	audio *audioState
	// the live screen and sound for people, when the client started with --watch or --listen
	watch *watchState
	// Admin — the client runs with the rights of an administrator (Windows) or as root: the server and the person see it
	Admin bool
	// jobs are the commands with a key: they outlive the link
	jobs *commands
	// unfinished are the files a lost link broke half way
	unfinished *files.Parts
	// paused by the person at the machine: every request is refused, the link stays
	paused *atomic.Bool
	// notify gives a program the same events as lines of JSON (--events)
	notify func(name string, fields map[string]any)
}

// NewExec — tell may be nil.
func NewExec(p shell.Policy, tell func(Event)) *Exec {
	if tell == nil {
		tell = func(Event) {}
	}
	rules, err := network.Parse(p.Network)
	return &Exec{Policy: p, tell: tell, slots: make(chan struct{}, shell.MaxRunning), transfers: make(chan struct{}, MaxTransfers), looks: make(chan struct{}, MaxLooks), looked: &atomic.Int64{}, live: &lives{dirs: map[string]*watching{}}, parts: &parts{},
		conns: make(chan struct{}, MaxConns), rules: rules, rulesErr: err, paused: &atomic.Bool{},
		mcpSlots: make(chan struct{}, MaxMCP), mcp: &mcpRunning{trees: map[*shell.Tree]struct{}{}},
		unfinished: &files.Parts{Lost: func(err error) bool { return errors.Is(err, protocol.ErrClosed) }},
		jobs:       newCommands(), notify: func(string, map[string]any) {}}
}

// WithPolicy is the same client with a policy read again: the limits of what runs at once, the screen and the pause
// stay shared, so a reload neither doubles the limits nor lifts a pause.
func (e *Exec) WithPolicy(p shell.Policy) *Exec {
	next := *e
	next.Policy = p
	next.rules, next.rulesErr = network.Parse(p.Network)
	return &next
}

// OnEvent gives every event to fn as well (name and fields of a line of --events); set before the link starts.
func (e *Exec) OnEvent(fn func(name string, fields map[string]any)) {
	if fn != nil {
		e.notify = fn
	}
}

// Note tells the person at the machine, and the log of actions, something about the link.
func (e *Exec) Note(line string) { e.tell(Event{Done: true, Line: line}) }

// SetPaused holds or lets go every request of the agent; the person at the machine does it, never the server.
func (e *Exec) SetPaused(on bool) {
	if e.paused.Swap(on) == on {
		return
	}
	if on {
		// a pause holds everything: the processes of MCP entries end, the next request after it starts them again
		e.mcp.endAll()
		e.EndWatch(PausedReason)
		e.tell(Event{Done: true, Line: "PAUSED: every request of the agent is refused until you type resume"})
	} else {
		e.tell(Event{Done: true, Line: "RESUMED: the agent's requests are served again"})
	}
	e.notify("paused", map[string]any{"paused": on})
}

// Paused — the person at the machine holds the client paused.
func (e *Exec) Paused() bool { return e.paused.Load() }

// refuse is the answer -32010 with its reason, told to a program as the event refused.
func (e *Exec) refuse(what, reason string) error {
	e.notify("refused", map[string]any{"what": what, "reason": reason})
	return &protocol.RPCError{Code: CodeRefused, Message: reason}
}

// held refuses a request while the client is paused.
func (e *Exec) held(what string) error {
	if e.paused.Load() {
		return e.refuse(what, PausedReason)
	}
	return nil
}

// Capabilities are what the client says in hello: exec:<shell> for every shell it would run.
func (e *Exec) Capabilities() []string {
	var out []string
	for _, s := range e.Policy.Available() {
		out = append(out, "exec:"+s)
	}
	out = append(out, "files", "files.root", "files.window", "files.resume", "files.expect", "exec.long", "exec.folder", "exec.keep", "changes", "settings")
	if e.Work != "" || len(e.Policy.Projects) > 0 {
		out = append(out, "explore", "explore.edit", "explore.parts", "explore.watch")
		if gitread.Git() != "" {
			out = append(out, "git", "git.act", "git.branches")
		}
	}
	if !e.NoSkills {
		out = append(out, "skills")
	}
	if !e.NoMCP {
		out = append(out, "mcp")
	}
	if len(e.rules) > 0 {
		out = append(out, "net")
	}
	if e.screen != nil && !e.screen.off.Load() {
		out = append(out, "screen")
	}
	if e.audio != nil && !e.audio.off.Load() {
		out = append(out, "audio")
	}
	if w := e.watch; w != nil && !w.off.Load() {
		if w.display != nil {
			out = append(out, "watch")
		}
		for _, s := range w.sounds {
			out = append(out, "listen:"+s)
		}
	}
	if e.Admin {
		out = append(out, "admin")
	}
	return append(out, "resume")
}

// run serves exec. A command with a key belongs to the client: a lost link leaves it running, and the same key joins
// it instead of starting another.
func (e *Exec) run(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var r struct {
		shell.Request
		Key string `json:"key,omitempty"`
		// Wait is how long the call of a kept command waits for its end, in seconds.
		Wait int `json:"wait,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || (r.Key != "" && !keyForm.MatchString(r.Key)) || (r.Keep && (r.Key == "" || r.Wait < 1 || r.Wait > shell.MaxTimeout)) || (!r.Keep && r.Wait != 0) {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params of exec"}
	}
	if err := e.held("exec"); err != nil {
		return nil, err
	}
	id := protocol.RequestID(ctx)
	if r.Key == "" {
		return e.perform(ctx, r.Request, id, nil)
	}
	cmd, own, fresh := e.jobs.begin(r.Key)
	if cmd == nil {
		return nil, e.refuse("exec", "the client is stopping")
	}
	if fresh {
		go func() {
			res, err := e.perform(own, r.Request, id, cmd)
			e.jobs.finish(cmd, res, err)
		}()
	}
	if r.Keep {
		// its call is over at the term, the command is not: the server asks for it by the key (exec.peek)
		term, stop := context.WithTimeout(ctx, time.Duration(r.Wait)*time.Second)
		defer stop()
		select {
		case <-cmd.done:
			return e.jobs.result(cmd)
		case <-term.Done():
			if ctx.Err() == nil {
				e.jobs.background(cmd)
				e.tell(Event{Line: "the command goes on in the background"})
				return map[string]any{"running": true}, nil
			}
		}
	}
	return e.await(ctx, s, cmd)
}

// perform runs one command until it ends or ctx does.
func (e *Exec) perform(ctx context.Context, r shell.Request, id string, cmd *command) (any, error) {
	live := shell.NewLive(min(max(r.Output, shell.MinOutput), shell.MaxOutput))
	select {
	case e.slots <- struct{}{}:
		free := sync.OnceFunc(func() { <-e.slots })
		defer free()
		if cmd != nil {
			e.jobs.mu.Lock()
			cmd.live, cmd.free, cmd.may = live, free, r.Keep
			e.jobs.mu.Unlock()
		}
	default:
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d commands already run here", shell.MaxRunning)}
	}
	e.tell(Event{Line: describe(r)})
	cwd := ""
	if r.Cwd != nil {
		cwd = *r.Cwd
	}
	e.notify("exec", map[string]any{"phase": "start", "id": id, "shell": r.Shell, "cwd": cwd,
		"command": visible(shell.Mask(r.Command)), "exit": nil, "ms": 0})
	var watch *files.Watch
	if r.Changes && r.Cwd != nil {
		watch = files.NewWatch(e.Policy, *r.Cwd)
	}
	res, err := shell.RunLive(ctx, r, e.Policy, live)
	ended := func(exit *int, ms int64) {
		var code any
		if exit != nil {
			code = *exit
		}
		e.notify("exec", map[string]any{"phase": "end", "id": id, "shell": r.Shell, "cwd": cwd,
			"command": visible(shell.Mask(r.Command)), "exit": code, "ms": ms})
	}
	var refused *shell.Refused
	var noShell *shell.NoShell
	switch {
	case errors.As(err, &refused):
		e.tell(Event{Done: true, Line: "refused: " + refused.Reason})
		ended(nil, 0)
		return nil, e.refuse("exec", refused.Reason)
	case errors.As(err, &noShell):
		e.tell(Event{Done: true, Line: "no shell " + noShell.Shell})
		ended(nil, 0)
		return nil, &protocol.RPCError{Code: CodeNoShell, Message: "no shell " + noShell.Shell + " on this machine"}
	case err != nil:
		e.tell(Event{Done: true, Line: "cancelled by the agent"})
		ended(nil, 0)
		return nil, &protocol.RPCError{Code: CodeCancelled, Message: "cancelled"}
	}
	e.tell(Event{Done: true, Line: outcome(res)})
	ended(res.Exit, res.Ms)
	return execResult{res, watch.Changes()}, nil
}

// execResult is the result of a command with the files it changed, when the server asked for them.
type execResult struct {
	shell.Result
	Changes []files.Change `json:"changes,omitempty"`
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
