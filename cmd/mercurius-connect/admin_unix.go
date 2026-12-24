//go:build !windows

package main

import (
	"errors"
	"os"
)

// isAdmin — the client runs as root.
func isAdmin() bool { return os.Geteuid() == 0 }

// runAsAdmin: outside Windows the person starts the client with sudo.
func runAsAdmin(string, []string, string) error {
	return errors.New("this system gives them only at the start")
}
