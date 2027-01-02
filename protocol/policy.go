package protocol

import "fmt"

// Policy holds the link params: what the server names in the handshake (the field policy) and both sides then hold to.
//
// spec: brief/connections.md#связь-и-разрывы — the server sets the ping interval and the limits
type Policy struct {
	// Ping is how often the client pings, seconds.
	Ping int `json:"ping"`
	// Pong is how long the client waits for the answer to a ping, seconds.
	Pong int `json:"pong"`
	// Frame caps the payload of a data frame, bytes.
	Frame int `json:"frame"`
	// Window is the starting credit of every stream in each direction, bytes.
	Window int `json:"window"`
	// Streams caps the streams open at once on one connection.
	Streams int `json:"streams"`
}

// MaxText caps a text message after the handshake: JSON-RPC carries parameters, not data.
const MaxText = 1 << 20

// MaxWindow is the largest window a stream may have, of the link or of its own.
const MaxWindow = 16 << 20

// MaxPendingRequests caps requests of the other side waiting for our answer.
const MaxPendingRequests = 64

// DefaultPolicy: 256 KiB windows with frames eight times smaller, a ping every 25 s.
//
// ref: references/yamux/const.go@98ba9c9:L126-L129 (initialStreamWindow) — 256 KiB per stream
// ref: references/chisel/main.go@5ee6c74:L169 — keepalive 25 s, under the minute a proxy keeps a silent socket
func DefaultPolicy() Policy {
	return Policy{Ping: 25, Pong: 10, Frame: 32768, Window: 262144, Streams: 16}
}

// Validate refuses values a server could use to wear the client down: zero windows, frames over the text cap,
// thousands of streams.
func (p Policy) Validate() error {
	switch {
	case p.Ping < 5 || p.Ping > 300:
		return fmt.Errorf("policy: ping %d out of 5..300", p.Ping)
	case p.Pong < 1 || p.Pong > p.Ping:
		return fmt.Errorf("policy: pong %d out of 1..ping", p.Pong)
	case p.Frame < 1024 || p.Frame > MaxText:
		return fmt.Errorf("policy: frame %d out of 1 KiB..1 MiB", p.Frame)
	case p.Window < p.Frame || p.Window > MaxWindow:
		return fmt.Errorf("policy: window %d out of frame..16 MiB", p.Window)
	case p.Streams < 1 || p.Streams > 256:
		return fmt.Errorf("policy: streams %d out of 1..256", p.Streams)
	}
	return nil
}

// MaxRequestID caps a JSON-RPC id: an answer echoes it, so a long id would let the other side grow our answers.
const MaxRequestID = 64
