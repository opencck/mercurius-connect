// Package audio records the microphone of this machine for the agent, when the client started with --audio: one
// recording at a time, of a few seconds, in one format — WAV PCM 16 bit, mono, 16 kHz.
//
// spec: brief/connections.md#звук-с-машины
// ref: references/hermes-agent/tools/voice_mode.py@e96221fa:L32-L36 (SAMPLE_RATE, CHANNELS, SILENCE_RMS_THRESHOLD) —
// the rate whisper takes as is, one channel; hermes records through PortAudio (cgo), this client has no cgo
package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const (
	SampleRate     = 16000
	BytesPerSecond = SampleRate * 2
	HeaderSize     = 44
	// MaxSeconds bounds one recording: 120 s are 3.75 MB
	MaxSeconds = 120
)

// ErrUnavailable: nothing on this system records the microphone.
var ErrUnavailable = errors.New("no way to record the microphone on this system")

// Recorder takes raw samples (s16le, mono, 16 kHz) from the default microphone.
type Recorder interface {
	// Name says what records: the API or the program
	Name() string
	// Record gives exactly Bytes(seconds) bytes or an error
	Record(ctx context.Context, seconds int) ([]byte, error)
}

// Bytes is the size of the samples of a recording of so many seconds.
func Bytes(seconds int) (int, error) {
	if seconds < 1 || seconds > MaxSeconds {
		return 0, fmt.Errorf("a recording is 1 to %d seconds", MaxSeconds)
	}
	return seconds * BytesPerSecond, nil
}

// WAV puts the header of the one format before the samples.
func WAV(pcm []byte) []byte {
	out := make([]byte, HeaderSize, HeaderSize+len(pcm))
	le := binary.LittleEndian
	copy(out[0:], "RIFF")
	le.PutUint32(out[4:], uint32(36+len(pcm)))
	copy(out[8:], "WAVEfmt ")
	le.PutUint32(out[16:], 16)
	le.PutUint16(out[20:], 1) // PCM
	le.PutUint16(out[22:], 1) // mono
	le.PutUint32(out[24:], SampleRate)
	le.PutUint32(out[28:], BytesPerSecond)
	le.PutUint16(out[32:], 2)
	le.PutUint16(out[34:], 16)
	copy(out[36:], "data")
	le.PutUint32(out[40:], uint32(len(pcm)))
	return append(out, pcm...)
}

// Level is the peak and the RMS of the samples in dBFS; silence gives minus infinity.
func Level(pcm []byte) (peak, rms float64) {
	var top, sum float64
	n := len(pcm) / 2
	for i := 0; i < n; i++ {
		v := math.Abs(float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))))
		top = math.Max(top, v)
		sum += v * v
	}
	db := func(v float64) float64 {
		if v == 0 {
			return math.Inf(-1)
		}
		return 20 * math.Log10(v/32768)
	}
	if n == 0 {
		return math.Inf(-1), math.Inf(-1)
	}
	return db(top), db(math.Sqrt(sum / float64(n)))
}
