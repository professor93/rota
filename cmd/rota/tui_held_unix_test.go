//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	if res := x.(*tuiAttached).cmd.Result(); res.Why != attach.Detached {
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

// heldStart runs localAttach on account 1 at 80x24 from a folder of its
// own, with the rig's fake alone on PATH, and the attach at a pseudo-
// terminal of the test's: the attach, the master end, what it shows, and
// how its Run ended once it has.
func heldStart(t *testing.T, r *daemonRig) (x tui.Attached, master *os.File, screen *shownOn, ran chan error) {
	t.Helper()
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
	screen = watchScreen(master)
	x, err = localAttach(r.terminals)(context.Background(), 1, func() (int, int) { return 80, 24 }, nil)
	if err != nil {
		t.Fatalf("localAttach: %v\nlog:\n%s", err, r.log())
	}
	x.SetStdin(slave)
	x.SetStdout(slave)
	x.SetStderr(&attachErr{})
	ran = make(chan error, 1)
	go func() { ran <- x.Run() }()
	return x, master, screen, ran
}

// heldType types s at the terminal.
func heldType(t *testing.T, master *os.File, s string) {
	t.Helper()
	if _, err := master.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
}

// The attach ⏎ hands the terminal to is the one `rota run --attach` makes,
// down to each option: the replies the terminal still owes the TUI are not
// typed into the CLI (Settle); the session starts from this process's
// environment (Create's Env), not the daemon's; the chord's card is shown to
// a person who has not seen it, and they are recorded (Teach); n passes over
// the held session this TUI itself runs in (Inside); and a daemon that goes
// is waited for (Redial).
func TestLocalAttachPassesWhatTheAttachNeeds(t *testing.T) {
	r := newDaemonRig(t)
	r.start()
	// This process runs inside session api, as a TUI started from a shell
	// in it does: its walk up the processes is told api's holder is its
	// parent.
	api := r.newSession("api")
	rec := holdwire.Judge(r.terminals, api)
	if rec.Meta == nil || rec.Meta.HolderPID <= 0 {
		t.Fatalf("session api's record reads %+v", rec)
	}
	self := os.Getpid()
	wasParent := parentOf
	t.Cleanup(func() { parentOf = wasParent })
	parentOf = func(pid int) (int, error) {
		if pid == self {
			return rec.Meta.HolderPID, nil
		}
		return wasParent(pid)
	}
	// The daemon was started without it: only Create's Env can carry it.
	t.Setenv("ROTA_TUI_PROBE", "here")

	_, master, screen, ran := heldStart(t, r)
	// The attach asks the terminal for its attributes, and drops what the
	// terminal still owed the TUI up to the answer: an answer typed into
	// the CLI would arrive as text.
	screen.wait(t, "\x1b[c")
	heldType(t, master, "\x1b[?62c")
	screen.wait(t, "ready 80x24")
	screen.wait(t, "to leave, press")
	taught, err := os.ReadFile(filepath.Join(r.terminals, "taught"))
	if err != nil || len(strings.TrimSpace(string(taught))) == 0 {
		t.Errorf("the card was shown and nobody was recorded as taught: %q %v", taught, err)
	}
	heldType(t, master, "x\r")
	screen.wait(t, "got:x")
	heldType(t, master, "env ROTA_TUI_PROBE\r")
	screen.wait(t, "env ROTA_TUI_PROBE=here")
	heldType(t, master, "\x1cn")
	screen.wait(t, "no other live session")

	// The daemon goes: the attach waits for it rather than ending.
	d, ok := holdwire.RunningDaemon(r.terminals)
	if !ok {
		t.Fatal("no daemon runs")
	}
	if err := holdwire.Signal(d.PID, d.ProcStart, d.ProcStartTicks, d.BootID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	screen.wait(t, "waiting for it")
	select {
	case err := <-ran:
		t.Fatalf("the attach ended %v as the daemon went, with no wait", err)
	default:
	}
	heldType(t, master, "\x1cd")
	select {
	case <-ran:
	case <-time.After(30 * time.Second):
		t.Fatalf("Ctrl-\\ d never ended the attach; the terminal showed:\n%q", screen.text())
	}
}

// heldFlip is a context that has not ended the first time it is asked and
// has every time after: a TUI quit while the session was being made.
type heldFlip struct {
	context.Context
	asked atomic.Int32
}

func (c *heldFlip) Err() error {
	if c.asked.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

// A TUI that has quit opens no session; one that quits while the daemon is
// making it has it stopped once it is made, so nobody is left a session
// they never saw.
func TestLocalAttachOpensNothingForATUIThatQuit(t *testing.T) {
	r := newDaemonRig(t)
	r.start()
	t.Setenv("PATH", heldRigPath(t, r))
	t.Chdir(t.TempDir())
	c, err := rotaclient.Dial(r.terminals)
	if err != nil {
		t.Fatal(err)
	}
	size := func() (int, int) { return 80, 24 }

	quit, cancel := context.WithCancel(context.Background())
	cancel()
	if x, err := localAttach(r.terminals)(quit, 1, size, nil); !errors.Is(err, context.Canceled) || x != nil {
		t.Fatalf("a quit TUI's ⏎ gave %v, %v; want context.Canceled", x, err)
	}
	if all, err := c.List(); err != nil || len(all) != 0 {
		t.Fatalf("a quit TUI's ⏎ left sessions %+v (%v)", all, err)
	}

	if x, err := localAttach(r.terminals)(&heldFlip{Context: context.Background()}, 1, size, nil); !errors.Is(err, context.Canceled) || x != nil {
		t.Fatalf("⏎ then quit gave %v, %v; want context.Canceled", x, err)
	}
	var all []rotaclient.Session
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if all, err = c.List(); err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 && all[0].State != "live" {
			return
		}
	}
	t.Fatalf("the session made for a TUI that quit is %+v; want it made and stopped", all)
}

// The TUI's words for how an attach ended: a leave, an end with the CLI's
// code or none, and a lost or refused attach by its own last line, which
// names the session and how to come back.
func TestAttachEndSaysHowItEnded(t *testing.T) {
	s := rotaclient.Session{ID: "0123456789abcdef", Name: "api"}
	cases := []struct {
		r    attach.Result
		want tui.AttachEnd
	}{
		{attach.Result{Why: attach.Detached, Session: s}, tui.AttachEnd{Detached: true, Session: "api"}},
		{attach.Result{Why: attach.Ended, Session: s, Code: 3}, tui.AttachEnd{Session: "api", Code: 3}},
		{attach.Result{Why: attach.Ended, Session: s, Code: -1}, tui.AttachEnd{Session: "api", Code: -1}},
		{attach.Result{Why: attach.Ended, Session: rotaclient.Session{ID: "0123456789abcdef"}}, tui.AttachEnd{Session: "0123456789abcdef"}},
	}
	for _, c := range cases {
		if got := attachEnd(c.r); got != c.want {
			t.Errorf("attachEnd(%+v) = %+v, want %+v", c.r, got, c.want)
		}
	}
	lost := attachEnd(attach.Result{Why: attach.Lost, Session: s, Err: errors.New("the daemon went")})
	if lost.Detached || lost.Code != 0 || lost.Session != "api" || lost.Err == nil ||
		lost.Err.Error() != "lost api: the daemon went; rota run --attach api tries again" {
		t.Errorf("a lost attach ends %+v", lost)
	}
	refused := attachEnd(attach.Result{Why: attach.Refused, Session: rotaclient.Session{ID: "0123456789abcdef"}})
	if refused.Err == nil || !strings.HasPrefix(refused.Err.Error(), "the attach to ") {
		t.Errorf("a refused attach ends %+v", refused)
	}
}
