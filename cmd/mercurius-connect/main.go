// Command mercurius-connect connects this machine to a Mercurius agent its owner runs. It is a visible program: it
// prints where it is connected and what is allowed, works as the user who started it, and stops on Ctrl+C.
//
// spec: brief/connections.md#видимость-и-локальная-политика
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/opencck/mercurius-connect/audio"
	"github.com/opencck/mercurius-connect/autostart"
	"github.com/opencck/mercurius-connect/client"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/release"
	"github.com/opencck/mercurius-connect/screen"
)

// version is set at release: -ldflags "-X main.version=v1.2.3".
var version = "dev"

const usage = `mercurius-connect connects this machine to your Mercurius agent.

  mercurius-connect join --server URL --server-key SHA256:... --code CODE [--yes] [--admin] [--dir DIR] [--no-skills] [--no-mcp] [--proxy URL]
      first connection, with the command the agent sent you
  mercurius-connect run [--admin] [--dir DIR] [--no-skills] [--no-mcp] [--proxy URL]
      connect again with the saved server and key
  mercurius-connect forget
      delete the key of this machine; the agent can no longer use it
  mercurius-connect update [--force] [--proxy URL]
      install the version the agent named (SHA-256 checked; older only with --force)
  mercurius-connect autostart on [--screen] [--audio] [--watch] [--listen] [--audio-system] [--no-skills] [--no-mcp] [--dir DIR] [--proxy URL] | off | status
      start this client when you log in (off by default; only you can turn it on)
  mercurius-connect version

Add --screen to join or run to let the agent see the screen and use the mouse and keyboard,
--audio to let it record the microphone (each recording is printed here).
Add --watch to let people the agent allows see the screen live, --listen to let them hear the microphone
live, --audio-system to let them hear what this computer plays; each time is printed here with who it is.
--admin (join, run) asks Windows for the rights of an administrator: its own window asks you, and the client goes on in
a new one. Commands, files and .mcp.json entries of the agent then have these rights. The start at login has none.
--dir is the working folder of the agent here; without it, the folder the client is started in.
The agent uses the skills in .mercurius/skills of the working folder and of the folders of projects;
--no-skills turns that off. It uses the MCP entries of .mcp.json there too (each process is printed here);
--no-mcp turns that off.

Anywhere on the line:
  --home DIR   the folder of the key, settings, policy.json and actions.log (or MERCURIUS_CONNECT_HOME)
  --events     one JSON event a line on stdout for a program; the text for you goes to stderr

While connected, type a word and Enter: quit, pause, resume, reload, screen-off, audio-off, watch-off (stop: all three).
`

type settings struct {
	Server      string `json:"server"`
	InstanceKey string `json:"server_key"`
}

func saveSettings(dir string, s settings) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	b, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
}

