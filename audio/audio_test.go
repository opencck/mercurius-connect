package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
)

func TestWAVHeaderNamesTheOneFormat(t *testing.T) {
	pcm := make([]byte, BytesPerSecond)
	w := WAV(pcm)
	if len(w) != HeaderSize+len(pcm) {
		t.Fatalf("size %d", len(w))
	}
	if string(w[0:4]) != "RIFF" || string(w[8:12]) != "WAVE" || string(w[12:16]) != "fmt " || string(w[36:40]) != "data" {
		t.Fatalf("chunks %q", w[:40])
	}
	le := binary.LittleEndian
	if le.Uint32(w[4:]) != uint32(len(w)-8) || le.Uint16(w[20:]) != 1 || le.Uint16(w[22:]) != 1 ||
		le.Uint32(w[24:]) != SampleRate || le.Uint32(w[28:]) != BytesPerSecond || le.Uint16(w[32:]) != 2 ||
		le.Uint16(w[34:]) != 16 || le.Uint32(w[40:]) != uint32(len(pcm)) {
		t.Fatalf("header %v", w[:44])
	}
}

func TestLevelTellsSilenceFromSound(t *testing.T) {
	silent := make([]byte, 3200)
	peak, rms := Level(silent)
	if !math.IsInf(peak, -1) || !math.IsInf(rms, -1) {
		t.Fatalf("silence %v %v", peak, rms)
	}
	loud := make([]byte, 3200)
	for i := 0; i < len(loud); i += 2 {
		v := int16(16384)
		if i%4 == 0 {
			v = -16384
		}
		binary.LittleEndian.PutUint16(loud[i:], uint16(v))
	}
	peak, rms = Level(loud)
	if math.Abs(peak-(-6.02)) > 0.1 || math.Abs(rms-(-6.02)) > 0.1 {
		t.Fatalf("half scale %v %v", peak, rms)
	}
}

func TestSecondsAreBounded(t *testing.T) {
	for _, s := range []int{0, -1, MaxSeconds + 1} {
		if _, err := Bytes(s); err == nil {
			t.Fatalf("%d seconds taken", s)
		}
	}
	if n, err := Bytes(2); err != nil || n != 2*BytesPerSecond {
		t.Fatalf("2 s → %d %v", n, err)
	}
}

// a program prints raw samples; the recorder takes exactly the bytes of the seconds asked and no more
func TestACommandRecorderTakesTheSecondsAsked(t *testing.T) {
	var ran []string
	r := &commandRecorder{name: "fake", args: func(seconds int) []string { return []string{"fake", "-d"} },
		run: func(ctx context.Context, argv []string, limit int) ([]byte, error) {
			ran = argv
			return make([]byte, limit+100), nil
		}}
	pcm, err := r.Record(context.Background(), 1)
	if err != nil || len(pcm) != BytesPerSecond {
		t.Fatalf("%d %v", len(pcm), err)
	}
	if len(ran) != 2 || ran[0] != "fake" {
		t.Fatalf("argv %v", ran)
	}
}

func TestACommandRecorderThatGaveTooLittleFails(t *testing.T) {
	r := &commandRecorder{name: "fake", args: func(int) []string { return []string{"fake"} },
		run: func(ctx context.Context, argv []string, limit int) ([]byte, error) { return make([]byte, 100), nil }}
	if _, err := r.Record(context.Background(), 1); err == nil {
		t.Fatal("a short recording taken as whole")
	}
	r.run = func(ctx context.Context, argv []string, limit int) ([]byte, error) {
		return nil, errors.New("no device")
	}
	if _, err := r.Record(context.Background(), 1); err == nil {
		t.Fatal("a failure taken")
	}
}

// the first tool found on the path is used, in the order given
func TestPickTakesTheFirstToolFound(t *testing.T) {
	found := map[string]bool{"parecord": true, "pw-record": true}
	r := pick(func(name string) (string, error) {
		if found[name] {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}, linuxTools)
	if r == nil || r.Name() != "parecord" {
		t.Fatalf("%v", r)
	}
	if pick(func(string) (string, error) { return "", errors.New("none") }, linuxTools) != nil {
		t.Fatal("a recorder without tools")
	}
}
