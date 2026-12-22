package files

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// Limits of a settings file: the file, the words it names and the bytes of one word.
const (
	settingsFileMax  = 64 << 10
	settingsVerbs    = 200
	settingsVerbSize = 160
)

// Settings are the keys of .mercurius/settings.json the server may know. The text of the file never leaves the
// machine: a key that is not here is not named, and a value of another kind is left out.
//
// spec: brief/client-app.md#файл-настроек
type Settings struct {
	SpinnerVerbs            *SpinnerVerbs `json:"spinnerVerbs,omitempty"`
	PrefersReducedMotion    *bool         `json:"prefersReducedMotion,omitempty"`
	PromptSuggestionEnabled *bool         `json:"promptSuggestionEnabled,omitempty"`
}

// SpinnerVerbs are the words shown while a turn goes on.
type SpinnerVerbs struct {
	Mode  string   `json:"mode"`
	Verbs []string `json:"verbs"`
}

// ReadSettings reads <base>/.mercurius/settings.json: a plain file in a plain folder, no link on the way below base,
// at most settingsFileMax. Nil — there is no such file.
func ReadSettings(base string) (*Settings, error) {
	dir, ok := plainDir(base, ".mercurius")
	if !ok {
		return nil, nil
	}
	path := filepath.Join(dir, "settings.json")
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, refused("settings.json is not a plain file")
	}
	if st.Size() > settingsFileMax {
		return nil, refused("settings.json is too big")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, settingsFileMax+1))
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if len(b) > settingsFileMax || json.Unmarshal(b, &doc) != nil {
		return nil, refused("settings.json is not a JSON object")
	}
	return &Settings{
		SpinnerVerbs:            verbs(doc["spinnerVerbs"]),
		PrefersReducedMotion:    flag(doc["prefersReducedMotion"]),
		PromptSuggestionEnabled: flag(doc["promptSuggestionEnabled"]),
	}, nil
}

func flag(raw json.RawMessage) *bool {
	var v *bool
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

func verbs(raw json.RawMessage) *SpinnerVerbs {
	var v struct {
		Mode  string            `json:"mode"`
		Verbs []json.RawMessage `json:"verbs"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || (v.Mode != "append" && v.Mode != "replace") {
		return nil
	}
	out := &SpinnerVerbs{Mode: v.Mode, Verbs: []string{}}
	for _, r := range v.Verbs {
		var word string
		if json.Unmarshal(r, &word) != nil || word == "" || len(word) > settingsVerbSize || !utf8.ValidString(word) {
			continue
		}
		if len(out.Verbs) == settingsVerbs {
			break
		}
		out.Verbs = append(out.Verbs, word)
	}
	return out
}
