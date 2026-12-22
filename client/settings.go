package client

import (
	"encoding/json"
	"os"

	"github.com/opencck/mercurius-connect/files"
)

// settingsRead answers the known keys of .mercurius/settings.json: of the home folder of the person without a folder
// named, else of the working folder or of a folder of a project; any other folder is refused.
//
// spec: brief/client-app.md#файл-настроек
func (e *Exec) settingsRead(params json.RawMessage) (any, error) {
	var p struct {
		Dir string `json:"dir"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := e.held("settings"); err != nil {
		return nil, err
	}
	base := p.Dir
	if base == "" {
		home := e.home
		if home == nil {
			home = os.UserHomeDir
		}
		dir, err := home()
		if err != nil {
			return nil, e.refuse("settings", "the home folder is not known")
		}
		base = dir
	} else if !e.knownFolder(base) {
		return nil, e.refuse("settings", "not the working folder or a folder of a project")
	}
	got, err := files.ReadSettings(base)
	if err != nil {
		e.tell(Event{Done: true, Line: "settings of " + visible(base) + " not read: " + err.Error()})
		return nil, e.refuse("settings", "the settings.json of the folder is not read: "+err.Error())
	}
	if got != nil {
		e.tell(Event{Done: true, Line: "settings of " + visible(base) + " read"})
	}
	return map[string]any{"settings": got}, nil
}

// knownFolder tells whether a folder is the working folder or a folder of a project.
func (e *Exec) knownFolder(dir string) bool {
	for _, f := range e.skillFolders() {
		if sameFolder(f, dir) {
			return true
		}
	}
	return false
}
