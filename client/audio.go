package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/opencck/mercurius-connect/audio"
	"github.com/opencck/mercurius-connect/protocol"
)

// audioState is the microphone of this machine, shared only when the client started with --audio: one recording at
// a time, each printed with its length, and the person at the machine turns it off by typing audio-off or stop.
//
// spec: brief/connections.md#звук-с-машины
type audioState struct {
	mic audio.Recorder
	mu  sync.Mutex
	off atomic.Bool
}

// EnableAudio shares the microphone through mic; only main calls it, for --audio.
func (e *Exec) EnableAudio(mic audio.Recorder) {
	e.audio = &audioState{mic: mic}
}

// StopAudio ends the sharing of the microphone until the client is started again. False when it was not shared or is
// already off.
func (e *Exec) StopAudio() bool {
	if e.audio == nil || e.audio.off.Swap(true) {
		return false
	}
	e.tell(Event{Done: true, Line: "AUDIO: microphone sharing stopped by the user; start the client with --audio to share again"})
	e.notify("audio", map[string]any{"phase": "stop"})
	return true
}

// audioRecord records the seconds asked, answers with the size and sum of the WAV, then sends it into the stream the
// server opened.
func (e *Exec) audioRecord(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Stream  uint32 `json:"stream"`
		Seconds int    `json:"seconds"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	a := e.audio
	switch {
	case a == nil:
		_ = st.Reset(ctx, "refused")
		return nil, e.refuse("audio", "the microphone is not shared: the client was started without --audio")
	case a.off.Load():
		_ = st.Reset(ctx, "refused")
		return nil, e.refuse("audio", "the user stopped sharing the microphone")
	}
	if err := e.held("audio"); err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	if _, err := audio.Bytes(p.Seconds); err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: err.Error()}
	}
	if !a.mu.TryLock() {
		_ = st.Reset(ctx, "refused")
		return nil, &protocol.RPCError{Code: protocol.CodeBusy, Message: "another recording is going on"}
	}
	defer a.mu.Unlock()
	e.tell(Event{Line: fmt.Sprintf("AUDIO: recording the microphone for %d s (%s) — type audio-off and Enter to end the sharing", p.Seconds, a.mic.Name())})
	e.notify("audio", map[string]any{"phase": "start", "seconds": p.Seconds})
	pcm, err := a.mic.Record(ctx, p.Seconds)
	if err != nil {
		_ = st.Reset(ctx, "failed")
		e.tell(Event{Done: true, Line: "AUDIO: recording failed"})
		e.notify("audio", map[string]any{"phase": "done"})
		return nil, e.refuse("audio", "the microphone was not recorded: "+err.Error())
	}
	peak, rms := audio.Level(pcm)
	e.tell(Event{Done: true, Line: fmt.Sprintf("AUDIO: recorded %d s, peak %.0f dBFS, RMS %.0f dBFS", p.Seconds, peak, rms)})
	e.notify("audio", map[string]any{"phase": "done", "seconds": p.Seconds})
	wav := audio.WAV(pcm)
	sum := sha256.Sum256(wav)
	bg := context.WithoutCancel(ctx)
	go func() {
		for off := 0; off < len(wav); off += 32 << 10 {
			if _, err := st.Write(bg, wav[off:min(off+32<<10, len(wav))]); err != nil {
				_ = st.Reset(bg, "failed")
				return
			}
		}
		_ = st.CloseWrite(bg)
	}()
	return map[string]any{"seconds": p.Seconds, "size": len(wav), "sha256": hex.EncodeToString(sum[:])}, nil
}
