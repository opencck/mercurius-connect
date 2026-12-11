package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type message struct {
	binary bool
	data   []byte
}

// memConn is one end of an in-memory connection; it counts data payload written, for the window test.
type memConn struct {
	in, out   chan message
	closed    chan struct{}
	closeOnce *sync.Once
	code      atomic.Int32
	reason    atomic.Value
	dataSent  atomic.Int64
	// credit granted by this side, counted before the frame leaves: the other side can spend it only after
	creditSent atomic.Int64
	onBinary   func(payload int)
}

func memPair() (*memConn, *memConn) {
	a, b := make(chan message, 1024), make(chan message, 1024)
	closed, once := make(chan struct{}), &sync.Once{}
	return &memConn{in: a, out: b, closed: closed, closeOnce: once}, &memConn{in: b, out: a, closed: closed, closeOnce: once}
}

func (c *memConn) write(ctx context.Context, m message) error {
	select {
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}
	select {
	case c.out <- m:
		return nil
	case <-c.closed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *memConn) WriteText(ctx context.Context, b []byte) error {
	return c.write(ctx, message{data: append([]byte(nil), b...)})
}

func (c *memConn) WriteBinary(ctx context.Context, b []byte) error {
	if b[0] == TypeCredit && len(b) == HeaderSize+4 {
		c.creditSent.Add(int64(binary.BigEndian.Uint32(b[HeaderSize:])))
	}
	if b[0] == TypeData && b[1]&FlagRst == 0 {
		c.dataSent.Add(int64(len(b) - HeaderSize))
		if c.onBinary != nil {
			c.onBinary(len(b) - HeaderSize)
		}
	}
	return c.write(ctx, message{binary: true, data: append([]byte(nil), b...)})
}

func (c *memConn) Read(ctx context.Context) (bool, []byte, error) {
	select {
	case m := <-c.in:
		return m.binary, m.data, nil
	case <-c.closed:
		return false, nil, io.EOF
	case <-ctx.Done():
		return false, nil, ctx.Err()
	}
}

func (c *memConn) Close(code int, reason string) error {
	c.closeOnce.Do(func() {
		c.code.Store(int32(code))
		c.reason.Store(reason)
		close(c.closed)
	})
	return nil
}

func echoHandler(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error) {
	switch method {
	case "echo":
		return json.RawMessage(params), nil
	case "fail":
		return nil, errors.New("it failed")
	}
	return nil, ErrMethodNotFound
}

type pair struct {
	a, b   *Session
	ca, cb *memConn
	cancel context.CancelFunc
	errA   chan error
}

func newPair(t *testing.T, p Policy, ha, hb Handler) *pair {
	t.Helper()
	ca, cb := memPair()
	ctx, cancel := context.WithCancel(context.Background())
	pr := &pair{a: NewSession(ca, p, ha), b: NewSession(cb, p, hb), ca: ca, cb: cb, cancel: cancel, errA: make(chan error, 1)}
	go func() { pr.errA <- pr.a.Run(ctx) }()
	go func() { _ = pr.b.Run(ctx) }()
	t.Cleanup(cancel)
	return pr
}

func testPolicy() Policy {
	return Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 4}
}

func ctxT(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestRequestBothWays(t *testing.T) {
	p := newPair(t, testPolicy(), echoHandler, echoHandler)
	var got map[string]int
	if err := p.a.Request(ctxT(t, 2*time.Second), "echo", map[string]int{"x": 1}, &got); err != nil || got["x"] != 1 {
		t.Fatalf("a→b: %v %v", got, err)
	}
	if err := p.b.Request(ctxT(t, 2*time.Second), "echo", map[string]int{"x": 2}, &got); err != nil || got["x"] != 2 {
		t.Fatalf("b→a: %v %v", got, err)
	}
	var rpc *RPCError
	if err := p.a.Request(ctxT(t, 2*time.Second), "fail", nil, nil); !errors.As(err, &rpc) || rpc.Code != CodeServerError || rpc.Message != "it failed" {
		t.Fatalf("fail: %v", err)
	}
	if err := p.a.Request(ctxT(t, 2*time.Second), "nope", nil, nil); !errors.As(err, &rpc) || rpc.Code != CodeMethodNotFound {
		t.Fatalf("unknown method: %v", err)
	}
	if err := p.a.Notify(ctxT(t, time.Second), "echo", nil); err != nil {
		t.Fatal(err)
	}
}

func TestStreamWindow(t *testing.T) {
	pol := testPolicy()
	p := newPair(t, pol, echoHandler, echoHandler)
	// the sender never has more out than the window plus the credit the reader already granted (the reader grants it
	// inside Read, so what the test counts after Read would lag by one chunk)
	var over atomic.Int64
	p.ca.onBinary = func(int) {
		if inFlight := p.ca.dataSent.Load() - p.cb.creditSent.Load(); inFlight > int64(pol.Window) {
			over.Store(inFlight)
		}
	}
	w, err := p.a.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.b.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("0123456789abcdef"), 65536) // 1 MiB
	go func() {
		if _, err := w.Write(ctxT(t, 10*time.Second), payload); err != nil {
			t.Error(err)
		}
		_ = w.CloseWrite(ctxT(t, time.Second))
	}()
	var got bytes.Buffer
	for {
		chunk, err := r.Read(ctxT(t, 10*time.Second))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got.Write(chunk)
		time.Sleep(50 * time.Microsecond)
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("got %d bytes, want %d", got.Len(), len(payload))
	}
	if over.Load() != 0 {
		t.Fatalf("%d bytes in flight, window %d", over.Load(), pol.Window)
	}
}

