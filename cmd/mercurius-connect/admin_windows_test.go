//go:build windows

package main

import (
	"slices"
	"syscall"
	"testing"
	"unsafe"
)

// The program with the rights reads back exactly the arguments given, whatever is in the names of folders.
func TestTheCommandLineIsReadBack(t *testing.T) {
	args := []string{"join", `C:\my work\`, `a"b`, `x\\"y`, "", "--code", "A B", `& calc`}
	line, _ := syscall.UTF16PtrFromString("x.exe " + commandLine(args))
	var n int32
	argv, err := syscall.CommandLineToArgv(line, &n)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range argv[1:n] {
		got = append(got, syscall.UTF16ToString((*[8192]uint16)(unsafe.Pointer(p))[:]))
	}
	if !slices.Equal(got, args) {
		t.Fatalf("%q", got)
	}
}
