package client

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/opencck/mercurius-connect/protocol"
)

// wsConn is a WebSocket as the transport of the handshake and the session.
type wsConn struct {
	c *websocket.Conn
	// heard is when the last whole message came, in Unix nanoseconds
	heard atomic.Int64
}

// heardSince — a message came after t: the link is alive though a pong waits behind a transfer.
func (w *wsConn) heardSince(t time.Time) bool { return w.heard.Load() > t.UnixNano() }

// WrapConn gives a WebSocket the methods the handshake and the session need.
func WrapConn(c *websocket.Conn) protocol.Conn { return &wsConn{c: c} }

func (w *wsConn) WriteText(ctx context.Context, b []byte) error {
	return w.c.Write(ctx, websocket.MessageText, b)
}

func (w *wsConn) WriteBinary(ctx context.Context, b []byte) error {
	return w.c.Write(ctx, websocket.MessageBinary, b)
}

func (w *wsConn) Read(ctx context.Context) (bool, []byte, error) {
	t, b, err := w.c.Read(ctx)
	if err == nil {
		w.heard.Store(time.Now().UnixNano())
	}
	return t == websocket.MessageBinary, b, err
}

// ReadText reads a handshake message; a binary one there is a violation.
func (w *wsConn) ReadText(ctx context.Context) ([]byte, error) {
	t, b, err := w.c.Read(ctx)
	if err != nil {
		return nil, err
	}
	if t != websocket.MessageText {
		return nil, &protocol.ProtocolError{Reason: "binary_in_handshake"}
	}
	return b, nil
}

func (w *wsConn) Close(code int, reason string) error {
	return w.c.Close(websocket.StatusCode(code), reason)
}
