//go:build linux || darwin

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/cmd/rota/tui"
)

// tuiSessionsShape is what an attach's Options say, funcs by whether they
// are set: two attaches made the same way have the same shape.
type tuiSessionsShape struct {
	Key                  byte
	Watch, Settle        bool
	Inside               string
	Teach, Again, Redial bool
}

func tuiSessionsShapeOf(a tui.Attachment) tuiSessionsShape {
	o := a.(*tuiAttached).o
	return tuiSessionsShape{Key: o.Key, Watch: o.Watch, Settle: o.Settle, Inside: o.Inside,
		Teach: o.Teach != nil, Again: o.Again != nil, Redial: o.Redial != nil}
}

// tuiSessionsDetach runs a on a pump, waits until the screen shows shown,
// leaves it with Ctrl-\ d, and gives what Run returned.
func tuiSessionsDetach(t *testing.T, a tui.Attachment, shown string) error {
	t.Helper()
	pump := &tsshPump{c: make(chan []byte)}
	var screen tsshOut
	a.SetStdin(pump)
	a.SetStdout(&screen)
	a.SetStderr(io.Discard)
	ran := make(chan error, 1)
	go func() { ran <- a.Run() }()
	tsshWait(t, &screen, shown)
	pump.typ(t, "\x1cd")
	select {
	case err := <-ran:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("Ctrl-\\ d never ended the attach")
		return nil
	}
}

