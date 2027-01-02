package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/client"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/release"
	"github.com/opencck/mercurius-connect/shell"
)

// globals are the flags of every command, anywhere on the line.
type globals struct {
	// home is the folder of the key, the settings, policy.json and actions.log
	home string
	// events: lines of JSON on stdout for a program, human text on stderr
	events bool
	// elevated: this process was started by another one with --admin, in a window of its own
	elevated bool
}

// splitGlobals takes --home and --events out of the arguments, wherever they stand.
func splitGlobals(args []string) (globals, []string, error) {
	var g globals
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			rest = append(rest, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch name {
		case "elevated":
			g.elevated = true
		case "events":
			g.events = true
			if hasValue {
				b, err := strconv.ParseBool(value)
				if err != nil {
					return g, nil, fmt.Errorf("--events=%s: true or false", value)
				}
				g.events = b
			}
		case "home":
			if !hasValue {
				if i+1 >= len(args) {
					return g, nil, errors.New("--home needs a folder")
				}
				i++
				value = args[i]
			}
			if value == "" {
				return g, nil, errors.New("--home needs a folder")
			}
			g.home = value
		default:
			rest = append(rest, a)
		}
	}
	return g, rest, nil
}

// homeEnv names the folder of the client when --home is not given.
const homeEnv = "MERCURIUS_CONNECT_HOME"

// configDir is the folder of the key, the settings, policy.json, actions.log and release.json: --home, else
// MERCURIUS_CONNECT_HOME, else the settings folder of the user. The desktop client keeps its own, so a client installed
// by hand keeps its key.
func configDir(g globals) (string, error) {
	home := g.home
	if home == "" {
		home = os.Getenv(homeEnv)
	}
	if home != "" {
		return filepath.Abs(home)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "mercurius-connect"), nil
}

// MaxEventLine is the longest line of --events; a longer event is replaced by its name and "cut".
const MaxEventLine = 64 << 10

// output is where the client speaks: human text, and with --events one JSON object per line on stdout for a program
// (the human text then goes to stderr, in the same words).
//
// spec: brief/connections.md#рабочий-каталог-машины
type output struct {
	mu     sync.Mutex
	human  io.Writer
	events io.Writer
	now    func() time.Time
}

func newOutput(events bool, stdout, stderr io.Writer) *output {
	o := &output{human: stdout, now: time.Now}
	if events {
		o.human, o.events = stderr, stdout
	}
	return o
}

func (o *output) say(a ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = fmt.Fprintln(o.human, a...)
}

func (o *output) sayf(format string, a ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = fmt.Fprintf(o.human, format+"\n", a...)
}

// notice is said to the person and given to a program as the event notice.
func (o *output) notice(message string) {
	o.say(message)
	o.event("notice", map[string]any{"message": message})
}

// event writes {"event":name,"at":RFC3339 UTC,...fields} as one line; control characters are escaped by JSON, and
// the fields carry only what the terminal shows (commands masked as in actions.log).
func (o *output) event(name string, fields map[string]any) {
	if o.events == nil {
		return
	}
	head, _ := json.Marshal(name)
	line := `{"event":` + string(head) + `,"at":"` + o.now().UTC().Format(time.RFC3339) + `"`
	if len(fields) > 0 {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(fields); err == nil {
			body := strings.TrimSuffix(b.String(), "\n")
			line += "," + body[1:len(body)-1]
		}
	}
	line += "}"
	if len(line)+1 > MaxEventLine {
		line = `{"event":` + string(head) + `,"at":"` + o.now().UTC().Format(time.RFC3339) + `","cut":true}`
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = io.WriteString(o.events, line+"\n")
}

// readCommands gives the words the person (or the desktop client) types, one a line, until the input ends.
func readCommands(in io.Reader) <-chan string {
	ch := make(chan string)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(in)
		for sc.Scan() {
			if w := strings.ToLower(strings.TrimSpace(sc.Text())); w != "" {
				ch <- w
			}
		}
	}()
	return ch
}