func loadSettings(dir string) (settings, error) {
	var s settings
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

type joinFlags struct {
	server, instanceKey, code, proxy, dir string
	yes, admin                            bool
	shares                                shares
}

// shares is what the person lets the agent use here beyond commands and files: the screen and the microphone are off
// unless asked for, the skills of the folders are on unless turned off.
type shares struct {
	screen, audio, noSkills, noMCP bool
	// for people, apart from the agent: the screen live, the microphone live, the sound of the system live
	watch, listen, system bool
}

// shareFlags adds the flags of what is shared to a set of flags.
func shareFlags(fs *flag.FlagSet, s *shares) {
	fs.BoolVar(&s.screen, "screen", false, "let the agent see the screen and use the mouse and keyboard")
	fs.BoolVar(&s.audio, "audio", false, "let the agent record the microphone")
	fs.BoolVar(&s.watch, "watch", false, "let people see the screen live")
	fs.BoolVar(&s.listen, "listen", false, "let people hear the microphone live")
	fs.BoolVar(&s.system, "audio-system", false, "let people hear what this computer plays live")
	fs.BoolVar(&s.noSkills, "no-skills", false, "do not give the agent the skills in .mercurius/skills of the folders")
	fs.BoolVar(&s.noMCP, "no-mcp", false, "do not give the agent the MCP entries of .mcp.json of the folders")
}

const adminUsage = "ask the system for the rights of an administrator"

var fingerprintForm = regexp.MustCompile(`^SHA256:[0-9a-f]{64}$`)

// codeEnv names the connect code when --code is not given.
const codeEnv = "MERCURIUS_CONNECT_CODE"

func parseJoin(args []string) (joinFlags, error) {
	var f joinFlags
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&f.server, "server", "", "address of the agent")
	fs.StringVar(&f.instanceKey, "server-key", "", "fingerprint of the agent's key")
	// MERCURIUS_CONNECT_CODE keeps the code off the command line, which other users of the computer can read
	fs.StringVar(&f.code, "code", os.Getenv(codeEnv), "one-time connect code (or MERCURIUS_CONNECT_CODE)")
	fs.StringVar(&f.proxy, "proxy", "", "proxy for the connection")
	fs.StringVar(&f.dir, "dir", "", "the working folder of the agent here (default: the current folder)")
	fs.BoolVar(&f.yes, "yes", false, "do not ask before connecting")
	fs.BoolVar(&f.admin, "admin", false, adminUsage)
	shareFlags(fs, &f.shares)
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	switch {
	case f.server == "":
		return f, errors.New("--server is required")
	case !fingerprintForm.MatchString(f.instanceKey):
		return f, errors.New("--server-key must be SHA256: and 64 hex digits")
	case f.code == "":
		return f, errors.New("--code is required")
	}
	if _, err := client.Endpoint(f.server); err != nil {
		return f, err
	}
	return f, nil
}

func info() device.Info {
	i := device.Info{OS: runtime.GOOS, Arch: runtime.GOARCH}
	i.Host, _ = os.Hostname()
	if u, err := user.Current(); err == nil {
		i.User = u.Username
	}
	return i
}

// loadKey is the key of this machine from its last join.
func loadKey(dir string) (*device.Key, error) {
	return device.LoadKey(filepath.Join(dir, "device.key"))
}

// newKey makes and keeps a new key: each join is a new registration, so a key the agent revoked never comes back with
// a new code, and the old key stops working here.
func newKey(dir string) (*device.Key, error) {
	k, err := device.GenerateKey()
	if err != nil {
		return nil, err
	}
	return k, k.Save(filepath.Join(dir, "device.key"))
}

// allowed says, before the connection, what this machine lets the agent do.
func allowed(dir, work string, ex *client.Exec) string {
	caps := ex.Capabilities()
	shells := "none"
	if len(caps) > 0 {
		shells = strings.Join(caps, ", ")
	}
	folders := "any (only the starting folder; commands read whatever this user may)"
	if len(ex.Policy.Cwd) > 0 {
		folders = strings.Join(ex.Policy.Cwd, ", ") + " (only the starting folder; commands read whatever this user may)"
	}
	files := "the home folder of this user"
	if len(ex.Policy.Files) > 0 {
		files = strings.Join(ex.Policy.Files, ", ")
	}
	rights := "of the user " + info().User
	if ex.Admin {
		rights = "of an ADMINISTRATOR (" + info().User + ")"
	}
	text := fmt.Sprintf("Rights: %s\nCommands: %s\nStarting folders: %s\nFolders for files: %s\nWorking folder: %s", rights, shells, folders, files, work)
	if len(ex.Policy.Projects) > 0 {
		ids := slices.Sorted(maps.Keys(ex.Policy.Projects))
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			parts = append(parts, id+" "+ex.Policy.Projects[id])
		}
		text += "\nFolders of projects: " + strings.Join(parts, ", ")
	}
	return text + fmt.Sprintf("\nPolicy: %s\nLog of actions: %s", filepath.Join(dir, "policy.json"), filepath.Join(dir, "actions.log"))
}

