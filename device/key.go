// Package device is the identity of a device: its ECDSA P-256 key, and the handshake that proves the keys of both
// the device and the server before anything else goes over the connection.
//
// spec: brief/connections.md#рукопожатие-и-опознание-устройства
package device

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Key is the private key of the device. It is made on the device and never leaves it.
type Key struct {
	private *ecdsa.PrivateKey
}

// GenerateKey makes a new P-256 key.
func GenerateKey() (*Key, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Key{private: k}, nil
}

// ParseKey reads a PKCS#8 PEM private key; only P-256 is accepted.
func ParseKey(pemBytes []byte) (*Key, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("device key: not a PKCS#8 PEM private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("device key: %w", err)
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("device key: not a P-256 key")
	}
	return &Key{private: ec}, nil
}

// LoadKey reads the key file.
func LoadKey(path string) (*Key, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseKey(b)
}

// Save writes the key readable by its owner only: the folder 0700, the file 0600, replaced in one rename.
func (k *Key) Save(path string) error {
	der, err := x509.MarshalPKCS8PrivateKey(k.private)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// PublicPEM is the public key in SPKI PEM, the form PHP's OpenSSL gives.
func (k *Key) PublicPEM() string {
	der, _ := x509.MarshalPKIXPublicKey(&k.private.PublicKey)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// Fingerprint is "SHA256:" and the hex of the DER public key.
func (k *Key) Fingerprint() string {
	der, _ := x509.MarshalPKIXPublicKey(&k.private.PublicKey)
	return fingerprint(der)
}

// Sign returns base64 of the DER signature over SHA-256 of data — what openssl_verify takes.
func (k *Key) Sign(data string) (string, error) {
	sum := sha256.Sum256([]byte(data))
	sig, err := ecdsa.SignASN1(rand.Reader, k.private, sum[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

func publicKey(publicPEM string) (*ecdsa.PublicKey, []byte, error) {
	block, _ := pem.Decode([]byte(publicPEM))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, nil, errors.New("not a PEM public key")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ec, ok := k.(*ecdsa.PublicKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, nil, errors.New("not a P-256 key")
	}
	return ec, block.Bytes, nil
}

// Verify checks a base64 DER signature of data under a SPKI PEM key.
func Verify(publicPEM, data, signature string) bool {
	k, _, err := publicKey(publicPEM)
	if err != nil {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(data))
	return ecdsa.VerifyASN1(k, sum[:], sig)
}

// FingerprintOf is the fingerprint of a SPKI PEM P-256 key.
//
// As AgentIdentity::fingerprintOf in opencck/mercurius-peer: the same form, so the server compares them as strings
func FingerprintOf(publicPEM string) (string, error) {
	_, der, err := publicKey(publicPEM)
	if err != nil {
		return "", err
	}
	return fingerprint(der), nil
}

func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return "SHA256:" + hex.EncodeToString(sum[:])
}

// Audience is the address of the server in one spelling: ws and wss are http and https, the host in lower case, a
// port only when it is not the default. A signature names it, so an answer given to one server is no good at another.
//
// As AgentIdentity::audience in opencck/mercurius-peer: the same rule on the server side
func Audience(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := "https"
	if s := strings.ToLower(u.Scheme); s == "ws" || s == "http" {
		scheme = "http"
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // an IPv6 literal keeps its brackets, as PHP's parse_url gives it
	}
	port := u.Port()
	if port == "" || (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + port
}
