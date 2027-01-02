package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// Limits of the results kept for a server that lost the link.
const (
	// resultKept is how long the result of a command waits for the server.
	resultKept = 15 * time.Minute
	// maxResults are kept at once; the oldest goes first.
	maxResults = 32
	// keptFor is how long the result of a command of the background waits, maxKept — how many of them go at once beside the
	// commands of calls. More results than maxResults are not kept of either kind.
	keptFor = 24 * time.Hour
	maxKept = 8
	// maxPeek bounds the waiting of exec.peek, in seconds.
	maxPeek = 25
	// maxKeys are remembered after their results are gone, so a command never runs twice.
	maxKeys = 4096
	// endWait bounds the end of the commands when the client stops.
	endWait = 6 * time.Second
)

var keyForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// command is one command with a key: it belongs to the client, not to the link it came over.
type command struct {
	cancel context.CancelFunc
	done   chan struct{}
	lost   sync.Once
	res    any
	err    error
	// ended is when it finished; zero — it runs
	ended time.Time
	// gone: the result is not kept any more, only the key is
	gone bool
	// live is what it printed so far
	live    *shell.Live
	started time.Time
	// free gives back its place among the commands of calls, once
	free func()
	// may: its call asked to let it go on; kept: it does, its call is over
	may, kept bool
}

// commands are the commands with a key of this run of the client. A lost link leaves them running, and the server
// that comes back asks for the result by the key; the same key never starts a second command.
//
// spec: clients/connect/BRIEF.md#команда-переживает-обрыв
// ref: references/hermes-agent/tools/process_registry.py@e96221fa:L66-L67 (FINISHED_TTL_SECONDS, MAX_PROCESSES) — a
//
//	finished process is kept for a while and the oldest goes first; here the keys stay longer than the results
type commands struct {
	mu     sync.Mutex
	born   time.Time
	now    func() time.Time
	byKey  map[string]*command
	order  []string
	closed bool
}

func newCommands() *commands {
	return &commands{born: time.Now(), now: time.Now, byKey: map[string]*command{}}
}

// find is the command of a key; nil — this run of the client never had it.
func (c *commands) find(key string) *command {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tidy()
	return c.byKey[key]
}

// begin gives the command of a key, a new one (fresh) with the context it runs under when there was none; nil — the
// client is stopping.
func (c *commands) begin(key string) (cmd *command, ctx context.Context, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tidy()
	if cmd := c.byKey[key]; cmd != nil {
		return cmd, nil, false
	}
	if c.closed {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd = &command{cancel: cancel, done: make(chan struct{}), started: c.now()}
	c.byKey[key] = cmd
	c.order = append(c.order, key)
	return cmd, ctx, true
}

func (c *commands) finish(cmd *command, res any, err error) {
	c.mu.Lock()
	cmd.res, cmd.err, cmd.ended = res, err, c.now()
	c.mu.Unlock()
	cmd.cancel()
	close(cmd.done)
}

// tidy lets the old results go and keeps their keys. Called under the lock.
func (c *commands) tidy() {
	kept := 0
	for i := len(c.order) - 1; i >= 0; i-- {
		cmd := c.byKey[c.order[i]]
		if cmd.ended.IsZero() || cmd.gone {
			continue
		}
		kept++
		if kept > maxResults || c.now().Sub(cmd.ended) > c.termOf(cmd) {
			cmd.res, cmd.err, cmd.gone = nil, nil, true
		}
	}
	for len(c.order) > maxKeys && c.byKey[c.order[0]].gone {
		delete(c.byKey, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *commands) termOf(cmd *command) time.Duration {
	if cmd.kept {
		return keptFor
	}
	return resultKept
}

// background lets a command go on after its call and frees the place it had among the commands of calls; false — too many
// go already: it runs on, in the place it has.
func (c *commands) background(cmd *command) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cmd.kept || !cmd.ended.IsZero() {
		return true
	}
	n := 0
	for _, other := range c.byKey {
		if other.kept && other.ended.IsZero() {
			n++
		}
	}
	cmd.kept = true
	if n >= maxKept {
		return false
	}
	if cmd.free != nil {
		cmd.free()
	}
	return true
}

// forget drops the result of a finished command; its key stays.
func (c *commands) forget(cmd *command) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !cmd.ended.IsZero() {
		cmd.res, cmd.err, cmd.gone, cmd.live = nil, nil, true, nil
	}
}

// result is what came of a finished command.
func (c *commands) result(cmd *command) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cmd.gone {
		return map[string]any{"known": true, "gone": true}, nil
	}
	return cmd.res, cmd.err
}

// end stops every command and starts no more.
func (c *commands) end() {
	c.mu.Lock()
	c.closed = true
	var running []*command
	for _, cmd := range c.byKey {
		if cmd.ended.IsZero() {
			running = append(running, cmd)
		}
	}
	c.mu.Unlock()
	for _, cmd := range running {
		cmd.cancel()
	}
	limit := time.After(endWait)
	for _, cmd := range running {
		select {
		case <-cmd.done:
		case <-limit:
			return
		}
	}
}

