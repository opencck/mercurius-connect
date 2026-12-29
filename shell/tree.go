package shell

import "os/exec"

// Tree is a started process with everything it starts: End ends them all — the process group outside Windows, the job
// on Windows. The MCP processes of the client run so: stopped, nothing of them keeps running.
type Tree struct {
	c *exec.Cmd
	j *job
}

// Group prepares c before its start, so what it starts can be ended with it.
func Group(c *exec.Cmd) { tree(c) }

// Hold takes c right after its start.
func Hold(c *exec.Cmd) *Tree { return &Tree{c: c, j: attach(c)} }

// End ends the process and everything it started.
func (t *Tree) End() {
	killTree(t.c, t.j)
	t.j.release()
}

// Release lets go of a process that ended by itself.
func (t *Tree) Release() { t.j.release() }
