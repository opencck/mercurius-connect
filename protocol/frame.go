// Package protocol is the wire protocol between a device and a Mercurius server: binary frames of streams with a
// credit window, and a session that carries JSON-RPC in text messages next to them over one WebSocket.
//
// spec: brief/connections.md#кадры-и-потоки — control in JSON-RPC, data in binary frames of streams
package protocol

import (
	"encoding/binary"
	"fmt"
)

const (
	// TypeData carries bytes of a stream; FIN or RST may end it.
	TypeData byte = 0x01
	// TypeCredit widens the sender's window of a stream by a delta.
	TypeCredit byte = 0x02

	// FlagFin: the sender writes no more to the stream; reading goes on.
	FlagFin byte = 0x01
	// FlagRst: the stream is dropped at once; the payload is the reason.
	FlagRst byte = 0x02

	// HeaderSize is type, flags and the stream number. There is no length: one frame is one WebSocket message.
	HeaderSize = 6
	// MaxResetReason bounds the reason of a reset.
	MaxResetReason = 64
)

// ProtocolError is a frame the other side should never have sent; the connection closes with code 4002.
type ProtocolError struct {
	Reason string
}

func (e *ProtocolError) Error() string { return "protocol error: " + e.Reason }

func violation(reason string) error { return &ProtocolError{Reason: reason} }

// Frame is one binary message.
type Frame struct {
	Type    byte
	Flags   byte
	Stream  uint32
	Payload []byte
}

// CreditFrame widens the window of a stream by delta bytes.
func CreditFrame(stream, delta uint32) Frame {
	p := make([]byte, 4)
	binary.BigEndian.PutUint32(p, delta)
	return Frame{Type: TypeCredit, Stream: stream, Payload: p}
}

// ResetFrame drops a stream with a reason. The reason is made printable ASCII of at most 64 bytes, the way the other
// side checks it: a bad reason would close the whole connection, not just the stream.
func ResetFrame(stream uint32, reason string) Frame {
	b := make([]byte, 0, MaxResetReason)
	for i := 0; i < len(reason) && len(b) < MaxResetReason; i++ {
		if c := reason[i]; c >= 0x21 && c <= 0x7e {
			b = append(b, c)
		} else {
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		b = []byte("reset")
	}
	return Frame{Type: TypeData, Flags: FlagRst, Stream: stream, Payload: b}
}

// Credit is the delta of a credit frame.
func (f Frame) Credit() (uint32, error) {
	if f.Type != TypeCredit || len(f.Payload) != 4 {
		return 0, fmt.Errorf("not a credit frame")
	}
	return binary.BigEndian.Uint32(f.Payload), nil
}

// EncodeFrame lays out the header and the payload.
func EncodeFrame(f Frame) []byte {
	b := make([]byte, HeaderSize+len(f.Payload))
	b[0] = f.Type
	b[1] = f.Flags
	binary.BigEndian.PutUint32(b[2:6], f.Stream)
	copy(b[HeaderSize:], f.Payload)
	return b
}

// DecodeFrame checks every field: anything the protocol does not define is a violation, not something to guess.
//
// ref: references/yamux/session.go@98ba9c9:L568-L571 (handleStreamMessage) — an unknown type ends the session;
// unlike yamux there is no length field and the data frame has its own cap, far below the window.
func DecodeFrame(b []byte, maxData int) (Frame, error) {
	if len(b) < HeaderSize {
		return Frame{}, violation("short")
	}
	f := Frame{Type: b[0], Flags: b[1], Stream: binary.BigEndian.Uint32(b[2:6]), Payload: b[HeaderSize:]}
	switch f.Type {
	case TypeData:
		if f.Flags&^(FlagFin|FlagRst) != 0 || f.Flags == FlagFin|FlagRst {
			return Frame{}, violation("flags")
		}
	case TypeCredit:
		if f.Flags != 0 {
			return Frame{}, violation("credit_flags")
		}
	default:
		return Frame{}, violation("type")
	}
	if f.Stream == 0 {
		return Frame{}, violation("stream")
	}
	if f.Type == TypeCredit {
		if len(f.Payload) != 4 {
			return Frame{}, violation("credit_size")
		}
		if binary.BigEndian.Uint32(f.Payload) == 0 {
			return Frame{}, violation("credit_zero")
		}
		return f, nil
	}
	if f.Flags&FlagRst != 0 {
		if len(f.Payload) > MaxResetReason {
			return Frame{}, violation("rst_reason")
		}
		for _, c := range f.Payload {
			if c < 0x21 || c > 0x7e {
				return Frame{}, violation("rst_reason")
			}
		}
		return f, nil
	}
	if len(f.Payload) > maxData {
		return Frame{}, violation("too_big")
	}
	return f, nil
}
