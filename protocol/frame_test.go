package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

type frameCase struct {
	Name       string `json:"name"`
	Hex        string `json:"hex"`
	Valid      bool   `json:"valid"`
	Type       byte   `json:"type"`
	Flags      byte   `json:"flags"`
	Stream     uint32 `json:"stream"`
	PayloadHex string `json:"payload_hex"`
	Delta      uint32 `json:"delta"`
	Reason     string `json:"reason"`
	MaxData    int    `json:"max_data"`
}

func loadFrameCases(t *testing.T) ([]frameCase, int) {
	t.Helper()
	raw, err := os.ReadFile("testdata/frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MaxData int         `json:"max_data"`
		Cases   []frameCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Cases, doc.MaxData
}

func TestFramesFixture(t *testing.T) {
	cases, defaultMax := loadFrameCases(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			raw, err := hex.DecodeString(c.Hex)
			if err != nil {
				t.Fatal(err)
			}
			max := defaultMax
			if c.MaxData > 0 {
				max = c.MaxData
			}
			f, err := DecodeFrame(raw, max)
			if !c.Valid {
				var pe *ProtocolError
				if !errors.As(err, &pe) {
					t.Fatalf("want ProtocolError %q, got %v", c.Reason, err)
				}
				if pe.Reason != c.Reason {
					t.Fatalf("want reason %q, got %q", c.Reason, pe.Reason)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			payload, _ := hex.DecodeString(c.PayloadHex)
			if f.Type != c.Type || f.Flags != c.Flags || f.Stream != c.Stream || !bytes.Equal(f.Payload, payload) {
				t.Fatalf("decoded %+v", f)
			}
			if got := hex.EncodeToString(EncodeFrame(f)); got != c.Hex {
				t.Fatalf("encode: want %s, got %s", c.Hex, got)
			}
			if c.Type == TypeCredit {
				d, err := f.Credit()
				if err != nil || d != c.Delta {
					t.Fatalf("credit: %d %v", d, err)
				}
				if got := hex.EncodeToString(EncodeFrame(CreditFrame(c.Stream, c.Delta))); got != c.Hex {
					t.Fatalf("CreditFrame: %s", got)
				}
			}
		})
	}
}
