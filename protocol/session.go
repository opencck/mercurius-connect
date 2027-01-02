package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Close codes of the connection.
const (
	CloseNormal   = 1000
	CloseDenied   = 4001
	CloseProtocol = 4002
	CloseVersion  = 4003
	CloseLinked   = 4009
)

// JSON-RPC error codes.
const (
	CodeParse          = -32700
	CodeInvalid        = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeServerError    = -32000
	CodeBusy           = -32005
)

// writeTimeout guards one message: a peer that stops reading must not hold the writer forever.
//
// ref: references/yamux/mux.go@98ba9c9:L70 (ConnectionWriteTimeout) — 10 s, then the session ends
const writeTimeout = 10 * time.Second

var (
	// ErrMethodNotFound is what a handler returns for a method it does not know.
	ErrMethodNotFound = errors.New("method not found")
	// ErrStreamsLimit: the connection already holds as many streams as the link params allow.
	ErrStreamsLimit = errors.New("streams limit reached")
	// ErrStreamExists: the stream number is in use.
	ErrStreamExists = errors.New("stream number in use")
	// ErrClosed: the session is over.
	ErrClosed = errors.New("session closed")
)

// Conn is the transport of a session: one WebSocket in practice.
type Conn interface {
	WriteText(ctx context.Context, b []byte) error
	WriteBinary(ctx context.Context, b []byte) error
	Read(ctx context.Context) (binary bool, b []byte, err error)
	Close(code int, reason string) error
}

// Handler answers the requests and notifications of the other side. It knows a closed list of methods: anything
// else gets ErrMethodNotFound.
type Handler func(ctx context.Context, s *Session, method string, params json.RawMessage) (any, error)

// RPCError is a JSON-RPC error answer.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return "rpc error " + strconv.Itoa(e.Code) + ": " + e.Message }

type outMsg struct {
	binary bool
	data   []byte
	done   chan error
}

type rpcMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *RPCError        `json:"error,omitempty"`
}

// Session carries JSON-RPC both ways and the streams of one connection. One writer sends everything: control
// (JSON-RPC, credit, reset) always before data, and data frames of different streams take turns one frame each,
// so a stream out of credit or a big transfer never delays a request or another stream.
//
// spec: brief/connections.md#кадры-и-потоки
// ref: references/yamux/session.go@98ba9c9:L480-L530 (send) — one send queue there; here control goes first
type Session struct {
	conn    Conn
	pol     Policy
	handler Handler

	ctrl chan outMsg
	data chan outMsg

	ctx       context.Context
	cancel    context.CancelFunc
	closed    chan struct{}
	closeOnce sync.Once
	err       error

	mu      sync.Mutex
	streams map[uint32]*Stream
	pending map[uint64]chan rpcMessage
	nextID  uint64
	serving int
	// running holds the cancel of each incoming request being served, by its raw id: $/cancel ends it
	running map[string]context.CancelFunc

	dropped atomic.Int64
}

// NewSession wraps a connection whose handshake is done.
func NewSession(c Conn, p Policy, h Handler) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		conn: c, pol: p, handler: h,
		ctrl: make(chan outMsg, 256), data: make(chan outMsg),
		ctx: ctx, cancel: cancel, closed: make(chan struct{}),
		streams: map[uint32]*Stream{}, pending: map[uint64]chan rpcMessage{},
		running: map[string]context.CancelFunc{},
	}
}

// Policy returns the link params of the session.
func (s *Session) Policy() Policy { return s.pol }

// Dropped counts frames for streams that are not open — legal after a reset, so counted, not fatal.
func (s *Session) Dropped() int64 { return s.dropped.Load() }

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.closed }

// Run reads until the connection ends. A frame the protocol does not allow closes it with 4002.
func (s *Session) Run(ctx context.Context) error {
	go s.writer()
	go func() {
		select {
		case <-ctx.Done():
			s.fail(ctx.Err(), CloseNormal, "")
		case <-s.closed:
		}
	}()
	for {
		binary, b, err := s.conn.Read(s.ctx)
		if err != nil {
			s.fail(err, CloseNormal, "")
			return s.err
		}
		if binary {
			err = s.onFrame(b)
		} else {
			err = s.onText(b)
		}
		if err != nil {
			var pe *ProtocolError
			if errors.As(err, &pe) {
				s.fail(err, CloseProtocol, pe.Reason)
			} else {
				s.fail(err, CloseNormal, "")
			}
			return s.err
		}
	}
}