// readyLine is what the person sees after each successful handshake: a machine of a member waits on the line
// until the owner of the agent allows it, and the agent does not use it before that.
func readyLine(server string, r device.Ready) string {
	if r.Status == "pending" {
		return fmt.Sprintf("Connected to %s as %q; waiting for the owner's approval. Ctrl+C disconnects.", server, r.Name)
	}
	return fmt.Sprintf("Connected to %s as %q. Ctrl+C disconnects.", server, r.Name)
}

// offer keeps the release the agent named and says when it is newer than this client; nothing is installed by itself.
func offer(dir string, r device.Ready, out *output) {
	if r.Release == nil {
		return
	}
	o := release.Offer{Version: r.Release.Version, Sha256: r.Release.Sha256}
	if !o.Valid() || release.Save(dir, o) != nil {
		return
	}
	if release.Newer(o.Version, version) {
		out.notice(fmt.Sprintf("Version %s of this client is available (you run %s): mercurius-connect update", o.Version, version))
	}
}

// out is where this run speaks; main sets it from --events.
var out = newOutput(false, os.Stdout, os.Stderr)

func main() {
	g, args, err := splitGlobals(os.Args[1:])
	if err != nil {
		fail(err)
	}
	out = newOutput(g.events, os.Stdout, os.Stderr)
	rightsWindow = g.elevated
	if len(args) < 1 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := configDir(g)
	if err != nil {
		fail(err)
	}
	switch args[0] {
	case "version":
		out.say("mercurius-connect", version)
	case "join":
		f, err := parseJoin(args[1:])
		if err != nil {
			fail(err)
		}
		work, err := workDir(f.dir)
		if err != nil {
			fail(err)
		}
		codeHidden := f.code == os.Getenv(codeEnv)
		if f.admin && becomeAdmin(g, args, dir, work, f.proxy, codeHidden) {
			return
		}
		ex := prepare(dir, work, f.shares)
		if !f.yes && !client.Confirm(os.Stdin, out.human, f.server, f.instanceKey, ex.Capabilities()) {
			out.say("Not connected.")
			return
		}
		k, err := newKey(dir)
		if err != nil {
			fail(err)
		}
		s := settings{Server: f.server, InstanceKey: f.instanceKey}
		if err := saveSettings(dir, s); err != nil {
			fail(err)
		}
		r := &runner{o: out, dir: dir, work: work, s: s, k: k, code: f.code, proxy: f.proxy, log: log}
		finish(r.serve(ctx, ex, readCommands(os.Stdin)))
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		proxy := fs.String("proxy", "", "proxy for the connection")
		var sh shares
		shareFlags(fs, &sh)
		dirFlag := fs.String("dir", "", "the working folder of the agent here (default: the current folder)")
		admin := fs.Bool("admin", false, adminUsage)
		_ = fs.Parse(args[1:])
		s, err := loadSettings(dir)
		if err != nil {
			fail(fmt.Errorf("not joined yet — run the join command the agent sent you (%w)", err))
		}
		k, err := loadKey(dir)
		if err != nil {
			fail(err)
		}
		work, err := workDir(*dirFlag)
		if err != nil {
			fail(err)
		}
		if *admin && becomeAdmin(g, args, dir, work, *proxy, false) {
			return
		}
		ex := prepare(dir, work, sh)
		r := &runner{o: out, dir: dir, work: work, s: s, k: k, proxy: *proxy, log: log}
		finish(r.serve(ctx, ex, readCommands(os.Stdin)))
	case "update":
		fs := flag.NewFlagSet("update", flag.ExitOnError)
		force := fs.Bool("force", false, "install even an older version")
		proxy := fs.String("proxy", "", "proxy for the download")
		_ = fs.Parse(args[1:])
		o, err := release.Load(dir)
		if err != nil {
			fail(err)
		}
		exe, err := os.Executable()
		if err != nil {
			fail(err)
		}
		hc, err := client.HTTPClient(*proxy)
		if err != nil {
			fail(err)
		}
		if err := release.Update(ctx, hc, exe, version, o, *force, func(s string) { out.say(s) }); err != nil {
			fail(err)
		}
		out.sayf("Installed %s. Start the client again (or restart the autostart service).", o.Version)
	case "autostart":
		autostartCommand(g, dir, args[1:])
	case "forget":
		if err := os.Remove(filepath.Join(dir, "device.key")); err != nil && !errors.Is(err, os.ErrNotExist) {
			fail(err)
		}
		_ = os.Remove(filepath.Join(dir, "config.json"))
		out.say("The key of this machine is deleted.")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

// prepare reads the policy of this run and opens the screen for --screen and the microphone for --audio; what changed
// is said before the link.
func prepare(dir, work string, sh shares) *client.Exec {
	p, notes, err := loadPolicy(dir, work)
	if err != nil {
		fail(err)
	}
	for _, n := range notes {
		out.notice(n)
	}
	ex := newExec(dir, p, out)
	ex.Work = work
	ex.Admin = isAdmin()
	ex.NoSkills = sh.noSkills
	if sh.noSkills {
		out.say("The skills of the folders are not given to the agent (--no-skills).")
	}
	ex.NoMCP = sh.noMCP
	if sh.noMCP {
		out.say("The MCP entries of the folders are not given to the agent (--no-mcp).")
	} else {
		key, err := mcpKey(dir)
		if err != nil {
			fail(err)
		}
		ex.MCPKey = key
	}
	shareScreen(ex, sh.screen)
	shareAudio(ex, sh.audio)
	shareLive(ex, sh)
	return ex
}

// mcpKey is the key of the prints of MCP entries: made once, kept beside the key of the machine, never sent.
func mcpKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, "mcp.key")
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		return b, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, os.WriteFile(path, b, 0o600)
}

