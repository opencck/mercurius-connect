//go:build windows

package audio

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

// systemDLL is the full path of a library of the system folder: a library Windows does not keep in its own list would
// be looked for beside the program first, and the client may run with the rights of an administrator from a folder
// other programs write to.
func systemDLL(name string) string {
	buf := make([]uint16, syscall.MAX_PATH)
	n, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemDirectoryW").Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || int(n) >= len(buf) {
		return name
	}
	return filepath.Join(syscall.UTF16ToString(buf[:n]), name)
}
