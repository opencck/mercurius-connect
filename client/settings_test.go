package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

func settingsFile(t *testing.T, base, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(base, ".mercurius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".mercurius", "settings.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// spec: brief/client-app.md#файл-настроек
func TestSettingsAreReadOnlyOfTheHomeAndTheKnownFolders(t *testing.T) {
	home, project, other := t.TempDir(), t.TempDir(), t.TempDir()
	settingsFile(t, home, `{"prefersReducedMotion":true}`)
	settingsFile(t, project, `{"promptSuggestionEnabled":false,"key":"secret"}`)
	settingsFile(t, other, `{"prefersReducedMotion":true}`)
	ex := NewExec(shell.Policy{Projects: map[string]string{"7": project}}, nil)
	ex.home = func() (string, error) { return home, nil }
	ask := func(dir string) (string, error) {
		raw, _ := json.Marshal(map[string]string{"dir": dir})
		got, err := ex.settingsRead(raw)
		b, _ := json.Marshal(got)
		return string(b), err
	}
	if got, err := ask(""); err != nil || got != `{"settings":{"prefersReducedMotion":true}}` {
		t.Fatalf("%s %v", got, err)
	}
	if got, err := ask(project); err != nil || got != `{"settings":{"promptSuggestionEnabled":false}}` {
		t.Fatalf("%s %v", got, err)
	}
	var rpc *protocol.RPCError
	if _, err := ask(other); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("another folder was read: %v", err)
	}
	ex.SetPaused(true)
	if _, err := ask(""); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("read while paused: %v", err)
	}
	if !slices.Contains(ex.Capabilities(), "settings") {
		t.Fatal("settings is not named")
	}
}
