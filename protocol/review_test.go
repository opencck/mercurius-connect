package protocol

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// A write cancelled before its frame was queued must give its window back, or the stream stalls for good.
func TestCancelledWriteKeepsWindow(t *testing.T) {
	pol := testPolicy()
	p := newPair(t, pol, echoHandler, echoHandler)
	w, _ := p.a.OpenStream(1)
	r, _ := p.b.OpenStream(1)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 40; i++ {
		_, _ = w.Write(cancelled, make([]byte, pol.Frame))
	}
	payload := make([]byte, pol.Window)
	go func() { _, _ = w.Write(context.Background(), payload); _ = w.CloseWrite(context.Background()) }()
	total := 0
	for {
		chunk, err := r.Read(ctxT(t, 3*time.Second))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("stalled after %d bytes: %v", total, err)
		}
		total += len(chunk)
	}
	// frames of the cancelled writes that were queued before the cancel arrive too
	if total < len(payload) {
		t.Fatalf("read %d of %d", total, len(payload))
	}
}

// A reader blocked on a stream this side resets must wake up.
func TestReadAfterLocalReset(t *testing.T) {
	p := newPair(t, testPolicy(), echoHandler, echoHandler)
	st, _ := p.a.OpenStream(1)
	_, _ = p.b.OpenStream(1)
	done := make(chan error, 1)
	go func() { _, err := st.Read(context.Background()); done <- err }()
	time.Sleep(20 * time.Millisecond)
	_ = st.Reset(context.Background(), "cancelled")
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("read after reset returned data")
		}
	case <-time.After(time.Second):
		t.Fatal("reader hangs after a local reset")
	}
	if _, err := st.Read(context.Background()); err == nil {
		t.Fatal("a later read succeeded")
	}
}

func TestResetReasonIsCleaned(t *testing.T) {
	f := ResetFrame(1, "bad reason, ünïcode "+strings.Repeat("x", 100))
	if _, err := DecodeFrame(EncodeFrame(f), 32768); err != nil {
		t.Fatalf("own reset frame violates the protocol: %v", err)
	}
	if got := string(ResetFrame(1, "").Payload); got != "reset" {
		t.Fatalf("empty reason: %q", got)
	}
}

func TestLongRequestIDIsAViolation(t *testing.T) {
	ca, cb := memPair()
	s := NewSession(ca, testPolicy(), echoHandler)
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	_ = cb.WriteText(context.Background(), []byte(`{"jsonrpc":"2.0","id":"`+strings.Repeat("i", MaxRequestID+1)+`","method":"echo"}`))
	select {
	case err := <-done:
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Reason != "jsonrpc_id" {
			t.Fatalf("want jsonrpc_id, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a 65-byte id was accepted")
	}
}
