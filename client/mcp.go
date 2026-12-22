package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// MCPChanged is the notification of the client: the .mcp.json of a folder changed, the server asks the list again.
const MCPChanged = "mcp.changed"

// MCPExited tells the server a process of an entry ended, with the tail of what it wrote to stderr.
const MCPExited = "mcp.exit"

// MaxMCP processes of entries at once; more — busy.
const MaxMCP = 8

// MCPOffReason is the refusal while the person turned the MCP of this machine off.
const MCPOffReason = "the MCP of this machine are turned off by the person on it"

// mcpBody is the most of an answer of an entry with an address carried back; a stream of events goes on until it.
const mcpBody = 32 << 20

// stderrTail is how much of the end of stderr of an entry is kept to tell why it ended.
const stderrTail = 2000

// mcpRequestHeaders are the headers of the protocol the server may give a request; the entry adds its own.
var mcpRequestHeaders = map[string]bool{"Accept": true, "Content-Type": true, "Mcp-Session-Id": true, "Mcp-Protocol-Version": true, "Last-Event-Id": true}

// mcpBaseEnv are the variables of this session a process of an entry gets besides its own: what a program needs to
// find itself and its folders, nothing of the client.
//
// ref: references/hermes-agent/tools/mcp_tool_config.py@e96221fa:L199-L221 (_build_safe_env) — a filtered environment
// plus the server's own variables
var mcpBaseEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TMPDIR", "TERM",
	"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
	"SystemRoot", "SystemDrive", "windir", "PATHEXT", "TEMP", "TMP", "USERPROFILE", "USERNAME", "APPDATA",
	"LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH", "ComSpec", "ProgramFiles", "ProgramFiles(x86)", "ProgramData",
	"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "OS"}

// mcpRunning are the processes of entries now: a pause or the end of the link ends them.
type mcpRunning struct {
	mu    sync.Mutex
	trees map[*shell.Tree]struct{}
}

func (r *mcpRunning) add(t *shell.Tree) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trees[t] = struct{}{}
}

func (r *mcpRunning) remove(t *shell.Tree) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.trees, t)
}

// endAll ends every process of an entry.
func (r *mcpRunning) endAll() {
	r.mu.Lock()
	trees := make([]*shell.Tree, 0, len(r.trees))
	for t := range r.trees {
		trees = append(trees, t)
	}
	r.mu.Unlock()
	for _, t := range trees {
		t.End()
	}
}

// EndMCP ends every process of an entry: the link went, or the person paused the client.
func (e *Exec) EndMCP() { e.mcp.endAll() }

// mcpFolder is the folder asked when it is the working folder or a folder of a project, else a refusal.
func (e *Exec) mcpFolder(what, dir string) error {
	if err := e.held(what); err != nil {
		return err
	}
	if e.NoMCP {
		return e.refuse(what, MCPOffReason)
	}
	for _, d := range e.skillFolders() {
		if files.SameFolder(d, dir) {
			return nil
		}
	}
	e.tell(Event{Done: true, Line: "MCP of " + visible(dir) + " refused: not the working folder or a folder of a project"})
	return e.refuse(what, "not the working folder or a folder of a project")
}

