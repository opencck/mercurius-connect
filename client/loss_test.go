package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/coder/websocket"

	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// spec: brief/connections.md#причина-потери-связи
func TestALossIsNamedByAWordOfTheList(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for want, err := range map[string]error{
		"silent":   fmt.Errorf("%w: %v", ErrSilent, refused),
		"network":  fmt.Errorf("dial: %w", refused),
		"closed":   fmt.Errorf("read: %w", websocket.CloseError{Code: websocket.StatusNormalClosure}),
		"ping":     websocket.CloseError{Code: websocket.StatusPolicyViolation},
		"replaced": &device.Denied{Code: "linked"},
		"protocol": websocket.CloseError{Code: protocol.CloseProtocol},
		"refused":  device.ErrVersion,
		"stopped":  context.Canceled,
		"unknown":  errors.New("something at 10.0.0.1"),
	} {
		if got := LossReason(err); got != want {
			t.Errorf("%v: %s, not %s", err, got, want)
		}
	}
	if got := LossReason(context.DeadlineExceeded); got != "network" {
		t.Errorf("a timeout: %s", got)
	}
	if got := LossReason(&device.Denied{Code: "revoked"}); got != "refused" {
		t.Errorf("revoked: %s", got)
	}
}

func TestCapabilitiesNameTheFilesAndFitTheLimit(t *testing.T) {
	ex := NewExec(shell.Policy{}, nil)
	ex.Work, ex.Admin = t.TempDir(), true
	got := ex.Capabilities()
	seen := map[string]bool{}
	for _, c := range got {
		seen[c] = true
		if len(c) > 32 {
			t.Errorf("%s is too long for the hello", c)
		}
	}
	for _, c := range []string{"files.root", "files.window", "files.resume", "files.expect", "exec.long", "exec.folder", "exec.keep"} {
		if !seen[c] {
			t.Errorf("%s is not named", c)
		}
	}
	// net, screen, audio, watch and two sounds may come on top
	if len(got)+6 > 32 {
		t.Errorf("%d capabilities: the server takes 32", len(got))
	}
}
