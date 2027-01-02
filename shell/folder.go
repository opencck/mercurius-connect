package shell

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// folderVar names to the shell of a command the file it writes the folder it ended in into.
const folderVar = "MERCURIUS_FOLDER"

// What is put before the command so that its shell says where it ended: a trap of the exit, not a tail. A tail would change
// the code of the command and is lost after an exit; the output stays the command's own, so nothing printed there can name
// a folder. CMD has no such trap, and a tail there changes the code: its folder is not told.
//
// spec: brief/connections.md#текущий-каталог-оболочки
// ref: references/hermes-agent/tools/environments/base_session_env.py@e96221fa:L163-L210 (_wrap_command_script) — a marker
//
//	printed into the output after the command
const (
	bashFolder = `trap '{ pwd -W||pwd -P;} 2>/dev/null >"$` + folderVar + `"' EXIT;`
	psFolder   = `$null=Register-EngineEvent PowerShell.Exiting -Action{[IO.File]::WriteAllText($env:` + folderVar + `,$PWD.ProviderPath)};`
)

func folderPrefix(shell string) string {
	switch shell {
	case "bash":
		return bashFolder
	case "powershell":
		return psFolder
	}
	return ""
}

// report is the file of one command; "" — none: the command runs without it.
func report(r Request) string {
	if !r.Folder || folderPrefix(r.Shell) == "" {
		return ""
	}
	f, err := os.CreateTemp("", "mercurius-folder-*")
	if err != nil {
		return ""
	}
	_ = f.Close()
	return f.Name()
}

// told reads the report: the folder a next command may start in, or that it may not start where this one ended. What the
// shell wrote is judged as the folder of a request is: there, no other machine, inside what the policy allows.
func told(file, started string, p Policy) (string, bool) {
	b, err := os.ReadFile(file)
	if err != nil || len(b) == 0 {
		return "", false
	}
	text := strings.TrimRight(string(b), "\r\n")
	if len(text) > MaxCwd || !utf8.ValidString(text) || !filepath.IsAbs(filepath.FromSlash(text)) {
		return "", true
	}
	dir := filepath.FromSlash(text)
	real, err := p.folder(&dir)
	if err != nil {
		return "", true
	}
	if real == started {
		return started, false
	}
	return real, false
}
