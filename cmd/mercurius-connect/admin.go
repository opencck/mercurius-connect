package main

import (
	"net/url"
	"os"
	"os/signal"
	"strings"
)

// rightsWindow — this process is the one Windows started with the rights: its window is its own and closes with it, so
// an error is kept on the screen until the person has read it.
var rightsWindow bool

// adminArgs is the command line of the program with the rights: it starts in another folder, maybe as another user, and
// without the environment of this shell, so the folders and the proxy are named.
func adminArgs(args []string, home, work, proxy string) []string {
	out := append(append([]string{}, args...), "--dir", work)
	if proxy != "" {
		out = append(out, "--proxy", proxy)
	}
	return append(out, "--home", home, "--elevated")
}

// proxyFor is the proxy of the environment to name on that command line; one with a password is not, others can read
// the line. given is the --proxy already there.
func proxyFor(given string) (proxy, said string) {
	if given != "" {
		return "", ""
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		if u, err := url.Parse(v); err != nil || u.User != nil || strings.Contains(v, "@") {
			return "", "The proxy of " + name + " has a password and is not passed on. If the connection fails, start the client in a terminal opened as administrator."
		}
		return v, ""
	}
	return "", ""
}

// handOver asks the system once for the rights of an administrator; true — the program with the rights goes on and this
// one ends. Without them the client works as the user who started it, and says so.
//
// spec: brief/connections.md#права-администратора-на-машине
func handOver(o *output, g globals, has, codeHidden bool, ask func() error) bool {
	const how = "To give them, start the client in a terminal opened as administrator (Windows) or with sudo."
	switch {
	case has:
		return false
	case g.elevated:
		o.notice("The system did not give the rights of an administrator: the agent works here without them.")
		return false
	case g.events || codeHidden:
		o.notice("The agent works here without the rights of an administrator. " + how)
		return false
	}
	if err := ask(); err != nil {
		o.notice("The agent works here without the rights of an administrator: " + err.Error() + ". " + how)
		return false
	}
	o.say("The client goes on in a new window with the rights of an administrator. This window is free.")
	return true
}

// becomeAdmin is handOver for join and run with --admin.
func becomeAdmin(g globals, args []string, home, work, proxy string, codeHidden bool) bool {
	return handOver(out, g, isAdmin(), codeHidden, func() error {
		pass, said := proxyFor(proxy)
		if said != "" {
			out.notice(said)
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return runAsAdmin(exe, adminArgs(args, home, work, pass), work)
	})
}

// keepWindow holds the window of the program with the rights open until the person closes it.
func keepWindow() {
	if !rightsWindow {
		return
	}
	out.say("Close this window or press Ctrl+C.")
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt)
	<-ch
}