// Close ends the session.
func (s *Session) Close() { s.fail(ErrClosed, CloseNormal, "") }

// Abort ends the session of a dead connection: no close frame, nobody is there to answer it.
func (s *Session) Abort(err error) {
	s.closeOnce.Do(func() {
		s.err = err
		close(s.closed)
		s.cancel()
	})
}

func (s *Session) fail(err error, code int, reason string) {
	s.closeOnce.Do(func() {
		s.err = err
		close(s.closed)
		// the close frame goes before the reading ends: a WebSocket whose read is cancelled is torn down at once,
		// and the server would see no 1000 after a soft stop
		_ = s.conn.Close(code, reason)
		s.cancel()
	})
}

func (s *Session) writer() {
	for {
		select {
		case m := <-s.ctrl:
			s.write(m)
			continue
		default:
		}
		select {
		case m := <-s.ctrl:
			s.write(m)
		case m := <-s.data:
			s.write(m)
		case <-s.closed:
			return
		}
	}
}

func (s *Session) write(m outMsg) {
	ctx, cancel := context.WithTimeout(s.ctx, writeTimeout)
	defer cancel()
	var err error
	if m.binary {
		err = s.conn.WriteBinary(ctx, m.data)
	} else {
		err = s.conn.WriteText(ctx, m.data)
	}
	if m.done != nil {
		m.done <- err
	}
	if err != nil {
		s.fail(err, CloseNormal, "")
	}
}

