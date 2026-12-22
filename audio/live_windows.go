//go:build windows

package audio

import (
	"context"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// Live sound of Windows through WASAPI by syscall: no cgo. The microphone is the default capture device, the sound of
// the system the default render device read back (loopback). The system converts both to the one format of the client.

type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

var (
	clsidEnumerator = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidEnumerator   = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidAudioClient  = guid{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidCapture      = guid{0xC8ADBD64, 0xE71E, 0x48A0, [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}

	ole32             = syscall.NewLazyDLL("ole32.dll")
	pCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	pCoUninitialize   = ole32.NewProc("CoUninitialize")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

const (
	render  = 0
	capture = 1

	streamLoopback    = 0x00020000
	streamConvert     = 0x80000000 // AUTOCONVERTPCM
	streamQuality     = 0x08000000 // SRC_DEFAULT_QUALITY
	bufferSilent      = 0x2
	hundredNanoSecond = 10_000_000 // of a REFERENCE_TIME in a second
)

// com is a COM object: a pointer to its table of methods.
type com struct{ methods *[32]uintptr }

// call runs a method. What the arguments point to is kept off the stack and alive while it runs: the conversions to
// uintptr stand in the call itself, as the rules of unsafe ask.
//
//go:uintptrescapes
func (o *com) call(what string, method int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.methods[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(r) < 0 {
		return fmt.Errorf("%s: 0x%08X", what, uint32(r))
	}
	return nil
}

func (o *com) release() {
	if o != nil {
		syscall.SyscallN(o.methods[2], uintptr(unsafe.Pointer(o)))
	}
}

// OpenLive are the live sounds of this machine: those whose default device is there when the client starts.
func OpenLive() Live {
	l := Live{Taps: map[string]Tap{}}
	if pCoCreateInstance.Find() != nil {
		return l
	}
	for source, flow := range map[string]uintptr{Mic: capture, System: render} {
		if hasDevice(flow) {
			l.Taps[source] = tapOf(flow)
		}
	}
	return l
}

func hasDevice(flow uintptr) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, _ := pCoInitializeEx.Call(0, 0); int32(r) >= 0 {
		defer pCoUninitialize.Call()
	}
	enum, device, err := openDevice(flow)
	device.release()
	enum.release()
	return err == nil
}

// openDevice is the default device of a direction; the caller releases both, whatever the error.
func openDevice(flow uintptr) (enum, device *com, err error) {
	if r, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidEnumerator)), 0, 1, uintptr(unsafe.Pointer(&iidEnumerator)), uintptr(unsafe.Pointer(&enum))); int32(r) < 0 {
		return nil, nil, fmt.Errorf("the sound devices: 0x%08X", uint32(r))
	}
	err = enum.call("the default sound device", 4, flow, 0, uintptr(unsafe.Pointer(&device)))
	return enum, device, err
}

// tapOf reads a default device; a device changed or unplugged is opened again, some times in a row at most.
func tapOf(flow uintptr) Tap {
	return func(ctx context.Context, push func([]byte)) error {
		var err error
		for fails := 0; fails < 5; fails++ {
			started := time.Now()
			if err = readDevice(ctx, flow, push); ctx.Err() != nil {
				return nil
			}
			if time.Since(started) > 5*time.Second {
				fails = 0
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(500 * time.Millisecond):
			}
		}
		return err
	}
}

func readDevice(ctx context.Context, flow uintptr, push func([]byte)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, _ := pCoInitializeEx.Call(0, 0); int32(r) >= 0 {
		defer pCoUninitialize.Call()
	}
	enum, device, err := openDevice(flow)
	var client, reader *com
	defer func() {
		reader.release()
		client.release()
		device.release()
		enum.release()
	}()
	if err != nil {
		return err
	}
	if err := device.call("the sound client", 3, uintptr(unsafe.Pointer(&iidAudioClient)), 1, 0, uintptr(unsafe.Pointer(&client))); err != nil {
		return err
	}
	wf := &waveFormat{formatTag: 1, channels: 1, samplesPerSec: SampleRate, avgBytesPerSec: BytesPerSecond, blockAlign: 2, bitsPerSample: 16}
	flags := uintptr(streamConvert | streamQuality)
	if flow == render {
		flags |= streamLoopback
	}
	if err := client.call("the sound format", 3, 0, flags, hundredNanoSecond/2, 0, uintptr(unsafe.Pointer(wf)), 0); err != nil {
		return err
	}
	if err := client.call("the sound reader", 14, uintptr(unsafe.Pointer(&iidCapture)), uintptr(unsafe.Pointer(&reader))); err != nil {
		return err
	}
	if err := client.call("the start of the sound", 10); err != nil {
		return err
	}
	defer func() { _ = client.call("stop", 11) }()
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		for {
			var next uint32
			if err := reader.call("the next sound", 5, uintptr(unsafe.Pointer(&next))); err != nil {
				return err
			}
			if next == 0 {
				break
			}
			var data *byte
			var frames, state uint32
			if err := reader.call("the sound", 3, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&state)), 0, 0); err != nil {
				return err
			}
			if frames > 0 {
				pcm := make([]byte, 2*int(frames))
				if state&bufferSilent == 0 && data != nil {
					copy(pcm, unsafe.Slice(data, len(pcm)))
				}
				push(pcm)
			}
			if err := reader.call("the end of the sound", 4, uintptr(frames)); err != nil {
				return err
			}
		}
	}
}
