package device

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
)

const testAudience = "https://agent.example"

// pipeConn is one side of a text conversation held in memory.
type pipeConn struct {
	in  chan []byte
	out chan []byte
}

func (p *pipeConn) WriteText(ctx context.Context, b []byte) error {
	select {
	case p.out <- b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *pipeConn) ReadText(ctx context.Context) ([]byte, error) {
	select {
	case b := <-p.in:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newPipe() (*pipeConn, *pipeConn) {
	a, b := make(chan []byte, 4), make(chan []byte, 4)
	return &pipeConn{in: a, out: b}, &pipeConn{in: b, out: a}
}

// fakeServer answers one handshake the way a server would, with knobs to break it.
type fakeServer struct {
	key        *Key
	signWith   *Key
	protocol   int
	deny       *Denied
	denyAtOnce bool
	pad        int
	gotAuth    chan Auth
}

func (s *fakeServer) serve(t *testing.T, c *pipeConn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := c.ReadText(ctx)
	if err != nil {
		return
	}
	var h Hello
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Error(err)
		return
	}
	if s.denyAtOnce {
		b, _ := json.Marshal(s.deny)
		_ = c.WriteText(ctx, b)
		return
	}
	clientFP, err := FingerprintOf(h.Key)
	if err != nil {
		t.Error(err)
		return
	}
	nonce := base64.StdEncoding.EncodeToString(make([]byte, 32))
	signer := s.key
	if s.signWith != nil {
		signer = s.signWith
	}
	sig, _ := signer.Sign(ServerData(testAudience, h.Nonce, nonce, clientFP))
	ch := Challenge{Type: "challenge", Protocol: s.protocol, Key: s.key.PublicPEM(), Nonce: nonce, Signature: sig,
		Policy: protocol.DefaultPolicy()}
	b, _ := json.Marshal(ch)
	if s.pad > 0 {
		b = append(b[:len(b)-1], []byte(`,"pad":"`+strings.Repeat("x", s.pad)+`"}`)...)
	}
	_ = c.WriteText(ctx, b)
	raw, err = c.ReadText(ctx)
	if err != nil {
		return
	}
	var a Auth
	_ = json.Unmarshal(raw, &a)
	if s.gotAuth != nil {
		s.gotAuth <- a
	}
	if !Verify(h.Key, ClientData(testAudience, nonce, h.Nonce, s.key.Fingerprint()), a.Signature) {
		b, _ = json.Marshal(Denied{Type: "denied", Code: "auth", Message: "bad signature"})
		_ = c.WriteText(ctx, b)
		return
	}
	if s.deny != nil {
		b, _ = json.Marshal(s.deny)
	} else {
		b, _ = json.Marshal(Ready{Type: "ready", Device: "d1", Name: "laptop"})
	}
	_ = c.WriteText(ctx, b)
}

func handshake(t *testing.T, s *fakeServer, serverFP string, timeout time.Duration) (Ready, error) {
	t.Helper()
	client, server := newPipe()
	go s.serve(t, server)
	k, _ := GenerateKey()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r, _, err := ClientHandshake(ctx, client, k, Hello{Role: "machine", Client: "mercurius-connect/test"}, testAudience, serverFP)
	return r, err
}

func TestClientHandshake(t *testing.T) {
	instanceKey, _ := GenerateKey()
	t.Run("ready", func(t *testing.T) {
		s := &fakeServer{key: instanceKey, protocol: 1, gotAuth: make(chan Auth, 1)}
		r, err := handshake(t, s, instanceKey.Fingerprint(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if r.Device != "d1" || r.Name != "laptop" {
			t.Fatalf("ready %+v", r)
		}
	})
	t.Run("server key mismatch sends no auth", func(t *testing.T) {
		other, _ := GenerateKey()
		s := &fakeServer{key: other, protocol: 1, gotAuth: make(chan Auth, 1)}
		_, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second)
		if !errors.Is(err, ErrInstanceKey) {
			t.Fatalf("want ErrInstanceKey, got %v", err)
		}
		select {
		case <-s.gotAuth:
			t.Fatal("auth sent to an unknown server")
		case <-time.After(100 * time.Millisecond):
		}
	})
	t.Run("bad server signature", func(t *testing.T) {
		other, _ := GenerateKey()
		s := &fakeServer{key: instanceKey, signWith: other, protocol: 1}
		if _, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second); !errors.Is(err, ErrServerSignature) {
			t.Fatalf("want ErrServerSignature, got %v", err)
		}
	})
	t.Run("denied", func(t *testing.T) {
		s := &fakeServer{key: instanceKey, protocol: 1, deny: &Denied{Type: "denied", Code: "revoked", Message: "machine revoked"}}
		_, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second)
		var d *Denied
		if !errors.As(err, &d) || d.Code != "revoked" {
			t.Fatalf("want Denied revoked, got %v", err)
		}
	})
	t.Run("denied at once", func(t *testing.T) {
		s := &fakeServer{key: instanceKey, denyAtOnce: true, deny: &Denied{Type: "denied", Code: "enroll", Message: "code expired"}}
		_, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second)
		var d *Denied
		if !errors.As(err, &d) || d.Code != "enroll" {
			t.Fatalf("want Denied enroll, got %v", err)
		}
	})
	t.Run("version", func(t *testing.T) {
		s := &fakeServer{key: instanceKey, protocol: 2}
		if _, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second); !errors.Is(err, ErrVersion) {
			t.Fatalf("want ErrVersion, got %v", err)
		}
	})
	t.Run("oversized challenge", func(t *testing.T) {
		s := &fakeServer{key: instanceKey, protocol: 1, pad: MaxHandshakeMessage}
		if _, err := handshake(t, s, instanceKey.Fingerprint(), 2*time.Second); !errors.Is(err, ErrTooBig) {
			t.Fatalf("want ErrTooBig, got %v", err)
		}
	})
	t.Run("silence", func(t *testing.T) {
		client, _ := newPipe()
		k, _ := GenerateKey()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, _, err := ClientHandshake(ctx, client, k, Hello{Role: "machine"}, testAudience, instanceKey.Fingerprint()); err == nil {
			t.Fatal("silence passed")
		}
	})
}

// Anything but the handshake before "ready" is refused, not parsed.
func TestHandshakeRefusesOtherMessages(t *testing.T) {
	instanceKey, _ := GenerateKey()
	for name, msg := range map[string]string{
		"json-rpc instead of challenge": `{"jsonrpc":"2.0","id":1,"method":"exec"}`,
		"ready without challenge":       `{"type":"ready","device":"d","name":"n"}`,
	} {
		t.Run(name, func(t *testing.T) {
			client, server := newPipe()
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_, _ = server.ReadText(ctx)
				_ = server.WriteText(ctx, []byte(msg))
			}()
			k, _ := GenerateKey()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if _, _, err := ClientHandshake(ctx, client, k, Hello{Role: "machine"}, testAudience, instanceKey.Fingerprint()); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
