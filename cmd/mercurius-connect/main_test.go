package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/client"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/shell"
)

func TestSettingsRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mc")
	in := settings{Server: "https://agent.example", InstanceKey: "SHA256:ab"}
	if err := saveSettings(dir, in); err != nil {
		t.Fatal(err)
	}
	out, err := loadSettings(dir)
	if err != nil || out != in {
		t.Fatalf("got %+v %v", out, err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(dir)
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("folder mode %v", st.Mode().Perm())
		}
	}
}

func TestJoinFlags(t *testing.T) {
	f, err := parseJoin([]string{"--server", "https://agent.example", "--server-key", "SHA256:" + sixtyFour, "--code", "ABC"})
	if err != nil || f.server != "https://agent.example" || f.code != "ABC" || f.yes {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range [][]string{
		{"--server-key", "SHA256:" + sixtyFour, "--code", "ABC"},
		{"--server", "https://a", "--code", "ABC"},
		{"--server", "https://a", "--server-key", "SHA256:short", "--code", "ABC"},
		{"--server", "https://a", "--server-key", "SHA256:" + sixtyFour},
	} {
		if _, err := parseJoin(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestJoinTakesTheCodeFromTheEnvironment(t *testing.T) {
	t.Setenv("MERCURIUS_CONNECT_CODE", "FROMENV")
	f, err := parseJoin([]string{"--server", "https://agent.example", "--server-key", "SHA256:" + sixtyFour})
	if err != nil || f.code != "FROMENV" {
		t.Fatalf("%+v %v", f, err)
	}
}

const sixtyFour = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestReadyLineSaysWhenTheOwnerHasToDecide(t *testing.T) {
	active := readyLine("https://agent.example", device.Ready{Name: "desk"})
	pending := readyLine("https://agent.example", device.Ready{Name: "desk", Status: "pending"})
	if !strings.Contains(active, "Connected") || strings.Contains(active, "approval") {
		t.Fatalf("active: %q", active)
	}
	if !strings.Contains(pending, "approval") {
		t.Fatalf("pending: %q", pending)
	}
}

// A join is a new registration: a key the agent revoked must not come back with the new code.
func TestJoinMakesANewKey(t *testing.T) {
	dir := t.TempDir()
	first, err := newKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint() == second.Fingerprint() || kept.Fingerprint() != second.Fingerprint() {
		t.Fatalf("join must replace the key: %s %s %s", first.Fingerprint(), second.Fingerprint(), kept.Fingerprint())
	}
}

func TestGlobalFlagsStandAnywhere(t *testing.T) {
	g, rest, err := splitGlobals([]string{"--home", "kfolder", "--events", "join", "--yes", "--code", "C"})
	if err != nil || g.home != "kfolder" || !g.events || strings.Join(rest, " ") != "join --yes --code C" {
		t.Fatalf("%+v %v %v", g, rest, err)
	}
	g, rest, err = splitGlobals([]string{"run", "--events", "--home=k2", "--dir", "d"})
	if err != nil || g.home != "k2" || !g.events || strings.Join(rest, " ") != "run --dir d" {
		t.Fatalf("%+v %v %v", g, rest, err)
	}
	g, _, err = splitGlobals([]string{"run"})
	if err != nil || g.events || g.home != "" {
		t.Fatalf("%+v %v", g, err)
	}
	for _, bad := range [][]string{{"run", "--home"}, {"--home="}, {"--events=maybe"}} {
		if _, _, err := splitGlobals(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestTheFolderOfTheClient(t *testing.T) {
	t.Setenv("MERCURIUS_CONNECT_HOME", "")
	def, err := configDir(globals{})
	if err != nil || filepath.Base(def) != "mercurius-connect" {
		t.Fatalf("default %q %v", def, err)
	}
	own := t.TempDir()
	if got, _ := configDir(globals{home: own}); got != own {
		t.Fatalf("--home: %q", got)
	}
	env := t.TempDir()
	t.Setenv("MERCURIUS_CONNECT_HOME", env)
	if got, _ := configDir(globals{}); got != env {
		t.Fatalf("env: %q", got)
	}
	if got, _ := configDir(globals{home: own}); got != own {
		t.Fatalf("the flag wins over the environment: %q", got)
	}
}

func TestEventsAreLinesOfJSONAndHumanTextGoesAside(t *testing.T) {
	var stdout, stderr bytes.Buffer
	o := newOutput(true, &stdout, &stderr)
	o.say("Connected to x")
	o.event("state", map[string]any{"state": "online", "detail": "a\x1bb <c>"})
	o.event("exec", map[string]any{"command": strings.Repeat("x", MaxEventLine)})
	if stderr.String() != "Connected to x\n" {
		t.Fatalf("human: %q", stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	if !strings.HasPrefix(lines[0], `{"event":"state","at":"`) || strings.ContainsRune(lines[0], 0x1b) {
		t.Fatalf("line %q", lines[0])
	}
	var e struct {
		Event, At, State, Detail string
		Cut                      bool
	}
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil || e.State != "online" || e.Detail != "a\x1bb <c>" {
		t.Fatalf("%+v %v", e, err)
	}
	if at, err := time.Parse(time.RFC3339, e.At); err != nil || at.Location() != time.UTC {
		t.Fatalf("at %q %v", e.At, err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil || e.Event != "exec" || !e.Cut || len(lines[1]) > MaxEventLine {
		t.Fatalf("a long line is cut: %+v %v", e, err)
	}

	stdout.Reset()
	plain := newOutput(false, &stdout, &stderr)
	plain.event("state", map[string]any{"state": "online"})
	plain.say("hello")
	if stdout.String() != "hello\n" {
		t.Fatalf("without --events: %q", stdout.String())
	}
}

func TestCommandsComeOneWordALine(t *testing.T) {
	var got []string
	for c := range readCommands(strings.NewReader("pause\n\n  RESUME \r\nquit\n")) {
		got = append(got, c)
	}
	if strings.Join(got, ",") != "pause,resume,quit" {
		t.Fatalf("%v", got)
	}
}

func testRunner(t *testing.T) (*runner, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	o := newOutput(true, &stdout, &stderr)
	return &runner{o: o, dir: t.TempDir(), work: t.TempDir()}, &stdout, &stderr
}

func TestQuitEndsTheLinkAndReloadReconnects(t *testing.T) {
	r, stdout, _ := testRunner(t)
	cmds := make(chan string)
	links := make(chan *client.Exec, 4)
	r.link = func(ctx context.Context, ex *client.Exec) error {
		links <- ex
		<-ctx.Done()
		return nil
	}
	_ = os.WriteFile(filepath.Join(r.dir, "policy.json"), []byte(`{"shells":["bash"]}`), 0o600)
	done := make(chan error, 1)
	ex := client.NewExec(shell.Policy{}, nil)
	ex.OnEvent(r.o.event)
	go func() { done <- r.serve(context.Background(), ex, cmds) }()
	first := <-links
	cmds <- "pause"
	cmds <- "reload"
	second := <-links
	if second == first || len(second.Policy.Shells) != 1 || !second.Paused() {
		t.Fatalf("reload: %+v paused %v", second.Policy, second.Paused())
	}
	cmds <- "quit"
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("quit did not end the link")
	}
	if !strings.Contains(stdout.String(), `{"event":"paused"`) {
		t.Fatalf("events %s", stdout.String())
	}
}

func TestABrokenPolicyIsNotReloaded(t *testing.T) {
	r, _, stderr := testRunner(t)
	links := make(chan *client.Exec, 4)
	r.link = func(ctx context.Context, ex *client.Exec) error {
		links <- ex
		<-ctx.Done()
		return nil
	}
	_ = os.WriteFile(filepath.Join(r.dir, "policy.json"), []byte(`{`), 0o600)
	cmds := make(chan string)
	done := make(chan error, 1)
	go func() { done <- r.serve(context.Background(), client.NewExec(shell.Policy{}, nil), cmds) }()
	<-links
	cmds <- "reload"
	cmds <- "quit"
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 || !strings.Contains(stderr.String(), "policy.json") {
		t.Fatalf("reconnected with a broken policy: %s", stderr.String())
	}
}

func TestTheWorkingFolder(t *testing.T) {
	wd, _ := os.Getwd()
	if got, err := workDir(""); err != nil || got != wd {
		t.Fatalf("launch folder: %q %v", got, err)
	}
	dir := t.TempDir()
	if got, err := workDir(dir); err != nil || got != dir {
		t.Fatalf("--dir: %q %v", got, err)
	}
	for _, bad := range []string{"relative", `\\host\share`, filepath.Join(dir, "missing")} {
		if _, err := workDir(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestHelloKeepsWithinTheHandshakeLimit(t *testing.T) {
	h := device.Hello{Role: "machine", Dir: "/w", Projects: map[string]string{}}
	for i := range 100 {
		h.Projects[strconv.Itoa(i+1)] = "/" + strings.Repeat("p", 1000)
	}
	fit, notes := fitHello(h)
	b, _ := json.Marshal(fit)
	if len(b) > device.MaxHandshakeMessage-2048 || len(notes) == 0 || len(fit.Projects)+len(notes) != 100 {
		t.Fatalf("hello %d bytes, %d projects, %d notes", len(b), len(fit.Projects), len(notes))
	}
	if len(h.Projects) != 100 {
		t.Fatal("the policy's projects changed")
	}
	small := device.Hello{Projects: map[string]string{"1": "/a"}}
	if fit, notes := fitHello(small); len(fit.Projects) != 1 || notes != nil {
		t.Fatal("a small hello was cut")
	}
}

func TestAutostartRemembersTheFolders(t *testing.T) {
	args := autostartArgs(shares{screen: true, audio: true}, "", "/work", "/keys")
	want := "run --dir /work --screen --audio --home /keys"
	if strings.Join(args, " ") != want {
		t.Fatalf("%v", args)
	}
	if got := strings.Join(autostartArgs(shares{noSkills: true}, "http://p", "/w", ""), " "); got != "run --dir /w --no-skills --proxy http://p" {
		t.Fatalf("%v", got)
	}
}
