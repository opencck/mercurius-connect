//go:build !windows

package audio

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"bytes"
	"fmt"
)

// Programs that print raw samples (s16le, mono, 16 kHz) until they are stopped. macOS gives no sound of the system
// without a driver of its own, so there is only the microphone.
var liveTools = map[string]map[string][][]string{
	"linux": {
		Mic: {
			{"arecord", "-q", "-t", "raw", "-f", "S16_LE", "-r", "16000", "-c", "1"},
			{"parecord", "--raw", "--format=s16le", "--rate=16000", "--channels=1", "--latency-msec=100"},
		},
		System: {{"parecord", "--raw", "--format=s16le", "--rate=16000", "--channels=1", "--latency-msec=100", "-d", "@DEFAULT_MONITOR@"}},
	},
	"darwin": {
		Mic: {
			{"ffmpeg", "-hide_banner", "-loglevel", "error", "-nostdin", "-f", "avfoundation", "-i", ":default", "-ac", "1", "-ar", "16000", "-f", "s16le", "-"},
			{"rec", "-q", "-t", "raw", "-b", "16", "-e", "signed-integer", "-c", "1", "-r", "16000", "-"},
		},
	},
}

// OpenLive are the live sounds of this machine: those a program found here gives.
func OpenLive() Live {
	l := Live{Taps: map[string]Tap{}}
	for source, tools := range liveTools[runtime.GOOS] {
		for _, argv := range tools {
			if path, err := lookPath(argv[0]); err == nil {
				l.Taps[source] = tapCommand(append([]string{path}, argv[1:]...))
				break
			}
		}
	}
	return l
}

func tapCommand(argv []string) Tap {
	return func(ctx context.Context, push func([]byte)) error {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stderr = &tail{&stderr}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		buf, odd := make([]byte, 4096), 0
		for {
			n, err := out.Read(buf[odd:])
			n += odd
			push(buf[:n&^1])
			// half of a sample waits for its other half
			if odd = n & 1; odd == 1 {
				buf[0] = buf[n-1]
			}
			if err != nil {
				_ = cmd.Wait()
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("%s: %s", filepath.Base(argv[0]), strings.TrimSpace(stderr.String()))
			}
		}
	}
}
