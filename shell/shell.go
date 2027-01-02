// Package shell runs one command of the agent in bash, CMD or PowerShell: under the client local policy of the machine,
// with a timeout that ends the whole process tree, the output kept as its beginning and its end.
//
// spec: brief/connections.md#команды-на-машине
// ref: references/hermes-agent/tools/browser_use_cli.py@e96221fa:L590-L601 (_kill_cli_process_group) — the tree is
//
//	ended as a whole: the process group on POSIX, taskkill /T /F on Windows; a drain deadline after the kill
//	(here exec.Cmd.WaitDelay) keeps a grandchild holding the pipes from wedging the call
package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Limits of one request; the server keeps the same.
const (
	MaxCwd      = 1024
	MaxEnv      = 32
	MaxEnvValue = 4096
	MaxStdin    = 65536
	MinOutput   = 1024
	MaxOutput   = 65536
	MaxTimeout  = 600
	// MaxKeep is the life of a command that goes on in the background.
	MaxKeep = 8 * 3600
	// MaxRunning commands at once on one machine; more — busy.
	MaxRunning = 4
)

// MaxCommandOf is the longest command of a shell, in bytes. CMD takes a line of 8191 characters with what the client puts
// before the command; PowerShell gets it in base64 of UTF-16, in the 32767 characters of one process line. Bash on Windows
// (MSYS) cuts an argument of its command line without a word somewhere over 8100 bytes: the beginning of a command would
// run as the whole of it. Bytes are never fewer than characters.
//
// spec: brief/connections.md#предел-команды
func MaxCommandOf(shell string) int {
	switch shell {
	case "cmd":
		return 8000
	case "powershell":
		return 12000
	}
	if runtime.GOOS == "windows" {
		return 8000
	}
	return 16000
}

// Request is one command: params of the method exec.
type Request struct {
	Shell   string            `json:"shell"`
	Command string            `json:"command"`
	Cwd     *string           `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Stdin   *string           `json:"stdin,omitempty"`
	Timeout int               `json:"timeout"`
	Output  int               `json:"output"`
	// Changes asks to tell the files the command changes in its folder (files.Watch).
	Changes bool `json:"changes,omitempty"`
	// Folder asks to tell the folder the command ended in (bash and PowerShell).
	Folder bool `json:"folder,omitempty"`
	// Keep lets the command outlive its call, up to MaxKeep.
	Keep bool `json:"keep,omitempty"`
}

// Result is what came of it. Exit is nil when the command was ended before it exited by itself.
type Result struct {
	Exit     *int   `json:"exit"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Cut      bool   `json:"cut"`
	TimedOut bool   `json:"timedOut"`
	Ms       int64  `json:"ms"`
	// Folder is where the next command may start; FolderOut — this one ended where none may. Neither — it is not known.
	Folder    string `json:"folder,omitempty"`
	FolderOut bool   `json:"folderOut,omitempty"`
}

// Refused is a request the machine does not run: the client local policy or a bad request. The server shows its reason.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "refused: " + r.Reason }

// NoShell is a shell this machine does not have.
type NoShell struct{ Shell string }

func (e *NoShell) Error() string { return "no shell " + e.Shell }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// forbidden names make a read run code: the loader, the start of shells, where programs are found (Б17).
var forbidden = regexp.MustCompile(`(?i)^(LD_.*|DYLD_.*|BASH_ENV|ENV|PATH|PATHEXT|COMSPEC|PSMODULEPATH|PROMPT_COMMAND|SHELLOPTS|BASHOPTS|BASH_FUNC_.*|PERL5OPT|PYTHONSTARTUP|NODE_OPTIONS|GIT_.*|COR_.*|CORECLR_.*|COMPLUS_.*|DOTNET_.*|PSEXECUTIONPOLICYPREFERENCE|MERCURIUS_.*)$`)

// check refuses what is not a well-formed request or what the client local policy does not allow.
func check(r Request, p Policy) error {
	switch {
	case r.Shell != "bash" && r.Shell != "cmd" && r.Shell != "powershell":
		return &Refused{"unknown shell " + r.Shell}
	case strings.TrimSpace(r.Command) == "":
		return &Refused{"the command is empty"}
	case len(r.Command) > MaxCommandOf(r.Shell):
		return &Refused{fmt.Sprintf("the command is longer than %d bytes", MaxCommandOf(r.Shell))}
	case r.Keep && (r.Timeout < 1 || r.Timeout > MaxKeep):
		return &Refused{"the life of a kept command is out of 1..28800 seconds"}
	case !r.Keep && (r.Timeout < 1 || r.Timeout > MaxTimeout):
		return &Refused{"the timeout is out of 1..600 seconds"}
	case r.Output < MinOutput || r.Output > MaxOutput:
		return &Refused{"the output window is out of 1024..65536 bytes"}
	case r.Stdin != nil && len(*r.Stdin) > MaxStdin:
		return &Refused{"stdin is longer than 64 KiB"}
	case len(r.Env) > MaxEnv:
		return &Refused{"more than 32 environment variables"}
	case r.Cwd != nil && (len(*r.Cwd) > MaxCwd || !filepath.IsAbs(*r.Cwd)):
		return &Refused{"the folder must be an absolute path up to 1024 bytes"}
	}
	for name, value := range r.Env {
		if !envName.MatchString(name) || len(value) > MaxEnvValue || strings.ContainsRune(value, 0) {
			return &Refused{"a bad environment variable " + safeName(name)}
		}
		if forbidden.MatchString(name) {
			return &Refused{"the environment variable " + name + " is never set by the agent"}
		}
	}
	if !p.AllowsShell(r.Shell) {
		return &Refused{"the shell " + r.Shell + " is off on this machine"}
	}
	return nil
}

