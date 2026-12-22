//go:build windows

package screen

import (
	"image"
	"sync"
	"syscall"
	"unsafe"
)

var (
	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfo      = user32.NewProc("GetMonitorInfoW")
)

type winRect struct{ left, top, right, bottom int32 }

type monitorInfo struct {
	size          uint32
	monitor, work winRect
	flags         uint32
}

// the system calls one callback for every enumeration: a new one each time would never be freed
var (
	monitorsMu   sync.Mutex
	monitorsSeen []Monitor
	monitorsProc = sync.OnceValue(func() uintptr {
		return syscall.NewCallback(func(h, dc, rect, data uintptr) uintptr {
			info := monitorInfo{}
			info.size = uint32(unsafe.Sizeof(info))
			if ok, _, _ := pGetMonitorInfo.Call(h, uintptr(unsafe.Pointer(&info))); ok != 0 {
				m := info.monitor
				monitorsSeen = append(monitorsSeen, Monitor{Rect: image.Rect(int(m.left), int(m.top), int(m.right), int(m.bottom)), Primary: info.flags&1 != 0})
			}
			return 1
		})
	})
)

// Monitors are the screens of this machine as the system lists them now: one may be plugged in or out at any time.
func (windows) Monitors() []Monitor {
	monitorsMu.Lock()
	defer monitorsMu.Unlock()
	monitorsSeen = nil
	pEnumDisplayMonitors.Call(0, 0, monitorsProc(), 0)
	return monitorsSeen
}
