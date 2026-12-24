package main

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// The program with the rights starts elsewhere and without the environment of the shell: folders and proxy are named.
func TestTheArgumentsOfTheProgramWithTheRights(t *testing.T) {
	got := adminArgs([]string{"join", "--server", "https://a", "--admin"}, `C:\u\conf`, `C:\my work`, "http://p:1")
	want := []string{"join", "--server", "https://a", "--admin", "--dir", `C:\my work`, "--proxy", "http://p:1", "--home", `C:\u\conf`, "--elevated"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	g, rest, err := splitGlobals(got)
	if err != nil || !g.elevated || g.home != `C:\u\conf` || slices.Contains(rest, "--elevated") {
		t.Fatalf("%+v %q %v", g, rest, err)
	}
	if f, err := parseJoin(append(rest[1:], "--server-key", "SHA256:"+strings.Repeat("a", 64), "--code", "X")); err != nil || !f.admin || f.dir != `C:\my work` {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestAProxyWithAPasswordIsNotPutOnTheCommandLine(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://u:secret@p:1")
	if p, said := proxyFor(""); p != "" || said == "" {
		t.Fatalf("%q %q", p, said)
	}
	t.Setenv("HTTPS_PROXY", "http://p:1")
	if p, said := proxyFor(""); p != "http://p:1" || said != "" {
		t.Fatalf("%q %q", p, said)
	}
	if p, _ := proxyFor("http://given:1"); p != "" {
		t.Fatalf("one already on the line is not repeated: %q", p)
	}
}

func TestTheRightsAreAskedOnce(t *testing.T) {
	asked := 0
	refuse := errors.New("the person said no")
	var say strings.Builder
	o := newOutput(false, &say, io.Discard)
	try := func(g globals, has bool, codeHidden bool, answer error) bool {
		asked = 0
		say.Reset()
		return handOver(o, g, has, codeHidden, func() error { asked++; return answer })
	}
	if !try(globals{}, false, false, nil) || asked != 1 {
		t.Fatal("the program with the rights goes on")
	}
	if try(globals{}, false, false, refuse) || asked != 1 || !strings.Contains(say.String(), "without") {
		t.Fatalf("a refusal goes on without the rights and says so: %q", say.String())
	}
	if try(globals{}, true, false, nil) || asked != 0 {
		t.Fatal("it has the rights already")
	}
	if try(globals{elevated: true}, false, false, nil) || asked != 0 || say.Len() == 0 {
		t.Fatal("no second window")
	}
	if try(globals{events: true}, false, false, nil) || asked != 0 || say.Len() == 0 {
		t.Fatal("a program that reads our events would lose us")
	}
	if try(globals{}, false, true, nil) || asked != 0 || say.Len() == 0 {
		t.Fatal("the code kept off the command line stays off it")
	}
}
