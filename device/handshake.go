package device

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/opencck/mercurius-connect/protocol"
)

// Version is the protocol version this client speaks.
const Version = 1

// Subprotocol is the WebSocket subprotocol; a server without it is refused before anything is parsed.
const Subprotocol = "mercurius-device.1"

// MaxHandshakeMessage caps a message before "ready": nobody is known yet, so nobody gets room.
const MaxHandshakeMessage = 16 << 10

var (
	// ErrInstanceKey: the instance holds another key than the one in the connect command.
	ErrInstanceKey = errors.New("server key mismatch: this is not the server you were told to connect to")
	// ErrServerSignature: the server did not prove its key.
	ErrServerSignature = errors.New("server signature does not verify")
	// ErrVersion: no common protocol version.
	ErrVersion = errors.New("protocol version not supported")
	// ErrTooBig: a handshake message over MaxHandshakeMessage.
	ErrTooBig = errors.New("handshake message too big")
)

// Info names the device in the owner's list.
type Info struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	Host string `json:"host"`
	User string `json:"user"`
}

// Range is a span of protocol versions.
type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Hello opens the handshake.
type Hello struct {
	Type         string   `json:"type"`
	Protocol     Range    `json:"protocol"`
	Client       string   `json:"client"`
	Role         string   `json:"role"`
	Key          string   `json:"key"`
	Nonce        string   `json:"nonce"`
	Info         Info     `json:"info"`
	Capabilities []string `json:"capabilities"`
	Enroll       string   `json:"enroll,omitempty"`
	// Dir is the working folder of the machine, and Projects the folder of a project by its number: for the server
	// to show and to start in by default; what may be done there the client decides.
	//
	// spec: brief/connections.md#рабочий-каталог-машины
	Dir      string            `json:"dir,omitempty"`
	Projects map[string]string `json:"projects,omitempty"`
}

// Challenge is the server's proof of its key and its link params.
type Challenge struct {
	Type      string          `json:"type"`
	Protocol  int             `json:"protocol"`
	Key       string          `json:"key"`
	Nonce     string          `json:"nonce"`
	Signature string          `json:"signature"`
	Policy    protocol.Policy `json:"policy"`
}

// Auth is the device's proof of its key.
type Auth struct {
	Type      string `json:"type"`
	Signature string `json:"signature"`
}

// Ready ends a handshake that passed.
type Ready struct {
	Type   string `json:"type"`
	Device string `json:"device"`
	Name   string `json:"name"`
	// Status is "pending" while the device waits for the owner of the agent to allow it; empty or "active" otherwise.
	Status string `json:"status,omitempty"`
	// Release the agent expects this machine to run: its version and the SHA-256 of the binary of this system.
	Release *ReleaseOffer `json:"release,omitempty"`
}

// ReleaseOffer is the version of the client the agent names and the hash of its binary.
type ReleaseOffer struct {
	Version string `json:"version"`
	Sha256  string `json:"sha256"`
}

// Denied ends a handshake that did not; it is also the error ClientHandshake returns for it.
type Denied struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (d *Denied) Error() string { return "denied (" + d.Code + "): " + d.Message }

// TextConn carries the text messages of the handshake.
type TextConn interface {
	WriteText(ctx context.Context, b []byte) error
	ReadText(ctx context.Context) ([]byte, error)
}

// ServerData is what the server signs: both random numbers and the device's fingerprint, so the signature serves
// this connection to this device only.
//
// As AgentIdentity::wsServerData in opencck/mercurius-peer: the same shape, its own prefix
func ServerData(audience, clientNonce, serverNonce, clientFingerprint string) string {
	return strings.Join([]string{"mercurius-device-server", audience, clientNonce, serverNonce, clientFingerprint}, "\n")
}

// ClientData is what the device signs: the server's random number first — the phrase it proves its key on.
func ClientData(audience, serverNonce, clientNonce, serverFingerprint string) string {
	return strings.Join([]string{"mercurius-device-client", audience, serverNonce, clientNonce, serverFingerprint}, "\n")
}

func nonce() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func validNonce(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

func read(ctx context.Context, c TextConn) (map[string]json.RawMessage, []byte, error) {
	raw, err := c.ReadText(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > MaxHandshakeMessage {
		return nil, nil, ErrTooBig
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, fmt.Errorf("handshake: %w", err)
	}
	return m, raw, nil
}

func typeOf(m map[string]json.RawMessage) string {
	var t string
	_ = json.Unmarshal(m["type"], &t)
	return t
}

func denied(raw []byte) error {
	d := &Denied{}
	if err := json.Unmarshal(raw, d); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	return d
}

// ClientHandshake proves both keys: the server must hold the key named in the connect command (serverFingerprint)
// and sign this connection, and only then does the device sign the server's number. Nothing about the device's
// work goes over the connection before "ready".
//
// spec: brief/connections.md#рукопожатие-и-опознание-устройства
// As A2aSocket::open in opencck/mercurius-peer: hello, challenge, auth, ready; here the instance key is pinned in advance
func ClientHandshake(ctx context.Context, c TextConn, k *Key, h Hello, audience, serverFingerprint string) (Ready, protocol.Policy, error) {
	n, err := nonce()
	if err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	h.Type, h.Key, h.Nonce = "hello", k.PublicPEM(), n
	h.Protocol = Range{Min: Version, Max: Version}
	out, _ := json.Marshal(h)
	if err := c.WriteText(ctx, out); err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	m, raw, err := read(ctx, c)
	if err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	switch typeOf(m) {
	case "denied":
		return Ready{}, protocol.Policy{}, denied(raw)
	case "challenge":
	default:
		return Ready{}, protocol.Policy{}, errors.New("handshake: expected challenge")
	}
	var ch Challenge
	if err := json.Unmarshal(raw, &ch); err != nil {
		return Ready{}, protocol.Policy{}, fmt.Errorf("handshake: %w", err)
	}
	if ch.Protocol != Version {
		return Ready{}, protocol.Policy{}, ErrVersion
	}
	fp, err := FingerprintOf(ch.Key)
	if err != nil || fp != serverFingerprint {
		return Ready{}, protocol.Policy{}, ErrInstanceKey
	}
	if !validNonce(ch.Nonce) || !Verify(ch.Key, ServerData(audience, h.Nonce, ch.Nonce, k.Fingerprint()), ch.Signature) {
		return Ready{}, protocol.Policy{}, ErrServerSignature
	}
	if err := ch.Policy.Validate(); err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	sig, err := k.Sign(ClientData(audience, ch.Nonce, h.Nonce, serverFingerprint))
	if err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	out, _ = json.Marshal(Auth{Type: "auth", Signature: sig})
	if err := c.WriteText(ctx, out); err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	m, raw, err = read(ctx, c)
	if err != nil {
		return Ready{}, protocol.Policy{}, err
	}
	switch typeOf(m) {
	case "ready":
		var r Ready
		if err := json.Unmarshal(raw, &r); err != nil {
			return Ready{}, protocol.Policy{}, fmt.Errorf("handshake: %w", err)
		}
		return r, ch.Policy, nil
	case "denied":
		return Ready{}, protocol.Policy{}, denied(raw)
	}
	return Ready{}, protocol.Policy{}, errors.New("handshake: expected ready or denied")
}