// Busy — a command of the agent runs here now.
func (e *Exec) Busy() bool { return len(e.slots) > 0 }

// EndCommands ends the commands that outlived the link and drops the files it broke half way: the client stops, or the
// server refused this machine.
func (e *Exec) EndCommands() {
	e.jobs.end()
	e.unfinished.Clear()
}

// await gives the result of a command with a key. The cancel of the request by the server ends the command; a lost
// link leaves it running.
func (e *Exec) await(ctx context.Context, s *protocol.Session, cmd *command) (any, error) {
	select {
	case <-cmd.done:
		return e.jobs.result(cmd)
	case <-ctx.Done():
	}
	if s != nil {
		select {
		case <-s.Done():
			cmd.lost.Do(func() {
				e.tell(Event{Done: true, Line: "the link is lost: the command goes on, its result waits for the agent"})
			})
			return nil, ctx.Err()
		default:
		}
	}
	cmd.cancel()
	<-cmd.done
	return e.jobs.result(cmd)
}

func keyOf(params json.RawMessage, method string) (string, error) {
	var p struct {
		Key string `json:"key"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || !keyForm.MatchString(p.Key) {
		return "", &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params of " + method}
	}
	return p.Key, nil
}

// execResult waits for the command of a key and gives its result. A key this run of the client never had comes back
// with how long the client runs: the server knows from it whether the command could have run.
func (e *Exec) execResult(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	key, err := keyOf(params, "exec.result")
	if err != nil {
		return nil, err
	}
	if err := e.held("exec"); err != nil {
		return nil, err
	}
	cmd := e.jobs.find(key)
	if cmd == nil {
		return map[string]any{"known": false, "up_ms": time.Since(e.jobs.born).Milliseconds()}, nil
	}
	return e.await(ctx, s, cmd)
}

// execPeek tells of the command of a key without holding it: a cancel of the request or a lost link leaves the command as
// it is. Ended — its result; running — what it has printed so far, the last bytes of each stream.
//
// spec: clients/connect/BRIEF.md#команда-в-фоне
func (e *Exec) execPeek(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Key   string `json:"key"`
		Wait  int    `json:"wait"`
		Bytes int    `json:"bytes"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || !keyForm.MatchString(p.Key) || p.Wait < 0 || p.Wait > maxPeek || p.Bytes < 0 || p.Bytes > shell.MaxOutput {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params of exec.peek"}
	}
	if err := e.held("exec"); err != nil {
		return nil, err
	}
	cmd := e.jobs.find(p.Key)
	if cmd == nil {
		return map[string]any{"known": false, "up_ms": time.Since(e.jobs.born).Milliseconds()}, nil
	}
	if p.Wait > 0 {
		select {
		case <-cmd.done:
		case <-time.After(time.Duration(p.Wait) * time.Second):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case <-cmd.done:
	default:
		e.jobs.mu.Lock()
		live, started, may := cmd.live, cmd.started, cmd.may
		e.jobs.mu.Unlock()
		if may {
			// the link was lost before the term of its call: whoever asks so does not hold it any more
			e.jobs.background(cmd)
		}
		out, errOut := "", ""
		if live != nil {
			out, errOut = live.Seen()
		}
		return map[string]any{"known": true, "running": true, "ms": e.jobs.now().Sub(started).Milliseconds(), "stdout": tailOf(out, p.Bytes), "stderr": tailOf(errOut, p.Bytes)}, nil
	}
	res, err := e.jobs.result(cmd)
	if err != nil {
		var rpc *protocol.RPCError
		if !errors.As(err, &rpc) {
			rpc = &protocol.RPCError{Code: protocol.CodeServerError, Message: "the command failed"}
		}
		return map[string]any{"known": true, "running": false, "error": map[string]any{"code": rpc.Code, "message": rpc.Message}}, nil
	}
	if m, ok := res.(map[string]any); ok {
		return m, nil
	}
	return map[string]any{"known": true, "running": false, "result": res}, nil
}

// tailOf is the end of a text, whole characters.
func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-n:], "")
}

// execForget drops the result the server has taken.
func (e *Exec) execForget(params json.RawMessage) (any, error) {
	key, err := keyOf(params, "exec.forget")
	if err != nil {
		return nil, err
	}
	cmd := e.jobs.find(key)
	if cmd != nil {
		e.jobs.forget(cmd)
	}
	return map[string]any{"known": cmd != nil}, nil
}

// execCancel ends the command of a key: the person stopped it while the link was lost. A pause does not hold it.
func (e *Exec) execCancel(params json.RawMessage) (any, error) {
	key, err := keyOf(params, "exec.cancel")
	if err != nil {
		return nil, err
	}
	cmd := e.jobs.find(key)
	if cmd != nil {
		cmd.cancel()
	}
	return map[string]any{"known": cmd != nil}, nil
}
