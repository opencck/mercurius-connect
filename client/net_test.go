package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

// An echo server stands for an address only the machine sees.
func echo(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback")
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestAConnectionCarriesBytesBothWays(t *testing.T) {
	port := echo(t)
	server := sessions(t, shell.Policy{Network: []string{fmt.Sprintf("127.0.0.1:%d", port)}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Request(ctx, "net.dial", map[string]any{"host": "127.0.0.1", "port": port, "stream": 1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(ctx, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	_ = st.CloseWrite(ctx)
	var got []byte
	for {
		chunk, err := st.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, chunk...)
	}
	if string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
}

func TestADirectionOutsideThePolicyIsRefused(t *testing.T) {
	port := echo(t)
	server := sessions(t, shell.Policy{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := server.OpenStream(1); err != nil {
		t.Fatal(err)
	}
	err := server.Request(ctx, "net.dial", map[string]any{"host": "127.0.0.1", "port": port, "stream": 1}, nil)
	if err == nil {
		t.Fatal("an empty network list let a connection through")
	}
}
