package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/device"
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