// finish ends join and run: quit and Ctrl+C stop with 0, a refusal of the server with 1.
func finish(err error) {
	if err != nil {
		fail(err)
	}
	out.event("state", map[string]any{"state": "stopped", "detail": ""})
	out.say("Disconnected.")
}

// autostartArgs is the command the system starts at login: the working folder always explicit (a service starts
// elsewhere), the folder of the client when it is not the default.
func autostartArgs(sh shares, proxy, work, home string) []string {
	run := []string{"run", "--dir", work}
	if sh.screen {
		run = append(run, "--screen")
	}
	if sh.audio {
		run = append(run, "--audio")
	}
	if sh.watch {
		run = append(run, "--watch")
	}
	if sh.listen {
		run = append(run, "--listen")
	}
	if sh.system {
		run = append(run, "--audio-system")
	}
	if sh.noSkills {
		run = append(run, "--no-skills")
	}
	if sh.noMCP {
		run = append(run, "--no-mcp")
	}
	if proxy != "" {
		run = append(run, "--proxy", proxy)
	}
	if home != "" {
		run = append(run, "--home", home)
	}
	return run
}

// autostartCommand turns the start at login on or off, or says its state; only this local command does it.
func autostartCommand(g globals, dir string, args []string) {
	if len(args) == 0 {
		fail(errors.New("autostart on [--screen] [--audio] [--watch] [--listen] [--audio-system] [--no-skills] [--no-mcp] [--dir DIR] [--proxy URL] | off | status"))
	}
	switch args[0] {
	case "on":
		fs := flag.NewFlagSet("autostart on", flag.ExitOnError)
		var sh shares
		shareFlags(fs, &sh)
		proxy := fs.String("proxy", "", "proxy for the connection")
		dirFlag := fs.String("dir", "", "the working folder of the agent here (default: the current folder)")
		_ = fs.Parse(args[1:])
		exe, err := os.Executable()
		if err != nil {
			fail(err)
		}
		work, err := workDir(*dirFlag)
		if err != nil {
			fail(err)
		}
		if *proxy != "" {
			if u, err := url.Parse(*proxy); err == nil && u.User != nil {
				out.say("Warning: the proxy password goes into the start command of the system (other programs of this user can read it). Prefer HTTPS_PROXY in the environment of your session.")
			}
		}
		home := ""
		if g.home != "" || os.Getenv(homeEnv) != "" {
			home = dir
		}
		where, err := autostart.Enable(exe, autostartArgs(sh, *proxy, work, home))
		if err != nil {
			fail(err)
		}
		out.say("The client starts at each login of this user:", where)
		out.say("Working folder:", work)
		if sh.screen {
			out.say("The SCREEN is shared at each login: the agent may see it and use the mouse and keyboard. Turn it off with: mercurius-connect autostart off")
		}
		if sh.audio {
			out.say("The MICROPHONE is shared at each login: the agent may record it. Turn it off with: mercurius-connect autostart off")
		}
	case "off":
		if err := autostart.Disable(); err != nil {
			fail(err)
		}
		out.say("The client no longer starts at login.")
	case "status":
		on, cmd := autostart.Status()
		if !on {
			out.say("Autostart is off.")
			return
		}
		out.say("Autostart is on:", cmd)
		if strings.Contains(cmd, "--screen") {
			out.say("The screen is shared at each login.")
		}
		if strings.Contains(cmd, "--audio") {
			out.say("The microphone is shared at each login.")
		}
		if strings.Contains(cmd, "--no-skills") {
			out.say("The skills of the folders are not given to the agent.")
		}
		if strings.Contains(cmd, "--no-mcp") {
			out.say("The MCP entries of the folders are not given to the agent.")
		}
	default:
		fail(errors.New("autostart on [--screen] [--audio] [--watch] [--listen] [--audio-system] [--no-skills] [--no-mcp] [--dir DIR] [--proxy URL] | off | status"))
	}
}

