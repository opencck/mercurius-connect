package device

import (
	"encoding/json"
	"os"
	"testing"
)

// Vectors is the shared handshake sample: both sides check the same strings, fingerprints and signatures.
type Vectors struct {
	About             string            `json:"about"`
	Audience          string            `json:"audience"`
	Audiences         map[string]string `json:"audiences"`
	ClientPublic      string            `json:"client_public"`
	ClientFingerprint string            `json:"client_fingerprint"`
	ServerPrivate     string            `json:"server_private_test_only"`
	ServerPublic      string            `json:"server_public"`
	ServerFingerprint string            `json:"server_fingerprint"`
	ClientNonce       string            `json:"client_nonce"`
	ServerNonce       string            `json:"server_nonce"`
	ServerData        string            `json:"server_data"`
	ClientData        string            `json:"client_data"`
	ServerSignature   string            `json:"server_signature"`
	ClientSignature   string            `json:"client_signature"`
}

func TestVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/handshake.json")
	if err != nil {
		t.Fatal(err)
	}
	var v Vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for in, want := range v.Audiences {
		if got := Audience(in); got != want {
			t.Errorf("Audience(%q) = %q, want %q", in, got, want)
		}
	}
	if fp, err := FingerprintOf(v.ClientPublic); err != nil || fp != v.ClientFingerprint {
		t.Fatalf("client fingerprint %s %v", fp, err)
	}
	if fp, err := FingerprintOf(v.ServerPublic); err != nil || fp != v.ServerFingerprint {
		t.Fatalf("server fingerprint %s %v", fp, err)
	}
	if got := ServerData(v.Audience, v.ClientNonce, v.ServerNonce, v.ClientFingerprint); got != v.ServerData {
		t.Fatalf("server data %q", got)
	}
	if got := ClientData(v.Audience, v.ServerNonce, v.ClientNonce, v.ServerFingerprint); got != v.ClientData {
		t.Fatalf("client data %q", got)
	}
	if !Verify(v.ServerPublic, v.ServerData, v.ServerSignature) {
		t.Fatal("server signature")
	}
	if !Verify(v.ClientPublic, v.ClientData, v.ClientSignature) {
		t.Fatal("client signature")
	}
	if Verify(v.ServerPublic, v.ServerData+"x", v.ServerSignature) || Verify(v.ClientPublic, v.ServerData, v.ClientSignature) {
		t.Fatal("a changed string or another key passed")
	}
	k, err := ParseKey([]byte(v.ServerPrivate))
	if err != nil || k.Fingerprint() != v.ServerFingerprint {
		t.Fatalf("server test key: %v", err)
	}
}