func TestSlowStreamDoesNotBlockControl(t *testing.T) {
	p := newPair(t, testPolicy(), echoHandler, echoHandler)
	stuck, _ := p.a.OpenStream(1)
	_, _ = p.b.OpenStream(1) // never read
	go func() { _, _ = stuck.Write(context.Background(), make([]byte, 1<<20)) }()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	if err := p.a.Request(ctxT(t, time.Second), "echo", 1, nil); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("control waited for data")
	}
	w, _ := p.a.OpenStream(2)
	r, _ := p.b.OpenStream(2)
	go func() { _, _ = w.Write(context.Background(), []byte("moving")); _ = w.CloseWrite(context.Background()) }()
	chunk, err := r.Read(ctxT(t, time.Second))
	if err != nil || string(chunk) != "moving" {
		t.Fatalf("second stream: %q %v", chunk, err)
	}
}

func TestProtocolViolations(t *testing.T) {
	cases := map[string][]byte{
		"window":  EncodeFrame(Frame{Type: TypeData, Stream: 1, Payload: make([]byte, 16<<10)}),
		"credit":  EncodeFrame(CreditFrame(1, 0xffffffff)),
		"type":    {0x09, 0, 0, 0, 0, 1},
		"too_big": EncodeFrame(Frame{Type: TypeData, Stream: 1, Payload: make([]byte, 17<<10)}),
	}
	for name, frame := range cases {
		t.Run(name, func(t *testing.T) {
			pol := testPolicy()
			pol.Window = 32 << 10
			ca, cb := memPair()
			s := NewSession(ca, pol, echoHandler)
			if _, err := s.OpenStream(1); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Run(context.Background()) }()
			if name == "window" { // the first 16 KiB fits the 32 KiB window, the third frame does not
				_ = cb.WriteBinary(context.Background(), frame)
				_ = cb.WriteBinary(context.Background(), frame)
			}
			_ = cb.WriteBinary(context.Background(), frame)
			select {
			case err := <-done:
				var pe *ProtocolError
				if !errors.As(err, &pe) {
					t.Fatalf("want ProtocolError, got %v", err)
				}
				if ca.code.Load() != CloseProtocol {
					t.Fatalf("close code %d", ca.code.Load())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("session survived a violation")
			}
		})
	}
	t.Run("unknown stream is dropped", func(t *testing.T) {
		p := newPair(t, testPolicy(), echoHandler, echoHandler)
		_ = p.cb.WriteBinary(context.Background(), EncodeFrame(Frame{Type: TypeData, Stream: 77, Payload: []byte("x")}))
		if err := p.a.Request(ctxT(t, time.Second), "echo", 1, nil); err != nil {
			t.Fatal(err)
		}
		if p.a.Dropped() != 1 {
			t.Fatalf("dropped %d", p.a.Dropped())
		}
	})
}

func TestLimits(t *testing.T) {
	t.Run("streams", func(t *testing.T) {
		p := newPair(t, testPolicy(), echoHandler, echoHandler)
		for i := uint32(1); i <= 4; i++ {
			if _, err := p.a.OpenStream(i); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.a.OpenStream(5); !errors.Is(err, ErrStreamsLimit) {
			t.Fatalf("fifth stream: %v", err)
		}
		if _, err := p.a.OpenStream(1); !errors.Is(err, ErrStreamExists) {
			t.Fatalf("same number twice: %v", err)
		}
	})
	t.Run("pending requests", func(t *testing.T) {
		release := make(chan struct{})
		slow := func(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error) {
			<-release
			return 1, nil
		}
		p := newPair(t, testPolicy(), echoHandler, slow)
		defer close(release)
		var wg sync.WaitGroup
		for i := 0; i < MaxPendingRequests; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); _ = p.a.Request(context.Background(), "wait", nil, nil) }()
		}
		time.Sleep(100 * time.Millisecond)
		var rpc *RPCError
		if err := p.a.Request(ctxT(t, time.Second), "wait", nil, nil); !errors.As(err, &rpc) || rpc.Code != CodeBusy {
			t.Fatalf("65th request: %v", err)
		}
	})
	t.Run("text too big", func(t *testing.T) {
		ca, cb := memPair()
		s := NewSession(ca, testPolicy(), echoHandler)
		done := make(chan error, 1)
		go func() { done <- s.Run(context.Background()) }()
		_ = cb.WriteText(context.Background(), []byte(`{"jsonrpc":"2.0","method":"x","params":"`+strings.Repeat("a", MaxText)+`"}`))
		select {
		case <-done:
			if ca.code.Load() != CloseProtocol {
				t.Fatalf("close code %d", ca.code.Load())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("oversized text accepted")
		}
	})
}

