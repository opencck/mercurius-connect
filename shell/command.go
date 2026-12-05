package shell

import (
	"encoding/base64"
	"os/exec"
	"runtime"
	"unicode/utf16"
)

// program is the executable of a shell on this machine: bash (else sh), PowerShell (Windows PowerShell on Windows,
// pwsh elsewhere), CMD only on Windows.
func program(s string) (string, error) {
	switch s {
	case "bash":
		if p, err := exec.LookPath("bash"); err == nil {
			return p, nil
		}
		return exec.LookPath("sh")
	case "powershell":
		if runtime.GOOS == "windows" {
			return exec.LookPath("powershell.exe")
		}
		return exec.LookPath("pwsh")
	case "cmd":
		if runtime.GOOS != "windows" {
			return "", exec.ErrNotFound
		}
		return systemCmd()
	}
	return "", exec.ErrNotFound
}

// command builds the process of a shell for one command. PowerShell gets the command encoded, so no quoting of the
// outer command line changes it; CMD gets it as its own command line (see cmdLine).
func command(s, text string) (*exec.Cmd, error) {
	path, err := program(s)
	if err != nil {
		return nil, &NoShell{s}
	}
	switch s {
	case "powershell":
		return exec.Command(path, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encoded(utf8Prefix+text)), nil
	case "cmd":
		c := exec.Command(path)
		cmdLine(c, path, text)
		return c, nil
	default:
		return exec.Command(path, "-c", text), nil
	}
}

// encoded is the command as PowerShell's -EncodedCommand takes it: UTF-16LE in base64.
func encoded(text string) string {
	units := utf16.Encode([]rune(text))
	b := make([]byte, 0, len(units)*2)
	for _, u := range units {
		b = append(b, byte(u), byte(u>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}
