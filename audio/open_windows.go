//go:build windows

package audio

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// The microphone of Windows through waveIn of winmm by syscall: no cgo. One buffer of the whole recording, polled
// until the system marks it done.

var (
	winmm = syscall.NewLazyDLL(systemDLL("winmm.dll"))

	pWaveInGetNumDevs      = winmm.NewProc("waveInGetNumDevs")
	pWaveInOpen            = winmm.NewProc("waveInOpen")
	pWaveInPrepareHeader   = winmm.NewProc("waveInPrepareHeader")
	pWaveInAddBuffer       = winmm.NewProc("waveInAddBuffer")
	pWaveInStart           = winmm.NewProc("waveInStart")
	pWaveInReset           = winmm.NewProc("waveInReset")
	pWaveInUnprepareHeader = winmm.NewProc("waveInUnprepareHeader")
	pWaveInClose           = winmm.NewProc("waveInClose")
)

const (
	waveMapper = 0xFFFFFFFF
	whdrDone   = 0x00000001
)

type waveFormat struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	size           uint16
}

type waveHeader struct {
	data          uintptr
	bufferLength  uint32
	bytesRecorded uint32
	user          uintptr
	flags         uint32
	loops         uint32
	next          uintptr
	reserved      uintptr
}

type waveIn struct{}

// Open is waveIn when the system has at least one input device.
func Open() (Recorder, error) {
	if err := pWaveInGetNumDevs.Find(); err != nil {
		return nil, ErrUnavailable
	}
	if n, _, _ := pWaveInGetNumDevs.Call(); n == 0 {
		return nil, ErrUnavailable
	}
	return waveIn{}, nil
}

func (waveIn) Name() string { return "waveIn" }

func mm(what string, r uintptr) error {
	if r != 0 {
		return fmt.Errorf("%s: MMRESULT %d", what, r)
	}
	return nil
}

func (waveIn) Record(ctx context.Context, seconds int) ([]byte, error) {
	n, err := Bytes(seconds)
	if err != nil {
		return nil, err
	}
	wf := &waveFormat{formatTag: 1, channels: 1, samplesPerSec: SampleRate, avgBytesPerSec: BytesPerSecond, blockAlign: 2, bitsPerSample: 16}
	var h uintptr
	r, _, _ := pWaveInOpen.Call(uintptr(unsafe.Pointer(&h)), waveMapper, uintptr(unsafe.Pointer(wf)), 0, 0, 0)
	if err := mm("waveInOpen", r); err != nil {
		return nil, err
	}
	defer pWaveInClose.Call(h)
	buf := make([]byte, n)
	hdr := &waveHeader{data: uintptr(unsafe.Pointer(&buf[0])), bufferLength: uint32(n)}
	size := unsafe.Sizeof(*hdr)
	if r, _, _ := pWaveInPrepareHeader.Call(h, uintptr(unsafe.Pointer(hdr)), size); r != 0 {
		return nil, mm("waveInPrepareHeader", r)
	}
	defer func() {
		pWaveInReset.Call(h)
		pWaveInUnprepareHeader.Call(h, uintptr(unsafe.Pointer(hdr)), size)
		runtime.KeepAlive(buf)
		runtime.KeepAlive(hdr)
	}()
	if r, _, _ := pWaveInAddBuffer.Call(h, uintptr(unsafe.Pointer(hdr)), size); r != 0 {
		return nil, mm("waveInAddBuffer", r)
	}
	if r, _, _ := pWaveInStart.Call(h); r != 0 {
		return nil, mm("waveInStart", r)
	}
	deadline := time.After(time.Duration(seconds+5) * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for atomic.LoadUint32(&hdr.flags)&whdrDone == 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, fmt.Errorf("the microphone gave no recording in time")
		case <-tick.C:
		}
	}
	got := int(atomic.LoadUint32(&hdr.bytesRecorded))
	if got < n {
		return nil, fmt.Errorf("the microphone gave %.1f of %d seconds", float64(got)/BytesPerSecond, seconds)
	}
	out := make([]byte, n)
	copy(out, buf)
	return out, nil
}