func TestResetReadsBufferedFirst(t *testing.T) {
	p := newPair(t, testPolicy(), echoHandler, echoHandler)
	w, _ := p.a.OpenStream(1)
	r, _ := p.b.OpenStream(1)
	_, _ = w.Write(ctxT(t, time.Second), []byte("partial"))
	_ = w.Reset(ctxT(t, time.Second), "cancelled")
	time.Sleep(50 * time.Millisecond)
	chunk, err := r.Read(ctxT(t, time.Second))
	if err != nil || string(chunk) != "partial" {
		t.Fatalf("buffered: %q %v", chunk, err)
	}
	_, err = r.Read(ctxT(t, time.Second))
	var re *ResetError
	if !errors.As(err, &re) || re.Reason != "cancelled" {
		t.Fatalf("want reset, got %v", err)
	}
}

func TestCancelledReadKeepsCredit(t *testing.T) {
	pol := testPolicy()
	p := newPair(t, pol, echoHandler, echoHandler)
	w, _ := p.a.OpenStream(1)
	r, _ := p.b.OpenStream(1)
	payload := make([]byte, 4*pol.Window)
	go func() { _, _ = w.Write(context.Background(), payload); _ = w.CloseWrite(context.Background()) }()
	short, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond)
	_, _ = r.Read(short) // may or may not get data; must not lose credit
	total := 0
	for {
		chunk, err := r.Read(ctxT(t, 5*time.Second))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("stalled after %d bytes: %v", total, err)
		}
		total += len(chunk)
	}
	if total < len(payload)-pol.Frame {
		t.Fatalf("read %d of %d", total, len(payload))
	}
}

func TestWriterFailsWhenConnectionCloses(t *testing.T) {
	p := newPair(t, testPolicy(), echoHandler, echoHandler)
	w, _ := p.a.OpenStream(1)
	_, _ = p.b.OpenStream(1) // never read: the writer runs out of credit
	errc := make(chan error, 1)
	go func() { _, err := w.Write(context.Background(), make([]byte, 1<<20)); errc <- err }()
	time.Sleep(50 * time.Millisecond)
	_ = p.ca.Close(1000, "")
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("write succeeded on a closed connection")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("writer hangs after the connection closed")
	}
}

// A request the caller stops waiting for is cancelled on the other side: its handler sees its context end.
func TestCancelStopsTheHandler(t *testing.T) {
	stopped := make(chan struct{})
	slow := func(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error) {
		if method != "slow" {
			return nil, ErrMethodNotFound
		}
		select {
		case <-ctx.Done():
			close(stopped)
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return "finished", nil
		}
	}
	p := newPair(t, testPolicy(), echoHandler, slow)
	if err := p.a.Request(ctxT(t, 100*time.Millisecond), "slow", nil, nil); err == nil {
		t.Fatal("the request was not cut")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the handler did not see $/cancel")
	}
}

// A $/cancel read right after its request finds the request already known: the serving goroutine may not have
// started yet, so the registration cannot wait for it.
func TestCancelRightAfterTheRequestIsNotLost(t *testing.T) {
	stopped := make(chan struct{})
	block := func(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			close(stopped)
		case <-time.After(5 * time.Second):
		}
		return nil, nil
	}
	ca, _ := memPair()
	s := NewSession(ca, testPolicy(), block)
	if err := s.onText([]byte(`{"jsonrpc":"2.0","id":7,"method":"slow","params":{}}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.onText([]byte(`{"jsonrpc":"2.0","method":"$/cancel","params":{"id":7}}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the early $/cancel was lost")
	}
}

func TestTheHandlerKnowsTheIdOfItsRequest(t *testing.T) {
	ids := make(chan string, 2)
	h := func(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error) {
		ids <- RequestID(ctx)
		return map[string]any{}, nil
	}
	p := newPair(t, testPolicy(), echoHandler, h)
	if err := p.a.Request(ctxT(t, 2*time.Second), "x", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := <-ids; got == "" || strings.Trim(got, "0123456789") != "" {
		t.Fatalf("id %q", got)
	}
	if err := p.a.Notify(ctxT(t, time.Second), "x", nil); err != nil {
		t.Fatal(err)
	}
	if got := <-ids; got != "" {
		t.Fatalf("a notification has an id: %q", got)
	}
	if RequestID(context.Background()) != "" {
		t.Fatal("an id out of nowhere")
	}
}