// shareScreen opens the display for --screen; a system without one says why and goes on without it.
func shareScreen(ex *client.Exec, on bool) {
	if !on {
		return
	}
	d, err := screen.Open()
	if err != nil {
		out.say("The screen is not shared:", err)
		return
	}
	ex.EnableScreen(d)
	out.say("The screen is shared: the agent may see it and use the mouse and keyboard; every action is printed here. Type stop and Enter to end the sharing.")
}

// shareAudio finds a way to record the microphone for --audio; a system without one says why and goes on without it.
func shareAudio(ex *client.Exec, on bool) {
	if !on {
		return
	}
	mic, err := audio.Open()
	if err != nil {
		out.say("The microphone is not shared:", err)
		return
	}
	ex.EnableAudio(mic)
	out.sayf("The microphone is shared (%s): the agent may record it; every recording is printed here. Type audio-off and Enter to end the sharing.", mic.Name())
}

// shareLive shows the screen and the sound of this machine live to people, for --watch, --listen and --audio-system; what
// this system does not have is said and left out.
//
// spec: brief/connections.md#живой-экран-и-звук
func shareLive(ex *client.Exec, sh shares) {
	if sh.watch {
		if d, err := screen.Open(); err != nil {
			out.say("The screen is not shown live:", err)
		} else {
			ex.EnableWatch(d)
			out.say("People the agent allows may see the screen live; who watches is printed here. Type watch-off and Enter to end it.")
		}
	}
	if !sh.listen && !sh.system {
		return
	}
	live := audio.OpenLive()
	var sounds []string
	for _, s := range live.Sources() {
		if (s == audio.Mic && sh.listen) || (s == audio.System && sh.system) || (s == audio.Both && sh.listen && sh.system) {
			sounds = append(sounds, s)
		}
	}
	if sh.listen && live.Taps[audio.Mic] == nil {
		out.say("The microphone is not given live: nothing here records it.")
	}
	if sh.system && live.Taps[audio.System] == nil {
		out.say("The sound of the system is not given live: this system has no way to it.")
	}
	if len(sounds) > 0 {
		ex.EnableListen(live, sounds)
		out.sayf("People the agent allows may hear live: %s; who listens is printed here. Type watch-off and Enter to end it.", strings.Join(sounds, ", "))
	}
}

func fail(err error) {
	out.event("error", map[string]any{"message": err.Error()})
	fmt.Fprintln(os.Stderr, "mercurius-connect:", err)
	keepWindow()
	os.Exit(1)
}
