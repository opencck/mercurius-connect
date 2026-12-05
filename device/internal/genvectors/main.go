// Command genvectors writes device/testdata/handshake.json: two fresh test keys, fixed random numbers and both
// signatures, so the PHP side can check it computes the same strings and accepts signatures made here.
//
// Run from the repository root: go run ./device/internal/genvectors > device/testdata/handshake.json
package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"

	"github.com/opencck/mercurius-connect/device"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func main() {
	client := must(device.GenerateKey())
	server := must(device.GenerateKey())
	dir := must(os.MkdirTemp("", "genvectors"))
	defer os.RemoveAll(dir)
	path := dir + "/server.key"
	if err := server.Save(path); err != nil {
		panic(err)
	}
	serverPEM := string(must(os.ReadFile(path)))
	// the PEM is re-encoded to be sure it parses as written
	block, _ := pem.Decode([]byte(serverPEM))
	_ = must(x509.ParsePKCS8PrivateKey(block.Bytes))

	audience := "https://agent.example"
	clientNonce := "Y2xpZW50LW5vbmNlLWZvci10aGUtdGVzdC12ZWN0b3I="
	serverNonce := "c2VydmVyLW5vbmNlLWZvci10aGUtdGVzdC12ZWN0b3I="
	serverData := device.ServerData(audience, clientNonce, serverNonce, client.Fingerprint())
	clientData := device.ClientData(audience, serverNonce, clientNonce, server.Fingerprint())
	v := map[string]any{
		"about":                    "Handshake vectors of the mercurius-device protocol. The keys are throwaway test keys.",
		"audience":                 audience,
		"audiences":                map[string]string{"wss://Host.Example:443/x": "https://host.example", "ws://a:8080": "http://a:8080", "https://a": "https://a", "http://a:80/": "http://a", "https://a:8443": "https://a:8443", "https://[::1]:8443/x": "https://[::1]:8443", "wss://[FE80::1]": "https://[fe80::1]"},
		"client_public":            client.PublicPEM(),
		"client_fingerprint":       client.Fingerprint(),
		"server_private_test_only": serverPEM,
		"server_public":            server.PublicPEM(),
		"server_fingerprint":       server.Fingerprint(),
		"client_nonce":             clientNonce,
		"server_nonce":             serverNonce,
		"server_data":              serverData,
		"client_data":              clientData,
		"server_signature":         must(server.Sign(serverData)),
		"client_signature":         must(client.Sign(clientData)),
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
}
