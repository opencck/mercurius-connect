package client

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/coder/websocket"

	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/protocol"
)

// LinkEvent is what happened to the link, for link.log: the person sees one word, the rest is there.
//
// spec: brief/connections.md#причина-потери-связи
type LinkEvent struct {
	// Kind: lost, back, attempt (one that failed), sleep (the clock jumped), slow (a late answer to a ping)
	Kind   string
	Reason string
	// Detail is the error as it is, with addresses; it stays on this machine
	Detail string
	// Close is true while the link is watched closely
	Close bool
	// Age of the link that was lost; Gap — how long there was none, or how far the clock jumped; Pong — the late answer
	Age, Gap, Pong time.Duration
	Attempt        int
}

// LossReason names the end of a link by a word of a closed list: silent, network, closed, ping, replaced, protocol, refused,
// stopped, unknown.
func LossReason(err error) string {
	var denied *device.Denied
	var netErr net.Error
	var op *net.OpError
	switch {
	case err == nil:
		return "closed"
	case errors.Is(err, ErrSilent):
		return "silent"
	case errors.As(err, &denied):
		if denied.Code == "linked" {
			return "replaced"
		}
		return "refused"
	case errors.Is(err, device.ErrVersion), errors.Is(err, device.ErrInstanceKey), errors.Is(err, device.ErrServerSignature):
		return "refused"
	case errors.Is(err, context.Canceled):
		return "stopped"
	}
	switch websocket.CloseStatus(err) {
	case websocket.StatusPolicyViolation:
		return "ping"
	case protocol.CloseLinked:
		return "replaced"
	case protocol.CloseProtocol:
		return "protocol"
	case -1:
		// no close frame came
	default:
		return "closed"
	}
	if errors.As(err, &op) || errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) {
		return "network"
	}
	var broken *protocol.ProtocolError
	if errors.As(err, &broken) {
		return "protocol"
	}
	return "unknown"
}
