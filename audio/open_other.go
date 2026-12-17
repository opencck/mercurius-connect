//go:build !windows

package audio

import "runtime"

// Open finds a program that records the microphone: on Linux arecord or parecord, on macOS ffmpeg or rec (sox).
func Open() (Recorder, error) {
	tools := linuxTools
	if runtime.GOOS == "darwin" {
		tools = macTools
	}
	if r := pick(lookPath, tools); r != nil {
		return r, nil
	}
	return nil, ErrUnavailable
}
