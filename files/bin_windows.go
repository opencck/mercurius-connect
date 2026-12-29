package files

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	foDelete = 3
	// no questions but the one that a file would be destroyed instead of going to the bin; no windows, no errors
	binFlags = 0x0004 | 0x0010 | 0x0040 | 0x0400 | 0x4000
	// the bin has a size of its own that nobody tells: more than this is not given to it
	binMax     = 512 << 20
	driveFixed = 3
)

type fileOp struct {
	hwnd    uintptr
	fn      uint32
	from    *uint16
	to      *uint16
	flags   uint16
	aborted int32
	maps    uintptr
	title   *uint16
}

// bin gives a path to the recycle bin of Windows. Only a disk of the machine has one.
func bin(at string) string {
	drive, err := syscall.UTF16PtrFromString(filepath.VolumeName(at) + `\`)
	if err != nil {
		return Failed
	}
	kind, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(drive)))
	if kind != driveFixed || weight(at) > binMax || len(at) > 259 {
		return Unkept
	}
	from, err := syscall.UTF16FromString(at)
	if err != nil {
		return Failed
	}
	from = append(from, 0)
	op := fileOp{fn: foDelete, from: &from[0], flags: binFlags}
	code, _, _ := syscall.NewLazyDLL("shell32.dll").NewProc("SHFileOperationW").Call(uintptr(unsafe.Pointer(&op)))
	if _, err := os.Lstat(at); err == nil {
		if op.aborted != 0 {
			return Unkept
		}
		return Denied
	}
	if code != 0 {
		return Failed
	}
	return Done
}

func weight(at string) int64 {
	var sum int64
	_ = filepath.WalkDir(at, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if st, err := d.Info(); err == nil {
			sum += st.Size()
		}
		if sum > binMax {
			return filepath.SkipAll
		}
		return nil
	})
	return sum
}
