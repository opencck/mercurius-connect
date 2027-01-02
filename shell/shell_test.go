package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// native is the shell every test machine has: CMD on Windows, bash elsewhere (CI runs Linux).
func native() string {
	if runtime.GOOS == "windows" {
		return "cmd"
	}
	return "bash"
}

func run(t *testing.T, r Request, p Policy) (Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return Run(ctx, r, p)
}

func TestACommandRunsAndReportsItsExit(t *testing.T) {
	res, err := run(t, Request{Shell: native(), Command: "echo hello", Timeout: 10, Output: 4096}, Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Exit == nil || *res.Exit != 0 || !strings.Contains(res.Stdout, "hello") || res.TimedOut {
		t.Fatalf("%+v", res)
	}
	res, err = run(t, Request{Shell: native(), Command: "exit 3", Timeout: 10, Output: 4096}, Policy{})
	if err != nil || res.Exit == nil || *res.Exit != 3 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTheTimeoutEndsTheCommand(t *testing.T) {
	cmd := "sleep 20"
	if runtime.GOOS == "windows" {
		cmd = "ping -n 20 127.0.0.1 >NUL"
	}
	start := time.Now()
	res, err := run(t, Request{Shell: native(), Command: cmd, Timeout: 1, Output: 4096}, Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || time.Since(start) > 15*time.Second {
		t.Fatalf("not stopped in time: %+v after %v", res, time.Since(start))
	}
}

func TestACancelEndsTheCommand(t *testing.T) {
	cmd := "sleep 20"
	if runtime.GOOS == "windows" {
		cmd = "ping -n 20 127.0.0.1 >NUL"
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := Run(ctx, Request{Shell: native(), Command: cmd, Timeout: 60, Output: 4096}, Policy{})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 15*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestTheOutputKeepsItsBeginningAndEnd(t *testing.T) {
	var w window
	w.limit = 10
	_, _ = w.Write([]byte("0123456789abcdefghij"))
	_, _ = w.Write([]byte("KLMNOPQRST"))
	if got := w.String(); got != "01234…PQRST" || !w.cut {
		t.Fatalf("%q %v", got, w.cut)
	}
	var small window
	small.limit = 100
	_, _ = small.Write([]byte("short"))
	if small.String() != "short" || small.cut {
		t.Fatalf("%q", small.String())
	}
}

func TestStdinAndEnvironmentReachTheCommand(t *testing.T) {
	cmd := "cat; echo $MC_TEST"
	if runtime.GOOS == "windows" {
		cmd = "findstr x & echo %MC_TEST%"
	}
	in := "x-in\n"
	res, err := run(t, Request{Shell: native(), Command: cmd, Stdin: &in, Env: map[string]string{"MC_TEST": "v42"}, Timeout: 10, Output: 4096}, Policy{})
	if err != nil || !strings.Contains(res.Stdout, "x-in") || !strings.Contains(res.Stdout, "v42") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTheLocalPolicyRefuses(t *testing.T) {
	var refused *Refused
	other := "powershell"
	if native() == "cmd" {
		other = "bash"
	}
	if _, err := run(t, Request{Shell: native(), Command: "echo x", Timeout: 10, Output: 4096}, Policy{Shells: []string{other}}); !errors.As(err, &refused) {
		t.Fatalf("a shell off by the policy ran: %v", err)
	}
	allowed := t.TempDir()
	outside := t.TempDir()
	if _, err := run(t, Request{Shell: native(), Command: "echo x", Cwd: &outside, Timeout: 10, Output: 4096}, Policy{Cwd: []string{allowed}}); !errors.As(err, &refused) {
		t.Fatalf("a folder off by the policy ran: %v", err)
	}
	inside := filepath.Join(allowed, "sub")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, Request{Shell: native(), Command: "echo x", Cwd: &inside, Timeout: 10, Output: 4096}, Policy{Cwd: []string{allowed}}); err != nil {
		t.Fatalf("a folder inside was refused: %v", err)
	}
}

// spec: Б17 — names that make a read run code are refused whatever the policy says.
func TestLoaderAndStartupVariablesAreRefused(t *testing.T) {
	for _, name := range []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "ENV", "PATH", "Path", "PATHEXT", "COMSPEC", "PSModulePath", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "1BAD", "A=B"} {
		var refused *Refused
		if _, err := run(t, Request{Shell: native(), Command: "echo x", Env: map[string]string{name: "x"}, Timeout: 10, Output: 4096}, Policy{}); !errors.As(err, &refused) {
			t.Errorf("%s was let through: %v", name, err)
		}
	}
}

func TestBadRequestsAreRefusedBeforeRunning(t *testing.T) {
	long := strings.Repeat("x", MaxCommandOf(native())+1)
	for _, r := range []Request{
		{Shell: "zsh", Command: "echo", Timeout: 10, Output: 4096},
		{Shell: native(), Command: "", Timeout: 10, Output: 4096},
		{Shell: native(), Command: long, Timeout: 10, Output: 4096},
		{Shell: native(), Command: "echo", Timeout: 0, Output: 4096},
		{Shell: native(), Command: "echo", Timeout: 601, Output: 4096},
		{Shell: native(), Command: "echo", Timeout: 10, Output: 10},
	} {
		var refused *Refused
		if _, err := run(t, r, Policy{}); !errors.As(err, &refused) {
			t.Errorf("%+v ran: %v", r.Shell, err)
		}
	}
}

func TestMaskHidesSecretsInTheLog(t *testing.T) {
	got := Mask(`curl -H "Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123456789" --password=hunter2 x`)
	if strings.Contains(got, "abcdefghijklmnopqrstuvwxyz0123456789") || strings.Contains(got, "hunter2") {
		t.Fatalf("%s", got)
	}
}

func TestPowerShellGetsTheCommandUnchanged(t *testing.T) {
	if _, err := program("powershell"); err != nil {
		t.Skip("no PowerShell here")
	}
	res, err := run(t, Request{Shell: "powershell", Command: `Write-Output "a ""quoted"" 'mix' $((1+2))"`, Timeout: 30, Output: 4096}, Policy{})
	if err != nil || !strings.Contains(res.Stdout, `a "quoted" 'mix' 3`) {
		t.Fatalf("%+v %v", res, err)
	}
}

// A folder on another machine is refused by its spelling, before any file system call reaches it (Б2 of the review).
func TestARemoteFolderIsRefusedBeforeItIsTouched(t *testing.T) {
	for _, dir := range []string{`\evil\share`, `//evil/share`, `\?\C:\Work`, `\.\pipe\x`} {
		d := dir
		var refused *Refused
		if _, err := run(t, Request{Shell: native(), Command: "echo x", Cwd: &d, Timeout: 10, Output: 4096}, Policy{}); !errors.As(err, &refused) {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

func TestMoreLoadersAreRefused(t *testing.T) {
	for _, name := range []string{"COR_ENABLE_PROFILING", "COR_PROFILER", "COR_PROFILER_PATH", "CORECLR_PROFILER", "COMPlus_x", "DOTNET_STARTUP_HOOKS", "PSExecutionPolicyPreference"} {
		var refused *Refused
		if _, err := run(t, Request{Shell: native(), Command: "echo x", Env: map[string]string{name: "x"}, Timeout: 10, Output: 4096}, Policy{}); !errors.As(err, &refused) {
			t.Errorf("%s was let through: %v", name, err)
		}
	}
}

func TestMaskCoversPowerShellAndNetUse(t *testing.T) {
	for _, s := range []string{
		`ConvertTo-SecureString 'hunter2' -AsPlainText -Force`,
		`New-Object PSCredential u, (ConvertTo-SecureString -String hunter2 -AsPlainText -Force) -Password hunter2`,
		`net use \h\s hunter2 /user:u`,
	} {
		if strings.Contains(Mask(s), "hunter2") {
			t.Errorf("%s → %s", s, Mask(s))
		}
	}
}

func TestEachShellHasItsLimitInBytes(t *testing.T) {
	bash := 16000
	if runtime.GOOS == "windows" {
		bash = 8000
	}
	for shell, limit := range map[string]int{"cmd": 8000, "powershell": 12000, "bash": bash} {
		ask := func(text string) error {
			return check(Request{Shell: shell, Command: text, Timeout: 10, Output: 4096}, Policy{})
		}
		if err := ask(strings.Repeat("x", limit)); err != nil {
			t.Errorf("%s: a command of the limit: %v", shell, err)
		}
		if err := ask(strings.Repeat("x", limit+1)); err == nil || !strings.Contains(err.Error(), strconv.Itoa(limit)) {
			t.Errorf("%s: a byte more: %v", shell, err)
		}
		if err := ask(strings.Repeat("я", limit/2+1)); err == nil {
			t.Errorf("%s: characters were counted, not bytes", shell)
		}
	}
}

func TestATildeFolderIsRefused(t *testing.T) {
	cwd := "~/x"
	if err := check(Request{Shell: native(), Command: "echo", Cwd: &cwd, Timeout: 10, Output: 4096}, Policy{}); err == nil {
		t.Fatal("a folder from ~ was taken")
	}
}
