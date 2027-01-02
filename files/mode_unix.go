//go:build !windows

package files

import (
	"os"
	"syscall"
)

// umask of the person, read once before anything runs beside: reading it is setting it.
var umask = func() os.FileMode {
	old := syscall.Umask(0)
	syscall.Umask(old)
	return os.FileMode(old) & os.ModePerm
}()
