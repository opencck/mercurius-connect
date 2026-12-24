//go:build windows

package main

import (
	"errors"
	"strings"
	"syscall"
	"unsafe"
)

// errorCancelled is what Windows answers when the person says no in its window of rights.
const errorCancelled = syscall.Errno(1223)

// isAdmin — this process has the rights of an administrator now (an administrator's program without them has not).
func isAdmin() bool {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	var elevated, n uint32
	err = syscall.GetTokenInformation(token, syscall.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), uint32(unsafe.Sizeof(elevated)), &n)
	return err == nil && elevated != 0
}

// commandLine joins the arguments the way Windows programs take them apart.
func commandLine(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = syscall.EscapeArg(a)
	}
	return strings.Join(quoted, " ")
}

// runAsAdmin starts exe through the window of rights of Windows; it is the person who says yes there.
func runAsAdmin(exe string, args []string, dir string) error {
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	line, err := syscall.UTF16PtrFromString(commandLine(args))
	if err != nil {
		return err
	}
	folder, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	const showNormal = 1
	r, _, last := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(line)), uintptr(unsafe.Pointer(folder)), showNormal)
	if r > 32 {
		return nil
	}
	if errors.Is(last, errorCancelled) {
		return errors.New("the window of Windows was answered with no")
	}
	return last
}
