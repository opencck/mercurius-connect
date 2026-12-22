package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func settingsIn(t *testing.T, text string) string {
	t.Helper()
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, ".mercurius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".mercurius", "settings.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return base
}

func TestSettingsNameOnlyTheKnownKeys(t *testing.T) {
	base := settingsIn(t, `{"spinnerVerbs":{"mode":"append","verbs":["Brewing",7,""]},"prefersReducedMotion":true,"promptSuggestionEnabled":"yes","token":"secret-value"}`)
	got, err := ReadSettings(base)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if string(b) != `{"spinnerVerbs":{"mode":"append","verbs":["Brewing"]},"prefersReducedMotion":true}` {
		t.Fatalf("%s", b)
	}
}

func TestSettingsMissingBrokenAndTooBig(t *testing.T) {
	if got, err := ReadSettings(t.TempDir()); got != nil || err != nil {
		t.Fatalf("%v %v", got, err)
	}
	for _, text := range []string{`{broken`, `[]`, `{"a":"` + strings.Repeat("x", settingsFileMax) + `"}`} {
		if got, err := ReadSettings(settingsIn(t, text)); got != nil || err == nil {
			t.Fatalf("read %d bytes: %v", len(text), got)
		}
	}
}

func TestSettingsBehindALinkAreNotRead(t *testing.T) {
	other := settingsIn(t, `{"prefersReducedMotion":true}`)
	base := t.TempDir()
	if err := os.Symlink(filepath.Join(other, ".mercurius"), filepath.Join(base, ".mercurius")); err != nil {
		t.Skip("no links here")
	}
	if got, _ := ReadSettings(base); got != nil {
		t.Fatal("read through a link")
	}
}
