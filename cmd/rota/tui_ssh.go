package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
)

// sshStartTUI is tui.Run, a variable so a test can see what the TUI over
// SSH is started with.
var sshStartTUI = tui.Run

// sshTUI is a bare `ssh host` on a terminal (sshd.Options.TUI): the TUI
// bare rota opens, on the person's channel, answered by the API in the
// daemon as the person the key signed in. So it is allowed what that
// person's role allows and no more, and the TUI reads the role from the
// API's Who: a watcher is offered nothing that changes anything, and an
// attach of theirs is a watch.
//
// It runs on the daemon's machine, for the daemon's user, whose home is
// where an Ask with no folder of its own runs (R25). Nothing on that
// machine is the person's: no rota is run on a terminal of its own and no
// browser opened there (Exec and OpenURL are nil). ⏎ on an account opens a
// held session and attaches to it on the channel (sshAttacher). A login
// put aside and never finished is said on the way out, with where it is
// finished.
func sshTUI(ctx context.Context, s sshd.TUISession) error { return sshTUIIn(ctx, s, false) }

// sshTUIFor is the TUI of a daemon that confines its runs to roots ([runs]
// roots), as sshOptions hands it to the SSH server. With roots, an Ask with
// no folder of its own sends none, and the API runs it in the first root,
// where it would refuse the home; with none it is sshTUI.
func sshTUIFor(roots []string) func(ctx context.Context, s sshd.TUISession) error {
	if len(roots) == 0 {
		return sshTUI
	}
	return func(ctx context.Context, s sshd.TUISession) error { return sshTUIIn(ctx, s, true) }
}

// sshTUIIn is sshTUI, its Ask sending no folder of its own when confined.
func sshTUIIn(ctx context.Context, s sshd.TUISession, confined bool) error {
	host, _ := os.Hostname()
	home := ""
	if !confined {
		home, _ = os.UserHomeDir()
	}
	b := tui.NewHTTP(s.Client.HTTP(), "http://rota")
	at := &sshAttacher{s: s, who: b.Who}
	defer at.release()
	res, err := sshStartTUI(ctx, tui.Options{
		Backend: b,
		In:      s.In,
		Out:     sshNewlines{s.Out},
		Env:     s.Env,
		Cols:    s.Cols,
		Rows:    s.Rows,
		Resize:  s.Resize,
		Remote:  true,
		Host:    host,
		Cwd:     home,
		Daemon:  sshDaemon(s.Client),
		Attach:  at.attach,
	})
	if l := res.Pending; l != nil {
		// As the local TUI says it (R18), and where: the login is parked in
		// the daemon's store, so the command is run on its machine.
		if ends := time.UnixMilli(l.CreatedAt).Add(loginTTL); time.Now().Before(ends) {
			where := attach.OneLine(host)
			if where == "" {
				where = "the daemon's machine"
			}
			// The channel's terminal is raw: a newline alone would not
			// return the cursor.
			_, _ = fmt.Fprintf(s.Out, "The login stays open for %s: %s; run it on %s\r\n",
				timeLeft(ends), finishLater(&rota.Login{ID: l.ID, Kind: l.Kind}), where)
		}
	}
	if ctx.Err() != nil {
		// The channel, the connection or the server has gone, and with it
		// anybody to read why the TUI ended.
		return nil
	}
	return err
}

// sshNewlines is the channel's screen as Bubble Tea draws on it. Bubble
// Tea, reading from no terminal of its own, takes the output for one that
// turns a newline into a return and a newline, as a pty does, and writes
// bare newlines. The channel has no pty in between and the person's own
// terminal is raw, so here each newline gains its return, as a pty's
// ONLCR would give it. An attach writes to the channel itself
// (sshAttached.SetStdout): a session's bytes reach the screen as they are.
type sshNewlines struct{ w io.Writer }

