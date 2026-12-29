// Package gitread asks the git of this machine about the repositories of a folder: a fixed set of questions of the
// explorer of the agent's app, no shell. A repository is untrusted data: its settings, hooks and attributes may name
// programs, and reading starts none of them. What git prints goes back in the form the questions of the sandbox print it
// in, so the server takes both apart with the same code.
//
// spec: brief/connections.md#чтение-git-на-машине
// spec: brief/client-app.md#чтение-git-в-песочнице
package gitread

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

const (
	// oneFor is how long one git command goes
	oneFor = 20 * time.Second
	// roomMax bytes of what git prints
	roomMax = 4_000_000
	// late and full are the exits told when the time or the room ran out, as `timeout` and a closed pipe tell them
	late = 124
	full = 141
)

// settings that would start a program or change what git prints, off for every command.
var settings = []string{
	"safe.directory=*",
	"core.fsmonitor=false", "core.hooksPath=/dev/null", "core.pager=cat", "core.untrackedCache=false", "core.logAllRefUpdates=false", "core.alternateRefsCommand=true",
	"diff.external=", "log.showSignature=false", "commit.gpgSign=false", "submodule.recurse=false", "color.ui=false", "gc.auto=0", "maintenance.auto=false",
}

// inert are the settings of the person that name no program and change what counts as changed: without core.autocrlf
// every file touched on Windows looks changed whole.
const inert = `^core\.(autocrlf|eol|excludesfile|longpaths|symlinks|precomposeunicode)$`

var version = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

var found = sync.OnceValue(find)

// Git is the program of git on this machine; "" — there is none, or it is older than 2.32: that one does not know how to
// leave the settings of the person out.
func Git() string { return found() }

func find() string {
	path, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	// on macOS without the developer tools this name opens a window that offers to install them
	if runtime.GOOS == "darwin" && path == "/usr/bin/git" && exec.Command("/usr/bin/xcode-select", "-p").Run() != nil {
		return ""
	}
	out, code := run(context.Background(), path, "", clean(), 1000, "version")
	m := version.FindSubmatch(out)
	if code != 0 || m == nil {
		return ""
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	if major < 2 || (major == 2 && minor < 32) {
		return ""
	}
	return path
}

// base is the environment of the client without the variables of git.
func base() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(strings.ToUpper(v), "GIT_") || strings.HasPrefix(strings.ToUpper(v), "LC_ALL=")
	})
}

// clean is the environment of every question: no settings of the system or of the person, no question to them, no way
// to the network.
func clean() []string {
	return append(base(), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0",
		"GIT_LITERAL_PATHSPECS=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none", "GIT_NO_REPLACE_OBJECTS=1",
		"NoDefaultCurrentDirectoryInExePath=1")
}

// room keeps the first max bytes and says when there were more. The buffer is not embedded: its ReadFrom would take all.
type room struct {
	b    bytes.Buffer
	max  int
	over func()
	full bool
}

func (r *room) Write(p []byte) (int, error) {
	if left := r.max - r.b.Len(); len(p) > left {
		r.b.Write(p[:max(left, 0)])
		if !r.full {
			r.full = true
			r.over()
		}
		return len(p), nil
	}
	return r.b.Write(p)
}

// call is how a command goes: its input, whether what it says of errors is kept with the rest, and for how long.
type call struct {
	in     []byte
	errors bool
	time   time.Duration
}

// run starts git with a list of arguments and returns what it printed and its exit: late — the time ran out, full — the
// room did.
func run(ctx context.Context, git, dir string, env []string, max int, args ...string) ([]byte, int) {
	return start(ctx, git, dir, env, max, call{time: oneFor}, args...)
}

func start(ctx context.Context, git, dir string, env []string, max int, how call, args ...string) ([]byte, int) {
	ctx, stop := context.WithTimeout(ctx, how.time)
	defer stop()
	cmd := exec.Command(git, args...)
	cmd.Dir, cmd.Env = dir, env
	enough := make(chan struct{})
	out := &room{max: max, over: func() {
		// a command that changes something goes to its end, whatever it says
		if !how.errors {
			close(enough)
		}
	}}
	cmd.Stdout = out
	if how.errors {
		cmd.Stderr = out
	}
	if how.in != nil {
		cmd.Stdin = bytes.NewReader(how.in)
	}
	cmd.WaitDelay = 5 * time.Second
	shell.Group(cmd)
	if err := cmd.Start(); err != nil {
		return nil, 127
	}
	tree := shell.Hold(cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		tree.Release()
		var exit *exec.ExitError
		switch {
		case out.full && !how.errors:
			return out.b.Bytes(), full
		case err == nil:
			return out.b.Bytes(), 0
		case errors.As(err, &exit) && exit.ExitCode() >= 0:
			return out.b.Bytes(), exit.ExitCode()
		}
		return out.b.Bytes(), 1
	case <-enough:
		tree.End()
		<-done
		return out.b.Bytes(), full
	case <-ctx.Done():
		tree.End()
		<-done
		return out.b.Bytes(), late
	}
}

// own keeps the inert settings of the person, key=value, for a while: they change seldom.
var own = struct {
	sync.Mutex
	at   time.Time
	args []string
}{}

func personal(ctx context.Context, git string) []string {
	own.Lock()
	defer own.Unlock()
	if !own.at.IsZero() && time.Since(own.at) < 5*time.Minute {
		return own.args
	}
	args := []string{}
	for _, scope := range []string{"--system", "--global"} {
		out, code := run(ctx, git, "", append(base(), "LC_ALL=C"), 20_000, "config", scope, "--includes", "-z", "--get-regexp", inert)
		if code != 0 {
			continue
		}
		for _, one := range strings.Split(string(out), "\x00") {
			// a name with no value means true
			key, value, has := strings.Cut(one, "\n")
			if key == "" {
				continue
			}
			if !has {
				value = "true"
			}
			args = append(args, key+"="+value)
		}
	}
	// a question that was cut short says nothing of the settings
	if ctx.Err() == nil {
		own.at, own.args = time.Now(), args
	}
	return args
}
