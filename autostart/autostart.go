// Package autostart starts the client when the user logs in, only after the user turns it on by a local command: a
// systemd user service on Linux, a launchd agent on macOS, the Run key of the user on Windows. The server cannot turn
// it on; it is off by default.
//
// spec: brief/connections.md#автозапуск-обновление-и-подпись
package autostart

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Name of the service, the agent and the Run value.
const Name = "mercurius-connect"

// run executes a system command; tests replace it.
var run = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// home of the user; tests replace it.
var home = os.UserHomeDir

// Enable starts `exe args...` at each login of this user, and now.
func Enable(exe string, args []string) (string, error) {
	switch runtime.GOOS {
	case "linux":
		path, err := unitPath()
		if err != nil {
			return "", err
		}
		if err := write(path, Unit(exe, args, slices.Contains(args, "--screen"))); err != nil {
			return "", err
		}
		if out, err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return "", fmt.Errorf("systemctl: %s", out)
		}
		if out, err := run("systemctl", "--user", "enable", "--now", Name+".service"); err != nil {
			return "", fmt.Errorf("systemctl: %s", out)
		}
		return path, nil
	case "darwin":
		path, err := plistPath()
		if err != nil {
			return "", err
		}
		h, _ := home()
		if err := write(path, Plist(exe, args, filepath.Join(h, "Library", "Logs", Name+".log"))); err != nil {
			return "", err
		}
		if out, err := run("launchctl", "load", "-w", path); err != nil {
			return "", fmt.Errorf("launchctl: %s", out)
		}
		return path, nil
	case "windows":
		if out, err := run("reg", "add", runKey, "/v", Name, "/t", "REG_SZ", "/d", WindowsCommand(exe, args), "/f"); err != nil {
			return "", fmt.Errorf("reg: %s", out)
		}
		return runKey + `\` + Name, nil
	}
	return "", errors.New("autostart is not supported on " + runtime.GOOS)
}

// Disable stops starting at login (and stops the running service on Linux and macOS).
func Disable() error {
	switch runtime.GOOS {
	case "linux":
		path, err := unitPath()
		if err != nil {
			return err
		}
		_, _ = run("systemctl", "--user", "disable", "--now", Name+".service")
		_ = os.Remove(path)
		_, _ = run("systemctl", "--user", "daemon-reload")
		return nil
	case "darwin":
		path, err := plistPath()
		if err != nil {
			return err
		}
		_, _ = run("launchctl", "unload", "-w", path)
		return removeIfThere(path)
	case "windows":
		// the messages of reg.exe are in the language of the system: ask first whether the value is there
		if _, err := run("reg", "query", runKey, "/v", Name); err != nil {
			return nil
		}
		if out, err := run("reg", "delete", runKey, "/v", Name, "/f"); err != nil {
			return fmt.Errorf("reg: %s", out)
		}
		return nil
	}
	return errors.New("autostart is not supported on " + runtime.GOOS)
}

// Status says whether the client starts at login and with what command.
func Status() (bool, string) {
	switch runtime.GOOS {
	case "linux":
		path, err := unitPath()
		if err != nil {
			return false, ""
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return false, ""
		}
		if out, err := run("systemctl", "--user", "is-enabled", Name+".service"); err != nil || strings.TrimSpace(out) != "enabled" {
			return false, ""
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "ExecStart=") {
				return true, strings.TrimPrefix(line, "ExecStart=")
			}
		}
		return true, ""
	case "darwin":
		path, err := plistPath()
		if err != nil {
			return false, ""
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return false, ""
		}
		return true, strings.Join(plistArgs(string(b)), " ")
	case "windows":
		out, err := run("reg", "query", runKey, "/v", Name)
		if err != nil {
			return false, ""
		}
		if i := strings.Index(out, "REG_SZ"); i >= 0 {
			return true, strings.TrimSpace(out[i+len("REG_SZ"):])
		}
		return true, ""
	}
	return false, ""
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func unitPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		h, err := home()
		if err != nil {
			return "", err
		}
		base = filepath.Join(h, ".config")
	}
	return filepath.Join(base, "systemd", "user", Name+".service"), nil
}

func plistPath() (string, error) {
	h, err := home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", "com.github.opencck."+Name+".plist"), nil
}

func write(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// plistArgs reads ProgramArguments back from a plist this package wrote.
func plistArgs(plist string) []string {
	start := strings.Index(plist, "<key>ProgramArguments</key>")
	if start < 0 {
		return nil
	}
	rest := plist[start:]
	end := strings.Index(rest, "</array>")
	if end < 0 {
		return nil
	}
	var out []string
	for _, part := range strings.Split(rest[:end], "<string>")[1:] {
		if i := strings.Index(part, "</string>"); i >= 0 {
			out = append(out, strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&").Replace(part[:i]))
		}
	}
	return out
}

// Unit is the systemd user service: each word quoted, % and $ doubled, as systemd reads ExecStart. With the screen it
// starts with the graphical session, which gives it the display.
func Unit(exe string, args []string, screen bool) string {
	words := make([]string, 0, len(args)+1)
	for _, w := range append([]string{exe}, args...) {
		w = strings.ReplaceAll(w, `\`, `\\`)
		w = strings.ReplaceAll(w, `"`, `\"`)
		w = strings.ReplaceAll(w, "%", "%%")
		w = strings.ReplaceAll(w, "$", "$$")
		words = append(words, `"`+w+`"`)
	}
	after, wanted := "network-online.target", "default.target"
	if screen {
		after, wanted = "network-online.target graphical-session.target", "graphical-session.target"
	}
	part := ""
	if screen {
		part = "PartOf=graphical-session.target\n"
	}
	return "[Unit]\nDescription=mercurius-connect: this machine for the agent (turned on by the user)\n" +
		"Wants=network-online.target\nAfter=" + after + "\n" + part + "\n" +
		"[Service]\nExecStart=" + strings.Join(words, " ") + "\nRestart=on-failure\nRestartSec=15\n\n" +
		"[Install]\nWantedBy=" + wanted + "\n"
}

// Plist is the launchd agent of the user.
func Plist(exe string, args []string, log string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n\t<key>Label</key>\n\t<string>com.github.opencck." + Name + "</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, w := range append([]string{exe}, args...) {
		b.WriteString("\t\t<string>" + xmlEscape(w) + "</string>\n")
	}
	b.WriteString("\t</array>\n\t<key>RunAtLoad</key>\n\t<true/>\n\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	b.WriteString("\t<key>StandardOutPath</key>\n\t<string>" + xmlEscape(log) + "</string>\n\t<key>StandardErrorPath</key>\n\t<string>" + xmlEscape(log) + "</string>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;").Replace(s)
}

// WindowsCommand is the command line of the Run value, each word quoted by the rules CommandLineToArgvW reads:
// backslashes before a quote or at the end are doubled.
func WindowsCommand(exe string, args []string) string {
	words := make([]string, 0, len(args)+1)
	for _, w := range append([]string{exe}, args...) {
		words = append(words, windowsQuote(w))
	}
	return strings.Join(words, " ")
}

func windowsQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes*2+1))
			slashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
			slashes = 0
		}
		if c != '\\' {
			b.WriteByte(c)
		}
	}
	b.WriteString(strings.Repeat(`\`, slashes*2))
	b.WriteByte('"')
	return b.String()
}
