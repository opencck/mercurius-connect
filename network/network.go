// Package network opens the TCP connections the agent asks for, only to the directions the user of the machine listed
// in policy.json. An empty list refuses everything: the server cannot widen it.
//
// spec: brief/connections.md#сеть-через-машину
package network

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

// DialTimeout of one connection.
const DialTimeout = 15 * time.Second

var name = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

type rule struct {
	host string     // a name, lower case, without the end dot; empty for an address or a network
	net  *net.IPNet // an address (a /32 or /128) or a network
	port int        // 0 — any
}

// Rules is the list of directions.
type Rules []rule

// Parse reads `host:port` entries: a name, an address or a network (IPv6 in brackets), a port or `*`.
func Parse(entries []string) (Rules, error) {
	var out Rules
	for _, e := range entries {
		host, port, err := net.SplitHostPort(strings.TrimSpace(e))
		if err != nil || host == "" {
			return nil, fmt.Errorf("network: %q is not host:port", e)
		}
		r := rule{}
		if port != "*" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("network: %q has a bad port", e)
			}
			r.port = n
		}
		switch {
		case strings.Contains(host, "/"):
			_, ipnet, err := net.ParseCIDR(host)
			if err != nil {
				return nil, fmt.Errorf("network: %q has a bad network", e)
			}
			r.net = ipnet
		case net.ParseIP(host) != nil:
			ip := net.ParseIP(host)
			bits := 128
			if ip.To4() != nil {
				ip, bits = ip.To4(), 32
			}
			r.net = &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
		default:
			h := normal(host)
			if !name.MatchString(h) {
				return nil, fmt.Errorf("network: %q has a bad host", e)
			}
			r.host = h
		}
		out = append(out, r)
	}
	return out, nil
}

func normal(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func (r rule) portFits(port int) bool { return r.port == 0 || r.port == port }

// byName — a rule names this very host.
func (rs Rules) byName(host string, port int) bool {
	h := normal(host)
	for _, r := range rs {
		if r.host != "" && r.host == h && r.portFits(port) {
			return true
		}
	}
	return false
}

func (rs Rules) addressAllowed(ip net.IP, port int) bool {
	for _, r := range rs {
		if r.net != nil && r.net.Contains(ip) && r.portFits(port) {
			return true
		}
	}
	return false
}

// Check refuses by the spelling alone: no rule may ever fit this host and port. Dial checks the address after
// resolving too.
func (rs Rules) Check(host string, port int) error {
	if port < 1 || port > 65535 {
		return &shell.Refused{Reason: "a bad port"}
	}
	if rs.byName(host, port) {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && rs.addressAllowed(ip, port) {
		return nil
	}
	if net.ParseIP(host) == nil {
		for _, r := range rs {
			if r.net != nil && r.portFits(port) {
				return nil // a name may resolve into a listed network: Dial decides
			}
		}
	}
	return &shell.Refused{Reason: "this direction is not in the network list of policy.json"}
}

// Dial connects to host:port when a rule lets it: a name rule — to any address of the name; a network rule — only
// to an address inside it, after resolving on this machine.
func (rs Rules) Dial(ctx context.Context, host string, port int) (net.Conn, error) {
	if err := rs.Check(host, port); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	var d net.Dialer
	if rs.byName(host, port) {
		return d.DialContext(ctx, "tcp", net.JoinHostPort(normal(host), strconv.Itoa(port)))
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if rs.addressAllowed(a.IP, port) {
			return d.DialContext(ctx, "tcp", net.JoinHostPort(a.IP.String(), strconv.Itoa(port)))
		}
	}
	return nil, &shell.Refused{Reason: "the name resolves outside the networks of policy.json"}
}