// workDir is the working folder of the machine: --dir, else the folder the client was started in. Absolute, existing,
// a folder, not on another machine.
//
// spec: brief/connections.md#рабочий-каталог-машины
func workDir(asked string) (string, error) {
	if asked == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("the working folder: %w", err)
		}
		asked = wd
	}
	if _, err := shell.CheckDir(asked); err != nil {
		return "", fmt.Errorf("working folder %s: %w", asked, err)
	}
	return filepath.Clean(asked), nil
}

// loadPolicy reads policy.json and makes the policy of this run: bad projects dropped, the folders of projects and the
// working folder allowed; the notes say what changed.
func loadPolicy(dir, work string) (shell.Policy, []string, error) {
	p, err := shell.LoadPolicy(dir)
	if err != nil {
		return p, nil, err
	}
	notes := p.CleanProjects()
	eff, more := p.Effective(work)
	return eff, append(notes, more...), nil
}

// newExec is what this machine lets the agent do under p: every action is printed and written to actions.log in the
// folder of the client, and given to a program as an event.
func newExec(dir string, p shell.Policy, o *output) *client.Exec {
	logPath := filepath.Join(dir, "actions.log")
	ex := client.NewExec(p, func(e client.Event) {
		mark := "→"
		if e.Done {
			mark = "←"
		}
		line := fmt.Sprintf("%s %s %s", time.Now().Format(time.DateTime), mark, e.Line)
		o.say(line)
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(f, line)
			_ = f.Close()
		}
	})
	ex.OnEvent(o.event)
	return ex
}

// fitHello keeps the projects that fit in a hello within device.MaxHandshakeMessage, with room for the key and the
// nonce the handshake adds; the rest are not named to the server, and the notes say which.
func fitHello(h device.Hello) (device.Hello, []string) {
	const budget = device.MaxHandshakeMessage - 2048
	if len(h.Projects) == 0 {
		return h, nil
	}
	h.Projects = maps.Clone(h.Projects)
	ids := slices.Sorted(maps.Keys(h.Projects))
	var notes []string
	for len(ids) > 0 {
		if b, _ := json.Marshal(h); len(b) <= budget {
			break
		}
		last := ids[len(ids)-1]
		ids = ids[:len(ids)-1]
		delete(h.Projects, last)
		notes = append(notes, fmt.Sprintf("Project %s is not named to the agent: the list of projects is too long for the handshake.", last))
	}
	if len(h.Projects) == 0 {
		h.Projects = nil
	}
	return h, notes
}

// runner keeps the link of join and run and obeys the commands typed on stdin.
type runner struct {
	o     *output
	dir   string // the folder of the client
	work  string // the working folder of the machine
	s     settings
	k     *device.Key
	code  string // the connect code, until the first handshake passes
	proxy string
	log   *slog.Logger
	// link keeps one link under ex until ctx ends; tests replace it
	link func(ctx context.Context, ex *client.Exec) error
}

// serve keeps the link until the server refuses it (the error), ctx ends or the person types quit (nil). quit closes
// the link with 1000 — the soft stop that works on Windows too, where no signal can be sent to a console program;
// reload reads policy.json again and connects anew, so the server hears what is allowed now.
func (r *runner) serve(ctx context.Context, ex *client.Exec, cmds <-chan string) error {
	if r.link == nil {
		r.link = r.connect
	}
	// the commands outlive a link, not the client: a stop and a refusal of the server end them
	defer ex.EndCommands()
	for {
		link, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func(ex *client.Exec) { done <- r.link(link, ex) }(ex)
		again := false
		for !again {
			select {
			case err := <-done:
				cancel()
				return err
			case word, ok := <-cmds:
				if !ok {
					cmds = nil
					ex.NoInput()
					continue
				}
				switch word {
				case "quit":
					r.o.say("Disconnecting.")
					cancel()
					return <-done
				case "pause":
					ex.SetPaused(true)
				case "resume":
					ex.SetPaused(false)
				case "screen-off":
					if !ex.StopScreen() {
						r.o.say("The screen is not shared.")
					}
				case "audio-off":
					if !ex.StopAudio() {
						r.o.say("The microphone is not shared.")
					}
				case "watch-off":
					if !ex.StopWatch() {
						r.o.say("The live screen and sound are not shared.")
					}
				case "stop":
					screenOff, audioOff, watchOff := ex.StopScreen(), ex.StopAudio(), ex.StopWatch()
					if !screenOff && !audioOff && !watchOff {
						r.o.say("Neither the screen nor the sound is shared.")
					}
				case "reload":
					next, ok := r.reload(ex)
					if !ok {
						continue
					}
					cancel()
					if err := <-done; err != nil {
						return err
					}
					ex, again = next, true
				default:
					if len(word) > 40 {
						word = word[:40]
					}
					r.o.sayf("Unknown command %q: type quit, pause, resume, reload, screen-off, audio-off or watch-off.", word)
				}
			}
		}
	}
}

