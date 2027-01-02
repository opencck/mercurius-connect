package protocol

import (
	"context"
	"io"
	"sync"
)

// ResetError is how a stream the other side reset ends; Reason is its code.
type ResetError struct {
	Reason string
}

func (e *ResetError) Error() string { return "stream reset: " + e.Reason }

// Stream is one flow of bytes in each direction with its own window. The sender never has more than the window in
// flight; the receiver returns credit for what it has consumed — read by its owner — not for what merely arrived,
// so a slow owner slows the sender instead of filling memory.
//
// spec: brief/connections.md#кадры-и-потоки
// ref: references/yamux/stream.go@98ba9c9:L276-L314 (sendWindowUpdate) — credit once half the window is consumed
type Stream struct {
	s  *Session
	id uint32
	// window is the most bytes in flight in each direction
	window int

	mu         sync.Mutex
	sendWindow int
	creditSig  chan struct{}

	recv      [][]byte
	recvAvail int
	consumed  int
	readSig   chan struct{}

	remoteFin   bool
	remoteReset *ResetError
	localFin    bool
	localReset  bool
}

func newStream(s *Session, id uint32, window int) *Stream {
	return &Stream{s: s, id: id, window: window, sendWindow: window, recvAvail: window,
		creditSig: make(chan struct{}, 1), readSig: make(chan struct{}, 1)}
}

// ID is the stream number.
func (st *Stream) ID() uint32 { return st.id }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (st *Stream) addCredit(delta uint32) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if int64(st.sendWindow)+int64(delta) > int64(st.window) {
		return violation("credit")
	}
	st.sendWindow += int(delta)
	signal(st.creditSig)
	return nil
}

func (st *Stream) receive(f Frame) error {
	st.mu.Lock()
	if f.Flags&FlagRst != 0 {
		st.remoteReset = &ResetError{Reason: string(f.Payload)}
		st.mu.Unlock()
		st.s.forget(st.id)
		signal(st.readSig)
		signal(st.creditSig)
		return nil
	}
	if st.remoteFin {
		st.mu.Unlock()
		_ = st.Reset(st.s.ctx, "after_fin")
		return nil
	}
	if len(f.Payload) > st.recvAvail {
		st.mu.Unlock()
		return violation("window")
	}
	st.recvAvail -= len(f.Payload)
	if len(f.Payload) > 0 {
		st.recv = append(st.recv, append([]byte(nil), f.Payload...))
	}
	if f.Flags&FlagFin != 0 {
		st.remoteFin = true
	}
	done := st.remoteFin && st.localFin
	st.mu.Unlock()
	if done {
		st.s.forget(st.id)
	}
	signal(st.readSig)
	return nil
}

// Write sends b, frame by frame, waiting for credit when the window is spent.
func (st *Stream) Write(ctx context.Context, b []byte) (int, error) {
	written := 0
	for len(b) > 0 {
		st.mu.Lock()
		switch {
		case st.localFin || st.localReset:
			st.mu.Unlock()
			return written, ErrClosed
		case st.remoteReset != nil:
			err := st.remoteReset
			st.mu.Unlock()
			return written, err
		}
		if st.sendWindow == 0 {
			st.mu.Unlock()
			select {
			case <-st.creditSig:
				continue
			case <-st.s.closed:
				return written, ErrClosed
			case <-ctx.Done():
				return written, ctx.Err()
			}
		}
		n := min(len(b), st.s.pol.Frame, st.sendWindow)
		st.sendWindow -= n
		st.mu.Unlock()
		if queued, err := st.s.sendData(ctx, EncodeFrame(Frame{Type: TypeData, Stream: st.id, Payload: b[:n]})); err != nil {
			if !queued {
				// the frame never left: its bytes go back to the window, or every cancelled write would shrink it
				st.mu.Lock()
				st.sendWindow += n
				st.mu.Unlock()
				signal(st.creditSig)
			}
			return written, err
		}
		written += n
		b = b[n:]
	}
	return written, nil
}

// Read returns the next chunk; io.EOF after the other side's FIN, *ResetError after its reset — in both cases
// only once everything that arrived before has been read; ErrClosed after this side's own reset. One reader and one
// writer per stream.
func (st *Stream) Read(ctx context.Context) ([]byte, error) {
	for {
		st.mu.Lock()
		if len(st.recv) > 0 {
			chunk := st.recv[0]
			st.recv = st.recv[1:]
			st.consumed += len(chunk)
			credit := 0
			if st.consumed >= st.window/2 && st.remoteReset == nil && !st.remoteFin && !st.localReset {
				credit = st.consumed
				st.consumed = 0
				st.recvAvail += credit
			}
			st.mu.Unlock()
			if credit > 0 {
				_ = st.s.sendCtrl(st.s.ctx, true, EncodeFrame(CreditFrame(st.id, uint32(credit))))
			}
			return chunk, nil
		}
		if st.remoteReset != nil {
			err := st.remoteReset
			st.mu.Unlock()
			return nil, err
		}
		if st.localReset {
			st.mu.Unlock()
			return nil, ErrClosed
		}
		if st.remoteFin {
			st.mu.Unlock()
			return nil, io.EOF
		}
		st.mu.Unlock()
		select {
		case <-st.readSig:
		case <-st.s.closed:
			st.mu.Lock()
			empty := len(st.recv) == 0
			st.mu.Unlock()
			if empty {
				return nil, ErrClosed
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// CloseWrite sends FIN: this side writes no more; reading goes on.
func (st *Stream) CloseWrite(ctx context.Context) error {
	st.mu.Lock()
	if st.localFin || st.localReset {
		st.mu.Unlock()
		return nil
	}
	st.localFin = true
	done := st.remoteFin || st.remoteReset != nil
	st.mu.Unlock()
	_, err := st.s.sendData(ctx, EncodeFrame(Frame{Type: TypeData, Flags: FlagFin, Stream: st.id}))
	if done {
		st.s.forget(st.id)
	}
	return err
}

// Reset drops the stream at once with a reason code; whatever is in flight is thrown away on arrival.
func (st *Stream) Reset(ctx context.Context, reason string) error {
	st.mu.Lock()
	if st.localReset {
		st.mu.Unlock()
		return nil
	}
	st.localReset = true
	st.mu.Unlock()
	st.s.forget(st.id)
	signal(st.creditSig)
	signal(st.readSig)
	return st.s.sendCtrl(ctx, true, EncodeFrame(ResetFrame(st.id, reason)))
}
