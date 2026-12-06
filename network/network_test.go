package network

import (
	"context"
	"net"
	"testing"
)

func TestParseRules(t *testing.T) {
	good := []string{"db.corp:5432", "10.0.0.5:22", "10.0.0.0/8:*", "[fd00::1]:443", "[fd00::/8]:80", "Example.COM.:443"}
	if _, err := Parse(good); err != nil {
		t.Fatalf("good rules refused: %v", err)
	}
	for _, bad := range []string{"db.corp", "db.corp:0", "db.corp:70000", ":22", "a b:22", "*:22", "10.0.0.0/33:22"} {
		if _, err := Parse([]string{bad}); err == nil {
			t.Errorf("bad rule %q accepted", bad)
		}
	}
}

func TestNothingIsAllowedByDefault(t *testing.T) {
	rules, _ := Parse(nil)
	if err := rules.Check("db.corp", 5432); err == nil {
		t.Fatal("an empty list let a connection through")
	}
}

func TestNamesMatchExactlyIgnoringCaseAndTheEndDot(t *testing.T) {
	rules, _ := Parse([]string{"db.corp:5432"})
	if err := rules.Check("DB.corp.", 5432); err != nil {
		t.Fatalf("the same name refused: %v", err)
	}
	for _, c := range []struct {
		host string
		port int
	}{{"db.corp", 5433}, {"x.db.corp", 5432}, {"db.corp.evil", 5432}} {
		if err := rules.Check(c.host, c.port); err == nil {
			t.Errorf("%s:%d let through", c.host, c.port)
		}
	}
}

func TestNetworksMatchTheAddress(t *testing.T) {
	rules, _ := Parse([]string{"10.0.0.0/8:*"})
	if !rules.addressAllowed(net.ParseIP("10.1.2.3"), 22) {
		t.Fatal("an address inside the network refused")
	}
	if rules.addressAllowed(net.ParseIP("192.168.1.1"), 22) {
		t.Fatal("an address outside the network let through")
	}
}

func TestANameAllowedOnlyByANetworkMustResolveInsideIt(t *testing.T) {
	rules, _ := Parse([]string{"127.0.0.0/8:*"})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback")
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	conn, err := rules.Dial(context.Background(), "localhost", port)
	if err != nil {
		t.Fatalf("localhost inside 127/8 refused: %v", err)
	}
	conn.Close()
	strict, _ := Parse([]string{"10.0.0.0/8:*"})
	if _, err := strict.Dial(context.Background(), "localhost", port); err == nil {
		t.Fatal("localhost resolved outside 10/8 let through")
	}
}
