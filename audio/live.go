package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

// The sources of live sound.
const (
	Mic    = "mic"
	System = "system"
	Both   = "both"
)

// ErrNoSource: this system has no such live sound.
var ErrNoSource = errors.New("no such sound on this machine")

// Tap gives raw samples (s16le, mono, 16 kHz) as they come until ctx ends; it calls push from one goroutine.
type Tap func(ctx context.Context, push func(pcm []byte)) error

// Live is the live sound of this machine: the taps it has, by source.
//
// spec: brief/connections.md#живой-экран-и-звук
type Live struct{ Taps map[string]Tap }

// Sources are what may be listened to here: both only when there are both.
func (l Live) Sources() []string {
	var out []string
	for _, s := range []string{Mic, System} {
		if l.Taps[s] != nil {
			out = append(out, s)
		}
	}
	if len(out) == 2 {
		out = append(out, Both)
	}
	return out
}

const (
	// piece is what one call of out carries: 100 ms
	piece = SampleRate / 10
	// held is the most sound a source waits with; older is dropped, live sound does not lag
	held = SampleRate
)

// ring keeps the last samples of one source.
type ring struct {
	mu  sync.Mutex
	buf []int16
}

func (r *ring) push(pcm []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := 0; i+1 < len(pcm); i += 2 {
		r.buf = append(r.buf, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	if over := len(r.buf) - held; over > 0 {
		r.buf = append([]int16(nil), r.buf[over:]...)
	}
}

// add mixes the next samples into sum; a source with nothing to say adds silence.
func (r *ring) add(sum []int32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := min(len(r.buf), len(sum))
	for i := 0; i < n; i++ {
		sum[i] += int32(r.buf[i])
	}
	r.buf = r.buf[n:]
}

// Listen gives the sound of a source in pieces of 100 ms by the clock until ctx ends: the sound of the system gives
// nothing while nothing plays, and two sources do not come in step.
func (l Live) Listen(ctx context.Context, source string, out func(pcm []byte)) error {
	var names []string
	switch source {
	case Mic, System:
		names = []string{source}
	case Both:
		names = []string{Mic, System}
	default:
		return ErrNoSource
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failed := make(chan error, len(names))
	rings := make([]*ring, 0, len(names))
	for _, n := range names {
		tap := l.Taps[n]
		if tap == nil {
			return ErrNoSource
		}
		r := &ring{}
		rings = append(rings, r)
		go func() { failed <- tap(ctx, r.push) }()
	}
	start, sent := time.Now().Add(200*time.Millisecond), 0 // a little sound waits, so a late piece leaves no gap
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				err = errors.New("the sound ended")
			}
			return err
		case now := <-t.C:
			due := int(now.Sub(start) * SampleRate / time.Second)
			if due-sent > held {
				sent = due - piece // the machine slept
			}
			for sent+piece <= due {
				sent += piece
				sum := make([]int32, piece)
				for _, r := range rings {
					r.add(sum)
				}
				pcm := make([]byte, 2*piece)
				for i, v := range sum {
					binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(max(-32768, min(32767, v)))))
				}
				out(pcm)
			}
		}
	}
}