// mcpList answers the entries of .mcp.json of the working folder or of a folder of a project: names, commands, the
// names of variables and headers and the print of each — never a value of them.
//
// spec: brief/skills-mcp.md#согласие-и-что-видит-сервер
func (e *Exec) mcpList(params json.RawMessage) (any, error) {
	var p struct {
		Dir string `json:"dir"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := e.mcpFolder("mcp", p.Dir); err != nil {
		return nil, err
	}
	list, cut, err := files.ReadMCP(p.Dir, e.MCPKey)
	if err != nil {
		e.tell(Event{Done: true, Line: "MCP of " + visible(p.Dir) + " not read: " + err.Error()})
		return nil, e.refuse("mcp", "the .mcp.json of the folder is not read: "+err.Error())
	}
	out := make([]files.MCPEntry, 0, len(list))
	for _, r := range list {
		out = append(out, r.MCPEntry)
	}
	e.tell(Event{Done: true, Line: fmt.Sprintf("MCP of %s: %d", visible(p.Dir), len(out))})
	e.notify("mcp", map[string]any{"phase": "list", "dir": p.Dir, "count": len(out), "cut": cut})
	return map[string]any{"servers": out, "cut": cut}, nil
}

// mcpEntry finds the entry the server named, of the kind asked, with the print it names: the server chooses an entry,
// never what it runs.
func (e *Exec) mcpEntry(dir, name, print, kind string) (files.MCPRun, error) {
	list, _, err := files.ReadMCP(dir, e.MCPKey)
	if err != nil {
		return files.MCPRun{}, e.refuse("mcp", "the .mcp.json of the folder is not read")
	}
	for _, r := range list {
		if r.Name != name {
			continue
		}
		switch {
		case r.Print != print:
			return r, e.refuse("mcp", "the entry changed: list the folder again")
		case r.Kind != kind:
			return r, e.refuse("mcp", "the entry is of another kind")
		case r.Disabled:
			return r, e.refuse("mcp", "the entry is disabled in .mcp.json")
		}
		return r, nil
	}
	return files.MCPRun{}, e.refuse("mcp", "no such entry in .mcp.json")
}

// mcpEnv is the environment of a process of an entry: the safe part of this session and the entry's own.
func mcpEnv(own map[string]string) []string {
	out := []string{}
	for _, k := range mcpBaseEnv {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	for k, v := range own {
		out = append(out, k+"="+v)
	}
	if runtime.GOOS == "windows" {
		// as the shells of the client: a program is not looked for in the folder before PATH
		out = append(out, "NoDefaultCurrentDirectoryInExePath=1")
	}
	return out
}

// tail keeps the end of what a process writes.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > stderrTail {
		t.buf = t.buf[len(t.buf)-stderrTail:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return shell.Mask(string(t.buf))
}

// mcpOpen starts the process of an stdio entry in its folder and carries its stdin and stdout through the stream the
// server opened before it asked: JSON-RPC lines both ways. The process ends with the stream, a pause, the end of the
// link or its own end; then the server is told the code and the tail of stderr.
//
// spec: brief/skills-mcp.md#процессы-и-вызовы
func (e *Exec) mcpOpen(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Dir    string `json:"dir"`
		Name   string `json:"name"`
		Print  string `json:"sha256"`
		Stream uint32 `json:"stream"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	fail := func(err error) (any, error) {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	if err := e.mcpFolder("mcp", p.Dir); err != nil {
		return fail(err)
	}
	entry, err := e.mcpEntry(p.Dir, p.Name, p.Print, "stdio")
	if err != nil {
		return fail(err)
	}
	select {
	case e.mcpSlots <- struct{}{}:
	default:
		_ = st.Reset(ctx, "busy")
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d MCP processes already run here", MaxMCP)}
	}
	release := func() { <-e.mcpSlots }
	shown := visible(shell.Mask(strings.Join(append([]string{entry.Command}, entry.Args...), " ")))
	cmd := exec.Command(entry.Command, entry.Args...)
	cmd.Dir = p.Dir
	cmd.Env = mcpEnv(entry.EnvValues)
	shell.Group(cmd)
	stdin, err1 := cmd.StdinPipe()
	stdout, err2 := cmd.StdoutPipe()
	errs := &tail{}
	cmd.Stderr = errs
	if err1 != nil || err2 != nil {
		release()
		return fail(e.refuse("mcp", "no pipes for the process"))
	}
	if err := cmd.Start(); err != nil {
		release()
		e.tell(Event{Done: true, Line: "MCP " + p.Name + " not started: " + err.Error()})
		return fail(e.refuse("mcp", "the command of the entry did not start: "+err.Error()))
	}
	tree := shell.Hold(cmd)
	e.mcp.add(tree)
	e.tell(Event{Line: "MCP " + p.Name + " started: " + shown})
	e.notify("mcp", map[string]any{"phase": "start", "dir": p.Dir, "name": p.Name, "command": shown})
	bg := context.WithoutCancel(ctx)
	go func() { // stream → stdin; the stream reset by the server ends the process
		r := &streamReader{ctx: bg, st: st}
		_, err := io.Copy(stdin, r)
		_ = stdin.Close()
		if err != nil {
			tree.End()
		}
	}()
	go func() {
		defer release()
		_, _ = io.Copy(streamWriter{bg, st}, stdout)
		err := cmd.Wait()
		tree.End()
		e.mcp.remove(tree)
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		_ = st.CloseWrite(bg)
		e.tell(Event{Done: true, Line: fmt.Sprintf("MCP %s ended: %d", p.Name, code)})
		e.notify("mcp", map[string]any{"phase": "end", "dir": p.Dir, "name": p.Name, "exit": code})
		_ = s.Notify(bg, MCPExited, map[string]any{"dir": p.Dir, "name": p.Name, "exit": code, "stderr": errs.String()})
	}()
	return map[string]any{}, nil
}

// mcpRequest makes one HTTP request of an entry with an address: the address and the headers are the entry's, read
// here; the server gives the method, the body and the headers of the protocol. The direction must be in the network
// list of policy.json, redirects are not followed. The answer names the status and the headers of the protocol; the
// body follows in the stream.
//
// spec: brief/skills-mcp.md#процессы-и-вызовы
func (e *Exec) mcpRequest(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Dir     string            `json:"dir"`
		Name    string            `json:"name"`
		Print   string            `json:"sha256"`
		Stream  uint32            `json:"stream"`
		Method  string            `json:"method"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	fail := func(err error) (any, error) {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	if p.Method != http.MethodPost && p.Method != http.MethodGet && p.Method != http.MethodDelete {
		return fail(&protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad method"})
	}
	if err := e.mcpFolder("mcp", p.Dir); err != nil {
		return fail(err)
	}
	entry, err := e.mcpEntry(p.Dir, p.Name, p.Print, "url")
	if err != nil {
		return fail(err)
	}
	if e.rulesErr != nil {
		return fail(e.refuse("mcp", "policy.json network is broken: "+e.rulesErr.Error()))
	}
	select {
	case e.conns <- struct{}{}:
	default:
		_ = st.Reset(ctx, "busy")
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d connections already open here", MaxConns)}
	}
	release := func() { <-e.conns }
	rules := e.rules
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			// spec: brief/skills-mcp.md#процессы-и-вызовы — only a direction of the network list of the person
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				n, err := strconv.Atoi(port)
				if err != nil {
					return nil, err
				}
				return rules.Dial(ctx, host, n)
			},
			ResponseHeaderTimeout: 60 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	reqCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	req, err := http.NewRequestWithContext(reqCtx, p.Method, entry.Address, bytes.NewReader([]byte(p.Body)))
	if err != nil {
		cancel()
		release()
		return fail(e.refuse("mcp", "bad address of the entry"))
	}
	for k, v := range p.Headers {
		k = http.CanonicalHeaderKey(k)
		if mcpRequestHeaders[k] && len(v) <= 1024 && !strings.ContainsAny(v, "\r\n") {
			req.Header.Set(k, v)
		}
	}
	for k, v := range entry.HeaderSet {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		release()
		var refused *shell.Refused
		if errors.As(err, &refused) {
			e.tell(Event{Done: true, Line: "MCP " + p.Name + " refused: " + refused.Reason})
			return fail(e.refuse("mcp", refused.Reason))
		}
		e.tell(Event{Done: true, Line: "MCP " + p.Name + " failed"})
		return fail(e.refuse("mcp", "the request of the entry failed"))
	}
	e.tell(Event{Done: true, Line: fmt.Sprintf("MCP %s %s: %d", p.Name, p.Method, resp.StatusCode)})
	bg := context.WithoutCancel(ctx)
	go func() { // a reset of the stream by the server ends the request
		r := &streamReader{ctx: bg, st: st}
		_, _ = io.Copy(io.Discard, r)
		cancel()
	}()
	go func() {
		defer release()
		defer cancel()
		defer resp.Body.Close()
		if _, err := io.Copy(streamWriter{bg, st}, io.LimitReader(resp.Body, mcpBody)); err != nil {
			_ = st.Reset(bg, "failed")
			return
		}
		_ = st.CloseWrite(bg)
	}()
	return map[string]any{"status": resp.StatusCode, "headers": map[string]string{
		"Content-Type":   resp.Header.Get("Content-Type"),
		"Mcp-Session-Id": resp.Header.Get("Mcp-Session-Id"),
	}}, nil
}

// WatchMCP looks at the .mcp.json of the folders every skillsEvery and calls changed with a folder whose file came,
// went or was edited, until ctx ends. Paused or turned off, it says nothing.
func (e *Exec) WatchMCP(ctx context.Context, changed func(dir string)) {
	e.watchMCP(ctx, skillsEvery, changed)
}

func (e *Exec) watchMCP(ctx context.Context, every time.Duration, changed func(dir string)) {
	if e.NoMCP {
		return
	}
	seen := map[string]string{}
	for _, dir := range e.skillFolders() {
		seen[dir] = files.MCPPrint(dir)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	held := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if e.paused.Load() {
				held = true
				continue
			}
			resumed := held
			held = false
			for _, dir := range e.skillFolders() {
				now := files.MCPPrint(dir)
				if old, ok := seen[dir]; ok && old == now && !resumed {
					continue
				}
				seen[dir] = now
				changed(dir)
			}
		}
	}
}
