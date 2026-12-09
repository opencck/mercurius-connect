// Command mercurius-connect connects this machine to a Mercurius agent its owner runs. It is a visible program: it
// prints where it is connected and what is allowed, works as the user who started it, and stops on Ctrl+C.
//
// spec: brief/connections.md#видимость-и-локальная-политика
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/opencck/mercurius-connect/autostart"
	"github.com/opencck/mercurius-connect/client"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/release"
	"github.com/opencck/mercurius-connect/screen"
	"github.com/opencck/mercurius-connect/shell"
)

// version is set at release: -ldflags "-X main.version=v1.2.3".
var version = "dev"

const usage = `mercurius-connect connects this machine to your Mercurius agent.

  mercurius-connect join --server URL --server-key SHA256:... --code CODE [--yes] [--proxy URL]
      first connection, with the command the agent sent you
  mercurius-connect run [--proxy URL]
      connect again with the saved server and key
  mercurius-connect forget
      delete the key of this machine; the agent can no longer use it
  mercurius-connect update [--force] [--proxy URL]
      install the version the agent named (SHA-256 checked; older only with --force)
  mercurius-connect autostart on [--screen] [--proxy URL] | off | status
      start this client when you log in (off by default; only you can turn it on)
  mercurius-connect version

Add --screen to join or run to let the agent see the screen and use the mouse and keyboard.
`

type settings struct {
	Server      string `json:"server"`
	InstanceKey string `json:"server_key"`
}

func configDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "mercurius-connect"), nil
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
	server, instanceKey, code, proxy string
	yes, screen                      bool
}

var fingerprintForm = regexp.MustCompile(`^SHA256:[0-9a-f]{64}$`)

func parseJoin(args []string) (joinFlags, error) {
	var f joinFlags
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&f.server, "server", "", "address of the agent")
	fs.StringVar(&f.instanceKey, "server-key", "", "fingerprint of the agent's key")
	fs.StringVar(&f.code, "code", "", "one-time connect code")
	fs.StringVar(&f.proxy, "proxy", "", "proxy for the connection")
	fs.BoolVar(&f.yes, "yes", false, "do not ask before connecting")
	fs.BoolVar(&f.screen, "screen", false, "let the agent see the screen and use the mouse and keyboard")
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

// executor is what this machine lets the agent run, by policy.json in the folder of the client: every command is
// printed and written to actions.log there, for the user of the machine.
func executor(dir string) (*client.Exec, error) {
	p, err := shell.LoadPolicy(dir)
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "actions.log")
	return client.NewExec(p, func(e client.Event) {
		mark := "→"
		if e.Done {
			mark = "←"
		}
		line := fmt.Sprintf("%s %s %s", time.Now().Format(time.DateTime), mark, e.Line)
		fmt.Println(line)
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(f, line)
			_ = f.Close()
		}
	}), nil
}

// allowed says, before the connection, what this machine lets the agent do.
func allowed(dir string, ex *client.Exec) string {
	caps := ex.Capabilities()
	shells := "none"
	if len(caps) > 0 {
		shells = strings.Join(caps, ", ")
	}
	folders := "any (only the starting folder; commands read whatever this user may)"
	if len(ex.Policy.Cwd) > 0 {
		folders = strings.Join(ex.Policy.Cwd, ", ") + " (only the starting folder; commands read whatever this user may)"
	}
	return fmt.Sprintf("Commands: %s\nStarting folders: %s\nPolicy: %s\nLog of actions: %s",
		shells, folders, filepath.Join(dir, "policy.json"), filepath.Join(dir, "actions.log"))
}