// reload reads policy.json again; a broken file keeps the policy in force.
func (r *runner) reload(ex *client.Exec) (*client.Exec, bool) {
	p, notes, err := loadPolicy(r.dir, r.work)
	if err != nil {
		r.o.say("The policy is not read again:", err)
		r.o.event("error", map[string]any{"message": err.Error()})
		return nil, false
	}
	for _, n := range notes {
		r.o.notice(n)
	}
	r.o.say("policy.json is read again; connecting anew so the agent sees what is allowed now.")
	return ex.WithPolicy(p), true
}

// connect keeps one link under ex: the hello names what is allowed, the working folder and the folders of projects.
func (r *runner) connect(ctx context.Context, ex *client.Exec) error {
	hello, notes := fitHello(device.Hello{Role: "machine", Client: "mercurius-connect/" + version, Info: info(),
		Capabilities: ex.Capabilities(), Enroll: r.code, Dir: r.work, Projects: ex.Policy.Projects})
	for _, n := range notes {
		r.o.notice(n)
	}
	online := false
	cfg := client.Config{Server: r.s.Server, InstanceKey: r.s.InstanceKey, Key: r.k, Proxy: r.proxy, Hello: hello,
		// spec: brief/skills-mcp.md#раскрытие-по-проводу — the server hears when the skills of a folder change
		OnSession: func(ctx context.Context, s *protocol.Session) {
			// spec: brief/skills-mcp.md#mcp-машины — and when the .mcp.json of a folder changes; the processes of the
			//       entries end with the link
			go ex.WatchMCP(ctx, func(dir string) {
				_ = s.Notify(ctx, client.MCPChanged, map[string]string{"dir": dir})
			})
			defer ex.EndMCP()
			defer ex.EndWatch("the link ended")
			ex.WatchSkills(ctx, func(dir string) {
				_ = s.Notify(ctx, client.SkillsChanged, map[string]string{"dir": dir})
			})
		},
		Busy:   ex.Busy,
		OnLink: (&linkLog{path: filepath.Join(r.dir, "link.log"), max: linkLogMax}).write,
		OnState: func(state, detail string) {
			// a loss of a working link goes to actions.log with its reason: a bad network is seen there
			if state == "offline" && online {
				ex.Note("the link is lost: " + detail)
			}
			online = state == "online" || state == "pending"
			fields := map[string]any{"state": state, "detail": detail}
			if state == "offline" {
				fields["reason"] = detail
			}
			r.o.event("state", fields)
		},
		OnReady: func(rd device.Ready) {
			r.code = "" // spent: a reload connects without it
			r.o.say(readyLine(r.s.Server, rd))
			status := rd.Status
			if status == "" {
				status = "active"
			}
			projects := hello.Projects
			if projects == nil {
				projects = map[string]string{}
			}
			r.o.event("ready", map[string]any{"device": rd.Device, "name": rd.Name, "status": status,
				"fingerprint": r.k.Fingerprint(), "dir": r.work, "projects": projects})
			if exe, err := os.Executable(); err == nil {
				release.Cleanup(exe) // this version works: what an update on Windows moved aside may go
			}
			offer(r.dir, rd, r.o)
		}}
	r.o.sayf("This machine's key: %s\n%s", r.k.Fingerprint(), allowed(r.dir, r.work, ex))
	return client.Run(ctx, cfg, client.Handler(ex), r.log)
}