func (o sshNewlines) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, '\n') < 0 {
		return o.w.Write(p)
	}
	if _, err := o.w.Write(bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// sshDaemon is what the header says over SSH: the TUI runs inside the
// daemon, or the foreground serve, that serves the SSH, so a daemon always
// runs, this process, and the sessions are those it lists to the person.
// A listing that fails says why, and the daemon still runs.
func sshDaemon(c *rotaclient.Client) func(ctx context.Context) tui.Daemon {
	pid := os.Getpid()
	return func(ctx context.Context) tui.Daemon {
		d := tui.Daemon{Running: true, PID: pid}
		sessions, err := daemonSessions(ctx, c)
		if err != nil {
			d.Err = err.Error()
			return d
		}
		d.Live = liveSessions(sessions)
		return d
	}
}

// sshAttacher is the TUI's Options.Attach over SSH: a held session started
// for the person and attached to on the channel, at the window's size and
// following its changes, with the server's chord and its record of who has
// been shown it. Each attach takes one of the server's places (Slot), as
// `ssh host attach` does, and gives it back when it ends; one never run
// gives it back when the TUI ends, and one taken after that at once.
type sshAttacher struct {
	s   sshd.TUISession
	who func(ctx context.Context) (tui.Principal, error)

	mu       sync.Mutex
	gives    []func()
	released bool
}

// attach starts a session on account for the person and gives the attach
// to it, for the TUI to hand the terminal to. A sign-in that may control
// takes its place first, so that with none to be had nothing is started
// that nobody could look at; one that may only watch starts nothing, and
// takes no place to be told so by the API. The session is started as `ssh
// host new` starts one: with the daemon's environment, since only ctl.sock
// may hand a daemon another, in the folder the server chooses.
func (a *sshAttacher) attach(ctx context.Context, account int, size func() (cols, rows int), resized <-chan struct{}) (tui.Attached, error) {
	watch, err := a.watching(ctx)
	if err != nil {
		return nil, err
	}
	give := func() {}
	if !watch {
		if give, err = a.place(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		// The TUI is ending: nothing is started that nobody will attach to.
		give()
		return nil, err
	}
	cols, rows := sshSize(size, a.s)
	held, err := a.s.Client.Create(rotaclient.Create{Account: account, Cols: cols, Rows: rows})
	if err != nil {
		give()
		return nil, err
	}
	if watch {
		// The API refuses a watcher's start: a start it took would still be
		// looked at from a place.
		if give, err = a.place(); err != nil {
			return nil, err
		}
	}
	return a.command(held.ID, watch, size, resized, give), nil
}

// watching says the person may only watch, as the API's Who says their
// role: anything but control.
func (a *sshAttacher) watching(ctx context.Context) (bool, error) {
	p, err := a.who(ctx)
	if err != nil {
		return false, err
	}
	return p.Role != string(api.RoleControl), nil
}

// place takes one of the server's places for an attach, and gives the
// once-only way to give it back, which release also calls. A place taken
// once the TUI has ended, by an attach Bubble Tea did not wait for, is
// given back at once, and the attach refused: the server's places are
// counted for its whole life.
func (a *sshAttacher) place() (func(), error) {
	give := func() {}
	if a.s.Slot != nil {
		done, err := a.s.Slot()
		if err != nil {
			return nil, err
		}
		give = sync.OnceFunc(done)
	}
	a.mu.Lock()
	if a.released {
		a.mu.Unlock()
		give()
		return nil, errors.New("the TUI has ended")
	}
	a.gives = append(a.gives, give)
	a.mu.Unlock()
	return give, nil
}

// release gives back every place an attach took (those that ran have given
// theirs already), and every place taken after it.
func (a *sshAttacher) release() {
	a.mu.Lock()
	gives := a.gives
	a.gives, a.released = nil, true
	a.mu.Unlock()
	for _, give := range gives {
		give()
	}
}

// command is the attach to the session id on the channel: the server's
// chord, the first-attach card for a person not yet shown it, the replies
// the TUI's own queries still owe dropped (Settle), and a watch for a
// person who may only watch, whose keys are dropped here. give is its
// place, given back once it has run.
func (a *sshAttacher) command(id string, watch bool, size func() (cols, rows int), resized <-chan struct{}, give func()) *sshAttached {
	x := &sshAttached{give: give}
	x.o = attach.Options{
		Key:    a.s.Key,
		Watch:  watch,
		Settle: true,
		Teach:  a.s.Taught,
		// The way back is the SSH server's own, as an SSH attach's last line
		// says it: what is typed after `ssh -t host`, the session's id for a
		// name a shell would change or no name finds.
		Again: func(w string) string { return "attach " + attach.SSHWord(x.session(), w) },
	}
	x.cmd = attach.Command(a.s.Client, id, x.o)
	x.cmd.SetWindow(size, resized)
	return x
}

// sshSize is the size a session starts at: the window's, or the channel's
// at the start when the window says none, held to what a session takes,
// 1–1000 each way, as the SSH server holds a pty's.
func sshSize(size func() (cols, rows int), s sshd.TUISession) (cols, rows uint16) {
	c, r := 0, 0
	if size != nil {
		c, r = size()
	}
	if c <= 0 || r <= 0 {
		c, r = s.Cols, s.Rows
	}
	hold := func(n, none, most int) uint16 {
		if n <= 0 {
			return uint16(none)
		}
		return uint16(min(n, most))
	}
	return hold(c, 120, holdwire.MaxCols), hold(r, 40, holdwire.MaxRows)
}

// sshAttached is an attach on the channel as the TUI hands the terminal to
// it (tui.Attached). Bubble Tea gives it the daemon's stderr, which is not
// the person's: the line the attach ends with is said in Ended instead,
// for the TUI to show.
type sshAttached struct {
	cmd  *attach.Cmd
	o    attach.Options
	give func()
}

// SetStdin is the channel's one reader, which the attach receives from and
// never reads (attach.Cmd.SetStdin).
func (x *sshAttached) SetStdin(r io.Reader) { x.cmd.SetStdin(r) }

// SetStdout is the person's screen. The TUI's own, which adds a return to
// each newline, is the channel's beneath it: a session's bytes reach the
// screen as they are.
func (x *sshAttached) SetStdout(w io.Writer) {
	if n, ok := w.(sshNewlines); ok {
		w = n.w
	}
	x.cmd.SetStdout(w)
}

func (x *sshAttached) SetStderr(io.Writer) {}

// Run attaches until the person leaves, the session ends or the attach is
// lost or refused, and then gives its place back.
func (x *sshAttached) Run() error {
	defer x.give()
	return x.cmd.Run()
}

// session is the session the attach showed last, called as the SSH
// server's list calls it. A terminal the server runs itself has no name,
// so it is called by its label, its folder or its id, which an SSH attach
// finds it by.
func (x *sshAttached) session() rotaclient.Session {
	s := x.cmd.Result().Session
	switch {
	case s.Name != "":
	case s.Label != "":
		s.Name = s.Label
	case s.Cwd != "":
		s.Name = filepath.Base(s.Cwd)
	default:
		s.Name = s.ID
	}
	return s
}

// Ended is how the attach ended. A lost or refused one says why as the
// line an attach ends with says it.
func (x *sshAttached) Ended() tui.AttachEnd {
	r := x.cmd.Result()
	r.Session = x.session()
	end := tui.AttachEnd{Detached: r.Why == attach.Detached, Session: attach.OneLine(r.Session.Name)}
	switch r.Why {
	case attach.Detached:
	case attach.Ended:
		end.Code = r.Code
	default:
		end.Err = errors.New(strings.TrimPrefix(r.Line(x.o), "rota: "))
	}
	return end
}