func connect(ctx context.Context, dir string, s settings, k *device.Key, code, proxy string, ex *client.Exec, log *slog.Logger) error {
	cfg := client.Config{Server: s.Server, InstanceKey: s.InstanceKey, Key: k, Proxy: proxy,
		Hello: device.Hello{Role: "machine", Client: "mercurius-connect/" + version, Info: info(), Capabilities: ex.Capabilities(), Enroll: code},
		OnReady: func(r device.Ready) {
			fmt.Println(readyLine(s.Server, r))
			if exe, err := os.Executable(); err == nil {
				release.Cleanup(exe) // this version works: what an update on Windows moved aside may go
			}
			offer(dir, r)
		}}
	fmt.Printf("This machine's key: %s\n%s\n", k.Fingerprint(), allowed(dir, ex))
	return client.Run(ctx, cfg, client.Handler(ex), log)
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
func offer(dir string, r device.Ready) {
	if r.Release == nil {
		return
	}
	o := release.Offer{Version: r.Release.Version, Sha256: r.Release.Sha256}
	if !o.Valid() || release.Save(dir, o) != nil {
		return
	}
	if release.Newer(o.Version, version) {
		fmt.Printf("Version %s of this client is available (you run %s): mercurius-connect update\n", o.Version, version)
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := configDir()
	if err != nil {
		fail(err)
	}
	switch os.Args[1] {
	case "version":
		fmt.Println("mercurius-connect", version)
	case "join":
		f, err := parseJoin(os.Args[2:])
		if err != nil {
			fail(err)
		}
		ex, err := executor(dir)
		if err != nil {
			fail(err)
		}
		shareScreen(ex, f.screen)
		if !f.yes && !client.Confirm(os.Stdin, os.Stdout, f.server, f.instanceKey, ex.Capabilities()) {
			fmt.Println("Not connected.")
			return
		}
		ex.WatchStop(os.Stdin)
		k, err := newKey(dir)
		if err != nil {
			fail(err)
		}
		s := settings{Server: f.server, InstanceKey: f.instanceKey}
		if err := saveSettings(dir, s); err != nil {
			fail(err)
		}
		if err := connect(ctx, dir, s, k, f.code, f.proxy, ex, log); err != nil {
			fail(err)
		}
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		proxy := fs.String("proxy", "", "proxy for the connection")
		screenFlag := fs.Bool("screen", false, "let the agent see the screen and use the mouse and keyboard")
		_ = fs.Parse(os.Args[2:])
		s, err := loadSettings(dir)
		if err != nil {
			fail(fmt.Errorf("not joined yet — run the join command the agent sent you (%w)", err))
		}
		k, err := loadKey(dir)
		if err != nil {
			fail(err)
		}
		ex, err := executor(dir)
		if err != nil {
			fail(err)
		}
		shareScreen(ex, *screenFlag)
		ex.WatchStop(os.Stdin)
		if err := connect(ctx, dir, s, k, "", *proxy, ex, log); err != nil {
			fail(err)
		}
	case "update":
		fs := flag.NewFlagSet("update", flag.ExitOnError)
		force := fs.Bool("force", false, "install even an older version")
		proxy := fs.String("proxy", "", "proxy for the download")
		_ = fs.Parse(os.Args[2:])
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
		if err := release.Update(ctx, hc, exe, version, o, *force, func(s string) { fmt.Println(s) }); err != nil {
			fail(err)
		}
		fmt.Printf("Installed %s. Start the client again (or restart the autostart service).\n", o.Version)
	case "autostart":
		autostartCommand(os.Args[2:])
	case "forget":
		if err := os.Remove(filepath.Join(dir, "device.key")); err != nil && !errors.Is(err, os.ErrNotExist) {
			fail(err)
		}
		_ = os.Remove(filepath.Join(dir, "config.json"))
		fmt.Println("The key of this machine is deleted.")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

// autostartCommand turns the start at login on or off, or says its state; only this local command does it.
func autostartCommand(args []string) {
	if len(args) == 0 {
		fail(errors.New("autostart on [--screen] [--proxy URL] | off | status"))
	}
	switch args[0] {
	case "on":
		fs := flag.NewFlagSet("autostart on", flag.ExitOnError)
		screenOn := fs.Bool("screen", false, "share the screen at each login")
		proxy := fs.String("proxy", "", "proxy for the connection")
		_ = fs.Parse(args[1:])
		exe, err := os.Executable()
		if err != nil {
			fail(err)
		}
		run := []string{"run"}
		if *screenOn {
			run = append(run, "--screen")
		}
		if *proxy != "" {
			if u, err := url.Parse(*proxy); err == nil && u.User != nil {
				fmt.Println("Warning: the proxy password goes into the start command of the system (other programs of this user can read it). Prefer HTTPS_PROXY in the environment of your session.")
			}
			run = append(run, "--proxy", *proxy)
		}
		where, err := autostart.Enable(exe, run)
		if err != nil {
			fail(err)
		}
		fmt.Println("The client starts at each login of this user:", where)
		if *screenOn {
			fmt.Println("The SCREEN is shared at each login: the agent may see it and use the mouse and keyboard. Turn it off with: mercurius-connect autostart off")
		}
	case "off":
		if err := autostart.Disable(); err != nil {
			fail(err)
		}
		fmt.Println("The client no longer starts at login.")
	case "status":
		on, cmd := autostart.Status()
		if !on {
			fmt.Println("Autostart is off.")
			return
		}
		fmt.Println("Autostart is on:", cmd)
		if strings.Contains(cmd, "--screen") {
			fmt.Println("The screen is shared at each login.")
		}
	default:
		fail(errors.New("autostart on [--screen] [--proxy URL] | off | status"))
	}
}

// shareScreen opens the display for --screen; a system without one says why and goes on without it.
func shareScreen(ex *client.Exec, on bool) {
	if !on {
		return
	}
	d, err := screen.Open()
	if err != nil {
		fmt.Println("The screen is not shared:", err)
		return
	}
	ex.EnableScreen(d)
	fmt.Println("The screen is shared: the agent may see it and use the mouse and keyboard; every action is printed here. Type stop and Enter to end the sharing.")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "mercurius-connect:", err)
	os.Exit(1)
}
