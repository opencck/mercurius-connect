package autostart

import (
	"strings"
	"testing"
)

func TestTheUnitQuotesEveryWord(t *testing.T) {
	u := Unit("/home/u/my apps/mercurius-connect", []string{"run", "--screen", "--proxy", "http://u:p%40$x@proxy:3128"}, false)
	if !strings.Contains(u, `ExecStart="/home/u/my apps/mercurius-connect" "run" "--screen" "--proxy" "http://u:p%%40$$x@proxy:3128"`) {
		t.Fatalf("unit:\n%s", u)
	}
	if !strings.Contains(u, "WantedBy=default.target") {
		t.Fatal("not installed for the user's session")
	}
	if s := Unit("/bin/mercurius-connect", []string{"run", "--screen"}, true); !strings.Contains(s, "WantedBy=graphical-session.target") || !strings.Contains(s, "PartOf=graphical-session.target") {
		t.Fatalf("the screen needs the graphical session:\n%s", s)
	}
}

func TestThePlistArgumentsAreReadBack(t *testing.T) {
	p := Plist("/bin/mercurius-connect", []string{"run", "--screen", "--proxy", "http://a&b"}, "/tmp/log")
	if got := strings.Join(plistArgs(p), " "); got != "/bin/mercurius-connect run --screen --proxy http://a&b" {
		t.Fatalf("%q", got)
	}
}

func TestThePlistEscapesItsArguments(t *testing.T) {
	p := Plist("/Users/u/bin/mercurius-connect", []string{"run", "--proxy", "http://a&b"}, "/Users/u/Library/Logs/mercurius-connect.log")
	if !strings.Contains(p, "<string>http://a&amp;b</string>") || !strings.Contains(p, "<key>RunAtLoad</key>") {
		t.Fatalf("plist:\n%s", p)
	}
}

func TestTheWindowsCommandIsQuoted(t *testing.T) {
	got := WindowsCommand(`C:\Program Files\mercurius-connect.exe`, []string{"run", "--screen"})
	if got != `"C:\Program Files\mercurius-connect.exe" "run" "--screen"` {
		t.Fatalf("%s", got)
	}
	if got := windowsQuote(`C:\dir\`); got != `"C:\dir\\"` {
		t.Fatalf("a backslash at the end: %s", got)
	}
	if got := windowsQuote(`a\"b`); got != `"a\\\"b"` {
		t.Fatalf("a backslash before a quote: %s", got)
	}
}

func TestEnableAndDisableRunTheSystemCommands(t *testing.T) {
	var calls []string
	old := run
	run = func(name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	t.Cleanup(func() { run = old })
	dir := t.TempDir()
	oldHome := home
	home = func() (string, error) { return dir, nil }
	t.Cleanup(func() { home = oldHome })
	t.Setenv("XDG_CONFIG_HOME", "")

	if _, err := Enable("/bin/mercurius-connect", []string{"run"}); err != nil && !strings.Contains(err.Error(), "not supported") {
		t.Fatal(err)
	}
	if len(calls) == 0 {
		t.Skip("autostart is not supported on this system")
	}
	if err := Disable(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{"enable", "--now"} {
		if !strings.Contains(joined, want) && !strings.Contains(joined, "reg add") && !strings.Contains(joined, "launchctl load") {
			t.Fatalf("calls:\n%s", joined)
		}
	}
}