func safeName(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return fmt.Sprintf("%q", s)
}

// Live is what a running command has printed so far.
type Live struct{ out, err *window }

// NewLive is for a command with this window of output.
func NewLive(output int) *Live { return &Live{&window{limit: output}, &window{limit: output}} }

// Seen are both streams as they are now.
func (l *Live) Seen() (string, string) { return l.out.String(), l.err.String() }

// Run is RunLive with nobody looking meanwhile.
func Run(ctx context.Context, r Request, p Policy) (Result, error) {
	return RunLive(ctx, r, p, NewLive(r.Output))
}

// RunLive runs the command. A cancel of ctx ends the tree and returns ctx's error; the timeout of the request ends it and
// returns a result with TimedOut.
func RunLive(ctx context.Context, r Request, p Policy, live *Live) (Result, error) {
	if err := check(r, p); err != nil {
		return Result{}, err
	}
	dir, err := p.folder(r.Cwd)
	if err != nil {
		return Result{}, err
	}
	before, file := "", report(r)
	if file != "" {
		before = folderPrefix(r.Shell)
		defer os.Remove(file)
	}
	cmd, err := command(r.Shell, before+r.Command)
	if err != nil {
		return Result{}, err
	}
	run, stop := context.WithTimeout(ctx, time.Duration(r.Timeout)*time.Second)
	defer stop()
	cmd.Dir = dir
	cmd.Env = environment(r)
	if file != "" {
		cmd.Env = append(cmd.Env, folderVar+"="+file)
	}
	if r.Stdin != nil {
		cmd.Stdin = strings.NewReader(*r.Stdin)
	}
	out, errOut := live.out, live.err
	cmd.Stdout = out
	cmd.Stderr = errOut
	tree(cmd)
	cmd.WaitDelay = 5 * time.Second
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, &NoShell{r.Shell}
	}
	j := attach(cmd)
	defer j.release()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-run.Done():
		killTree(cmd, j)
		waitErr = <-done
	}
	res := Result{Stdout: out.String(), Stderr: errOut.String(), Cut: out.cut || errOut.cut, Ms: time.Since(started).Milliseconds()}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if errors.Is(run.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		return res, nil
	}
	var exitErr *exec.ExitError
	switch {
	case waitErr == nil:
		code := 0
		res.Exit = &code
	case errors.As(waitErr, &exitErr) && exitErr.ExitCode() >= 0:
		code := exitErr.ExitCode()
		res.Exit = &code
	}
	if before != "" {
		res.Folder, res.FolderOut = told(file, dir, p)
		// a mistake in the first line is shown by bash with what stands before the command
		res.Stderr = strings.ReplaceAll(res.Stderr, before, "")
	}
	return res, nil
}

// environment is the client's own environment and the pairs of the request. On Windows a program is not looked up in
// the working folder first (Б18): a planted findstr.bat there does not answer for findstr.
func environment(r Request) []string {
	env := os.Environ()
	for name, value := range r.Env {
		env = append(env, name+"="+value)
	}
	if r.Shell == "cmd" || r.Shell == "powershell" {
		env = append(env, "NoDefaultCurrentDirectoryInExePath=1")
	}
	return env
}

// window keeps the first and the last bytes of a stream, limit in all: the middle of a long output is what goes.
type window struct {
	mu    sync.Mutex
	limit int
	head  bytes.Buffer
	tail  []byte
	cut   bool
}

func (w *window) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	headMax := w.limit / 2
	if room := headMax - w.head.Len(); room > 0 {
		take := min(room, len(p))
		w.head.Write(p[:take])
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	tailMax := w.limit - headMax
	w.tail = append(w.tail, p...)
	if len(w.tail) > tailMax {
		w.cut = true
		w.tail = append([]byte(nil), w.tail[len(w.tail)-tailMax:]...)
	}
	return n, nil
}

func (w *window) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut {
		return w.head.String() + "…" + string(w.tail)
	}
	return w.head.String() + string(w.tail)
}

var _ io.Writer = (*window)(nil)

var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)((?:password|passwd|pwd|token|secret|api[_-]?key)\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`),
	regexp.MustCompile(`[A-Za-z0-9_\-+/]{32,}={0,2}`),
	regexp.MustCompile(`(?i)((?:-password|-string)\s+)('[^']*'|"[^"]*"|[^\s()]+)`),
	regexp.MustCompile(`(?i)(convertto-securestring\s+)('[^']*'|"[^"]*"|[^\s()-][^\s()]*)`),
	regexp.MustCompile(`(?i)(net(?:\.exe)?\s+use\s+\S+\s+)([^\s/]\S*)`),
}

// Mask hides what looks like a secret before a command is printed or logged (Б21): the log of the machine is read by
// its user, not by the agent, but it stays on the disk.
func Mask(s string) string {
	s = secrets[0].ReplaceAllString(s, "${1}***")
	s = secrets[1].ReplaceAllString(s, "${1}***")
	s = secrets[3].ReplaceAllString(s, "${1}***")
	s = secrets[4].ReplaceAllString(s, "${1}***")
	s = secrets[5].ReplaceAllString(s, "${1}***")
	return secrets[2].ReplaceAllString(s, "***")
}
