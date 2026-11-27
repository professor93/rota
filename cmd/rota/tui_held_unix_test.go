//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/pty"
)

// ⏎ in a local TUI while the daemon runs, on the daemon rig: the daemon and
// each holder are this test binary acting as rota in processes of their
// own, and the CLI in the held session is the tty fake. The attach is the
// one the TUI would hand its terminal to, run here at a pseudo-terminal of
// the test's.

// heldRigPath is the folder holding the rig's fake claude alone: Create
// hands the daemon this process's environment, PATH among it, so the
// session's CLI is found on it, and nothing else can be.
func heldRigPath(t *testing.T, r *daemonRig) string {
	t.Helper()
	for i := len(r.env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(r.env[i], "PATH="); ok {
			return strings.Split(v, string(os.PathListSeparator))[0]
		}
	}
	t.Fatal("the rig has no PATH")
	return ""
}

func TestLocalAttachCreatesAndAttaches(t *testing.T) {
	r := newDaemonRig(t)
	r.start()
	t.Setenv("PATH", heldRigPath(t, r))
	dir, err := os.MkdirTemp("", "w")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Chdir(dir)

	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	if err := pty.Resize(master, 80, 24); err != nil {
		t.Fatal(err)
	}
	screen := watchScreen(master)
	before := attachTermios(t, slave)

	// The TUI's size is what the session starts at, and resized is not
	// read: a local attach follows its own terminal.
	resized := make(chan struct{})
	x, err := localAttach(r.terminals)(context.Background(), 1, func() (int, int) { return 80, 24 }, resized)
	if err != nil {
		t.Fatalf("localAttach: %v\nlog:\n%s", err, r.log())
	}
	var said attachErr
	x.SetStdin(slave)
	x.SetStdout(slave)
	x.SetStderr(&said)
	ran := make(chan error, 1)
	go func() { ran <- x.Run() }()

	screen.wait(t, "ready 80x24")
	if _, err := master.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	screen.wait(t, "got:x")
	if _, err := master.Write([]byte("\x1cd")); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-ran:
	case <-time.After(30 * time.Second):
		t.Fatalf("Ctrl-\\ d never ended the attach; the terminal showed:\n%q", screen.text())
	}
	if err != nil {
		t.Fatalf("the attach ran %v; it said %q", err, said.String())
	}
	if res := x.(tuiAttach).Result(); res.Why != attach.Detached {
		t.Fatalf("the attach ended %+v, want Detached", res)
	}

	// The session goes on, opened as --detach opens one: on account 1, in
	// this folder, at the TUI's size, which the fake said as it started.
	c, err := rotaclient.Dial(r.terminals)
	if err != nil {
		t.Fatal(err)
	}
	all, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("the daemon lists %d sessions, want the one ⏎ opened: %+v", len(all), all)
	}
	s := all[0]
	want, _ := filepath.EvalSymlinks(dir)
	got, _ := filepath.EvalSymlinks(s.Cwd)
	if s.State != "live" || s.Account != 1 || got != want {
		t.Fatalf("the daemon lists %+v; want it live, on account 1, in %s", s, want)
	}
	if end := x.Ended(); end != (tui.AttachEnd{Detached: true, Session: s.Name}) {
		t.Errorf("Ended says %+v, want detached from %q", end, s.Name)
	}
	if w := "rota: detached from " + s.Name + "; rota run --attach " + attach.Word(s) + " returns to it\n"; said.String() != w {
		t.Errorf("the attach said %q, want %q", said.String(), w)
	}
	// The terminal is as the attach found it, for the TUI to take back.
	if now := attachTermios(t, slave); now.Lflag != before.Lflag || now.Iflag != before.Iflag || now.Oflag != before.Oflag {
		t.Errorf("the terminal was %+v and is left %+v", before, now)
	}
	if now := attachTermios(t, slave); now.Lflag&syscall.ICANON == 0 {
		t.Errorf("the terminal was left raw")
	}
}

// With no daemon, localAttach says so in the TUI's own error, and the TUI
// runs the CLI here; nothing is started.
func TestLocalAttachWithNoDaemonSaysSo(t *testing.T) {
	r := newDaemonRig(t)
	_, err := localAttach(r.terminals)(context.Background(), 1, func() (int, int) { return 80, 24 }, nil)
	if err != tui.ErrNoDaemon {
		t.Fatalf("localAttach with no daemon: %v, want tui.ErrNoDaemon", err)
	}
	if _, running := holdwire.RunningDaemon(r.terminals); running {
		t.Fatal("a daemon was started")
	}
}

// heldSize never gives 0×0: a TUI that has no size yet falls back on the
// terminal's own, then on --detach's.
func TestHeldSizeIsNeverZero(t *testing.T) {
	if c, r := heldSize(func() (int, int) { return 100, 30 }); c != 100 || r != 30 {
		t.Errorf("the TUI's size gave %dx%d", c, r)
	}
	if c, r := heldSize(func() (int, int) { return 0, 0 }); c == 0 || r == 0 {
		t.Errorf("no size gave %dx%d", c, r)
	}
	if c, r := heldSize(func() (int, int) { return 1 << 20, 30 }); c == 0 || r == 0 {
		t.Errorf("a size past uint16 gave %dx%d", c, r)
	}
}