// M14: the attach Accounts' ⏎ hands the terminal to and the one Sessions'
// ⏎ hands it to are made alike, locally and over SSH, and say a leave in
// the same words.
func TestEveryTabAttachesTheSameWay(t *testing.T) {
	t.Run("locally", func(t *testing.T) {
		r := newDaemonRig(t)
		r.start()
		t.Setenv("PATH", heldRigPath(t, r))
		t.Chdir(t.TempDir())
		id := r.newSession("api")
		accounts, err := localAttach(r.terminals)(context.Background(), 1, func() (int, int) { return 80, 24 }, nil)
		if err != nil {
			t.Fatalf("localAttach: %v\nlog:\n%s", err, r.log())
		}
		c := &cli{out: io.Discard, err: io.Discard}
		sb, _ := c.localTUIBackends(r.home, r.terminals, nil)
		sessions, err := sb.Attach(id, false)
		if err != nil {
			t.Fatal(err)
		}
		a, s := tuiSessionsShapeOf(accounts.(tui.Attachment)), tuiSessionsShapeOf(sessions)
		want := tuiSessionsShape{Key: attach.DefaultKey, Settle: true, Teach: true, Redial: true}
		if a != s || a != want {
			t.Errorf("Accounts attaches %+v and Sessions %+v; want both %+v", a, s, want)
		}
		// w watches: the same attach, without the keyboard.
		watching, err := sb.Attach(id, true)
		if err != nil {
			t.Fatal(err)
		}
		want.Watch = true
		if w := tuiSessionsShapeOf(watching); w != want {
			t.Errorf("Sessions' w attaches %+v, want %+v", w, want)
		}
		// The session is 100x30 in an 80x24 window: the attach says so.
		if err := tuiSessionsDetach(t, sessions, "this window 80x24"); err != nil {
			t.Fatal(err)
		}
		if got := sessions.Said(); got != "left session api; it keeps running" {
			t.Errorf("Sessions' attach said %q", got)
		}
	})
	t.Run("over SSH", func(t *testing.T) {
		r := tsshTerminals(t)
		held, err := r.c.Create(rotaclient.Create{Account: 1, Label: "api", Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		s, _, _ := tsshSession(t, r.as(tsshMe), 80, 24)
		s.Key, s.Slot = attach.DefaultKey, (&tsshPlaces{}).slot
		s.Taught = func(string) bool { return false }
		at := &sshAttacher{s: s, who: tui.NewHTTP(s.Client.HTTP(), "http://rota").Who, win: tsessWindow(t, 80, 24)}
		size := func() (int, int) { return 80, 24 }
		accounts := at.command(held.ID, false, size, nil, func() {})
		sessions, err := at.held(s.Client, held.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		a, ss := tuiSessionsShapeOf(accounts), tuiSessionsShapeOf(sessions)
		want := tuiSessionsShape{Key: attach.DefaultKey, Settle: true, Teach: true, Again: true}
		if a != ss || a != want {
			t.Errorf("Accounts attaches %+v and Sessions %+v; want both %+v", a, ss, want)
		}
		// A watch is the same attach, without the keyboard, from either tab.
		watching, err := at.held(s.Client, held.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		ww := want
		ww.Watch = true
		if a, w := tuiSessionsShapeOf(at.command(held.ID, true, size, nil, func() {})), tuiSessionsShapeOf(watching); a != ww || w != ww {
			t.Errorf("a watch attaches %+v from Accounts and %+v from Sessions; want both %+v", a, w, ww)
		}
		for name, x := range map[string]tui.Attachment{"Accounts": accounts, "Sessions": sessions} {
			if err := tuiSessionsDetach(t, x, "ready 80x24"); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := x.Said(); got != "left session api; it keeps running" {
				t.Errorf("%s' attach said %q", name, got)
			}
		}
	})
}

// tsessListen is the SSH server as the daemon runs it (sshOptions) over
// srv, with me signed in by key, and a bare `ssh` on a cols×rows terminal
// open to it.
func tsessListen(t *testing.T, srv *api.Server, cols, rows int) *sshwTerm {
	t.Helper()
	sshwNoAgent(t)
	home := os.Getenv("ROTA_HOME")
	key := sshwKey(t)
	cfg := api.DefaultConfig()
	cfg.SSH.Enabled, cfg.SSH.Listen = true, "127.0.0.1:0"
	cfg.Users = []api.UserEntry{{Name: "me", Role: "control",
		SSHKeys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey())))}}}
	o, err := sshOptions(cfg, home, filepath.Join(home, "terminals"), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := sshd.Listen(o)
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve()
	t.Cleanup(func() { server.Close() })
	c := sshwDial(t, server.Addr(), server.Fingerprint(), key)
	return sshwOpen(t, c, "", cols, rows)
}

// I10, through the SSH server's own channel: the TUI's reader is waiting on
// the channel's one pump when the shell hands the terminal to the Sessions
// tab's attach, as Bubble Tea's is. The first key typed once the session
// shows reaches it, nothing typed meanwhile reaches the TUI, a window
// change reaches the attach, and after Ctrl-\ d the TUI reads keys again.
// The TUI here is the shell's hand-off alone; the whole TUI is below
// (TestSSHSessionsTabAttachesEndToEnd).
func TestSSHAttachFromSessionsKeepsTheFirstKey(t *testing.T) {
	r := tsshTerminals(t)
	held, err := r.c.Create(rotaclient.Create{Account: 1, Label: "api", Cols: 120, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	quit := make(chan struct{})
	attached := make(chan tui.Attachment, 1)
	ran := make(chan error, 1)
	tuiGot := make(chan string, 64)
	tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		h, ok := o.In.(interface {
			Hold()
			Resume()
		})
		if !ok {
			t.Error("the TUI's input over SSH cannot be held")
			return tui.Result{}, nil
		}
		// The TUI's own reader, as Bubble Tea's: a held input answers EOF.
		// It ends once the pump does, after the TUI.
		go func() {
			buf := make([]byte, 64)
			for {
				n, err := o.In.Read(buf)
				if n > 0 {
					tuiGot <- string(buf[:n])
				}
				if err != nil {
					select {
					case <-quit:
						return
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
		}()
		a, err := o.Sessions.Attach(held.ID, false)
		if err != nil {
			t.Errorf("Attach: %v", err)
			close(attached)
			<-quit
			return tui.Result{}, nil
		}
		// The shell's hand-off: held in Update, resumed as Run ends.
		h.Hold()
		a.SetStdin(o.In)
		a.SetStdout(o.Out)
		a.SetStderr(io.Discard)
		attached <- a
		go func() {
			defer h.Resume()
			ran <- a.Run()
		}()
		<-quit
		return tui.Result{}, nil
	})
	term := tsessListen(t, r.srv, 120, 40)
	defer func() {
		close(quit)
		term.end()
	}()
	a, ok := <-attached
	if !ok {
		t.FailNow()
	}
	term.wait("rota: to leave, press Ctrl-\\ then d; the session goes on")
	term.typ("hi\r")
	term.wait("got:hi")
	if err := term.sess.WindowChange(30, 100); err != nil {
		t.Fatal(err)
	}
	term.wait("this window 100x30")
	select {
	case got := <-tuiGot:
		t.Errorf("the TUI read %q while the attach held the terminal", got)
	default:
	}
	term.typ("\x1cd")
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Ctrl-\\ d never ended the attach")
	}
	if got := a.Said(); got != "left session api; it keeps running" {
		t.Errorf("Said %q", got)
	}
	term.typ("z")
	select {
	case got := <-tuiGot:
		if got != "z" {
			t.Errorf("the TUI read %q, want z", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the TUI never read a key again")
	}
	all, err := r.c.List()
	if err != nil || len(all) != 1 || all[0].Ended != nil {
		t.Fatalf("after the attach: %v %+v; want api still running", err, all)
	}
}

// X2, end to end: `ssh` to the daemon's SSH server opens the TUI; 2 goes to
// Sessions, ⏎ attaches to the held session, the first key typed once it
// shows reaches it, and after Ctrl-\ d the TUI reads keys again (q twice
// ends it).
func TestSSHSessionsTabAttachesEndToEnd(t *testing.T) {
	r := tsshTerminals(t)
	if _, err := r.c.Create(rotaclient.Create{Account: 1, Label: "api", Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	a := tsshBare(t, r.srv, 120, 40)
	// Task 19's header reads `Accounts  Sessions  Ask  Services`.
	if !strings.Contains(tsshScreen(a.out.String(), 120, 40)[0], "Accounts  Sessions") {
		tsshQuit(t, a)
		t.Skip("the Sessions tab is registered by Task 19")
	}
	a.typ("2")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if strings.Contains(strings.Join(tsshScreen(a.out.String(), 120, 40), "\n"), "Live · 1") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Sessions never listed api live:\n%s", strings.Join(tsshScreen(a.out.String(), 120, 40), "\n"))
		}
	}
	a.typ("\r")
	a.wait("rota: to leave, press Ctrl-\\ then d; the session goes on")
	a.typ("hi\r")
	a.wait("got:hi")
	a.typ("\x1cd")
	a.wait("left session api; it keeps running")
	tsshQuit(t, a)
	all, err := r.c.List()
	if err != nil || len(all) != 1 || all[0].Ended != nil {
		t.Fatalf("after the TUI over SSH: %v %+v; want api still running", err, all)
	}
}