func (s *Session) sendCtrl(ctx context.Context, binary bool, b []byte) error {
	select {
	case s.ctrl <- outMsg{binary: binary, data: b}:
		return nil
	case <-s.closed:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CancelMethod is the notification that stops a request the caller no longer waits for: {"id": <its id>}.
const CancelMethod = "$/cancel"

// cancelRunning ends the incoming request $/cancel names; an unknown or finished one is ignored.
func (s *Session) cancelRunning(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.ID) == 0 || len(p.ID) > MaxRequestID+2 {
		return
	}
	s.mu.Lock()
	cancel, ok := s.running[string(p.ID)]
	s.mu.Unlock()
	if ok {
		cancel()
	}
}

// sendData hands one data frame to the writer and waits until it is written: a stream has at most one frame
// queued, so streams take turns. queued says whether the frame reached the writer: one that did not used no window.
func (s *Session) sendData(ctx context.Context, b []byte) (queued bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m := outMsg{binary: true, data: b, done: make(chan error, 1)}
	select {
	case s.data <- m:
	case <-s.closed:
		return false, ErrClosed
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case err := <-m.done:
		return true, err
	case <-s.closed:
		return true, ErrClosed
	}
}

// OpenStream registers a stream whose number a request named. Both sides call it: the opener before it sends the
// request, the other side when it accepts it.
func (s *Session) OpenStream(id uint32) (*Stream, error) { return s.OpenStreamWindow(id, 0) }

// OpenStreamWindow is OpenStream with a window of this stream alone, the same on both sides; 0 — that of the link.
//
// spec: brief/connections.md#окно-потока-файла
// ref: references/yamux/mux.go@98ba9c9:L32-L34 (MaxStreamWindowSize) — a cap apart from the starting window; there the
//
//	receiver grows the window by itself, here whoever opens the stream names it once
func (s *Session) OpenStreamWindow(id uint32, window int) (*Stream, error) {
	if window == 0 {
		window = s.pol.Window
	}
	if window < s.pol.Frame || window > MaxWindow {
		return nil, fmt.Errorf("window %d out of frame..%d", window, MaxWindow)
	}
	if id == 0 {
		return nil, fmt.Errorf("stream 0 is reserved")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closed:
		return nil, ErrClosed
	default:
	}
	if _, ok := s.streams[id]; ok {
		return nil, ErrStreamExists
	}
	if len(s.streams) >= s.pol.Streams {
		return nil, ErrStreamsLimit
	}
	st := newStream(s, id, window)
	s.streams[id] = st
	return st, nil
}

// Stream is an open stream by number.
func (s *Session) Stream(id uint32) (*Stream, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.streams[id]
	return st, ok
}

func (s *Session) forget(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.mu.Unlock()
}

func (s *Session) onFrame(b []byte) error {
	f, err := DecodeFrame(b, s.pol.Frame)
	if err != nil {
		return err
	}
	st, ok := s.Stream(f.Stream)
	if !ok {
		s.dropped.Add(1)
		return nil
	}
	if f.Type == TypeCredit {
		d, _ := f.Credit()
		return st.addCredit(d)
	}
	return st.receive(f)
}

func (s *Session) onText(b []byte) error {
	if len(b) > MaxText {
		return violation("text_too_big")
	}
	var m rpcMessage
	if err := json.Unmarshal(b, &m); err != nil || m.JSONRPC != "2.0" {
		return violation("jsonrpc")
	}
	if m.ID != nil && len(*m.ID) > MaxRequestID+2 {
		return violation("jsonrpc_id")
	}
	if m.Method == CancelMethod {
		s.cancelRunning(m.Params)
		return nil
	}
	if m.Method != "" {
		s.mu.Lock()
		busy := s.serving >= MaxPendingRequests
		if !busy {
			s.serving++
		}
		s.mu.Unlock()
		if busy {
			if m.ID != nil {
				return s.reply(*m.ID, nil, &RPCError{Code: CodeBusy, Message: "too many requests"})
			}
			return nil
		}
		// registered here, before the goroutine: a $/cancel read next must find it
		ctx, cancel := context.WithCancel(s.ctx)
		key := ""
		if m.ID != nil {
			key = string(*m.ID)
			s.mu.Lock()
			s.running[key] = cancel
			s.mu.Unlock()
		}
		go s.serve(ctx, cancel, key, m)
		return nil
	}
	if m.ID == nil {
		return violation("jsonrpc")
	}
	id, err := strconv.ParseUint(string(*m.ID), 10, 64)
	if err != nil {
		s.dropped.Add(1)
		return nil
	}
	s.mu.Lock()
	ch, ok := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ok {
		ch <- m
	}
	return nil
}

func (s *Session) serve(ctx context.Context, cancel context.CancelFunc, key string, m rpcMessage) {
	defer func() {
		s.mu.Lock()
		s.serving--
		if key != "" {
			delete(s.running, key)
		}
		s.mu.Unlock()
		cancel()
	}()
	if m.ID != nil {
		ctx = context.WithValue(ctx, requestIDKey{}, *m.ID)
	}
	res, err := s.handler(ctx, s, m.Method, m.Params)
	if m.ID == nil {
		return
	}
	var rpcErr *RPCError
	switch {
	case err == nil:
	case errors.Is(err, ErrMethodNotFound):
		rpcErr = &RPCError{Code: CodeMethodNotFound, Message: "method not found"}
	case errors.As(err, &rpcErr):
	default:
		rpcErr = &RPCError{Code: CodeServerError, Message: err.Error()}
	}
	_ = s.reply(*m.ID, res, rpcErr)
}

type requestIDKey struct{}

// RequestID is the id of the incoming request a handler serves, as text: a number as written, a string without its
// quotes; empty for a notification.
func RequestID(ctx context.Context) string {
	raw, ok := ctx.Value(requestIDKey{}).(json.RawMessage)
	if !ok {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	return string(raw)
}

func (s *Session) reply(id json.RawMessage, result any, rpcErr *RPCError) error {
	out := rpcMessage{JSONRPC: "2.0", ID: &id, Error: rpcErr}
	if rpcErr == nil {
		raw, err := json.Marshal(result)
		if err != nil {
			out.Error = &RPCError{Code: CodeServerError, Message: "result does not encode"}
		} else {
			out.Result = raw
		}
	}
	b, _ := json.Marshal(out)
	return s.sendCtrl(s.ctx, false, b)
}

// Request calls a method of the other side and decodes the result into result (nil — ignore it).
func (s *Session) Request(ctx context.Context, method string, params any, result any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan rpcMessage, 1)
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	idRaw := json.RawMessage(strconv.FormatUint(id, 10))
	b, _ := json.Marshal(rpcMessage{JSONRPC: "2.0", ID: &idRaw, Method: method, Params: raw})
	if err := s.sendCtrl(ctx, false, b); err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if result != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, result)
		}
		return nil
	case <-s.closed:
		return ErrClosed
	case <-ctx.Done():
		// nobody waits for the answer any more: the other side stops the work
		nctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		_ = s.Notify(nctx, CancelMethod, map[string]json.RawMessage{"id": idRaw})
		cancel()
		return ctx.Err()
	}
}

// Notify sends a notification: no answer comes.
func (s *Session) Notify(ctx context.Context, method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(rpcMessage{JSONRPC: "2.0", Method: method, Params: raw})
	return s.sendCtrl(ctx, false, b)
}
