package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/client"
)

// spec: brief/connections.md#причина-потери-связи
func TestTheJournalTellsLossReturnAndAttemptsOnce(t *testing.T) {
	l := &linkLog{path: filepath.Join(t.TempDir(), "link.log"), max: linkLogMax}
	l.write(client.LinkEvent{Kind: "lost", Reason: "network", Detail: "read tcp 10.0.0.1:\n443", Age: 90 * time.Second, Close: true})
	for i := 1; i < 4; i++ {
		l.write(client.LinkEvent{Kind: "attempt", Reason: "network", Detail: "dial", Attempt: i})
	}
	l.write(client.LinkEvent{Kind: "back", Gap: 12 * time.Second, Attempt: 4})
	l.write(client.LinkEvent{Kind: "sleep", Gap: time.Hour})
	l.write(client.LinkEvent{Kind: "slow", Pong: 4 * time.Second})
	b, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"lost: network after 1m30s (watched closely)", "attempt failed: network", "back after 12s, attempt 4", "the clock jumped by 1h0m0s", "a late answer to a ping: 4s"}
	if len(lines) != len(want) {
		t.Fatalf("%q", lines)
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("%q has no %q", lines[i], w)
		}
	}
}

func TestTheJournalIsCutAtItsLimit(t *testing.T) {
	l := &linkLog{path: filepath.Join(t.TempDir(), "link.log"), max: 400}
	for i := 0; i < 50; i++ {
		l.write(client.LinkEvent{Kind: "back", Gap: time.Second, Attempt: i})
	}
	for _, name := range []string{l.path, l.path + ".1"} {
		st, err := os.Stat(name)
		if err != nil || st.Size() > 500 {
			t.Errorf("%s: %v %v", name, st, err)
		}
	}
	b, _ := os.ReadFile(l.path)
	if !strings.Contains(string(b), "attempt 49") {
		t.Errorf("the last line is not in the live file: %q", b)
	}
}
