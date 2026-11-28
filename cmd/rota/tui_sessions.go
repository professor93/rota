package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/pty"
	"github.com/professor93/rota/store"
)

// The Sessions and Services tabs' backends, locally and over SSH, and the
// one attach every tab hands the terminal to (I10, M14).

// localTUIBackends is what the local TUI reaches held sessions and the
// daemon through. The sessions are the daemon's, dialled when asked for
// and never started for a look: only a session started from the TUI
// starts a daemon, on its control socket alone, as `rota run --detach`
// starts one. A session starts in this folder with this process's
// environment less its secrets, and may ask for Remote Control, which only
// the control socket takes. api is the in-process server's client, which
// the conversations are read through. Where held sessions cannot run,
// neither is offered.
func (c *cli) localTUIBackends(home, terminals string, api *http.Client) (tui.SessionBackend, tui.ServiceBackend) {
	if !pty.Supported {
		return nil, nil
	}
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	inside, err := heldSessionOf(os.Getpid(), terminals)
	if err != nil {
		inside = ""
	}
	sessions := tui.NewSessions(tui.SessionsConfig{
		API: api,
		Dial: func(start bool) (*rotaclient.Client, bool, error) {
			if !start {
				cl, err := rotaclient.DialNow(terminals)
				return cl, false, err
			}
			return c.tuiSessionsStart(terminals)
		},
		Attach: func(cl *rotaclient.Client, id string, watch bool) (tui.Attachment, error) {
			return heldAttach(cl, id, terminals, watch, nil), nil
		},
		Env: func() []string {
			env, err := absoluteDirs(store.HostEnv())
			if err != nil {
				return nil // the daemon's environment applies
			}
			return env
		},
		Defaults: tui.Defaults{Cwd: cwd, Host: host, Store: home, OwnEnv: true, RemoteControl: true, Inside: inside},
	})
	services := newTUIServices(tuiServicesOptions{
		Home: home, Terminals: terminals, Host: host, Local: true,
		Dial: func() (*rotaclient.Client, error) { return rotaclient.DialNow(terminals) },
		Run:  selfCmd,
	})
	return sessions, services
}

// tuiSessionsStart is the daemon a session started from the local TUI
// needs: the one running, or one started on its control socket alone, as
// `rota run --detach` starts one. started says this call started it. The
// start writes nothing on the TUI's screen: the tab says it in a toast.
func (c *cli) tuiSessionsStart(terminals string) (*rotaclient.Client, bool, error) {
	quiet := &cli{out: io.Discard, err: io.Discard, in: c.in}
	var spawned *daemonStart
	cl, _, err := ensureDaemon(terminals, func() error {
		var err error
		spawned, err = quiet.spawnDaemon(true, "")
		return err
	})
	return cl, spawned != nil && spawned.started != nil, err
}

// sshTUIBackends is what the TUI over SSH reaches held sessions and the
// daemon through: the person's own client of the daemon it runs in, so
// every call is allowed what their role allows. A session starts with the
// daemon's environment, since only the control socket hands a daemon
// another, in cwd, the daemon user's home ("" where runs are confined, and
// the server picks), and never asks for Remote Control. The daemon is
// read from the store's files, and its actions are said, not run (R19).
// at is the channel's attacher: each attach takes one of the server's
// places, and follows the channel's window. s.Client is always set: the
// SSH server hands every TUI the person's client.
func sshTUIBackends(s sshd.TUISession, home, terminals, host, cwd string, at *sshAttacher) (tui.SessionBackend, tui.ServiceBackend) {
	sessions := tui.NewSessions(tui.SessionsConfig{
		API:      s.Client.HTTP(),
		Dial:     func(bool) (*rotaclient.Client, bool, error) { return s.Client, false, nil },
		Attach:   at.held,
		Defaults: tui.Defaults{Cwd: cwd, Host: host, Store: home},
	})
	services := newTUIServices(tuiServicesOptions{
		Home: home, Terminals: terminals, Host: host, Local: false,
		Dial: func() (*rotaclient.Client, error) { return s.Client, nil },
	})
	return sessions, services
}

// heldAttach is the one attach to a held session every tab hands the
// terminal to (I10, M14): Accounts' ⏎ once it has opened one, Sessions'
// ⏎ and w, locally and over SSH. It is `rota run --attach`'s attach: the
// daemon's chord, the card shown to whoever has not seen it, and the
// replies the terminal still owes the TUI dropped (Settle). watch types
// nothing.
//
// Locally (ssh nil) it dials the daemon again when the link goes, and n
// and p pass over the held session this TUI itself runs in. It attaches
// this process's own terminal, as Bubble Tea hands it over.
//
// Over SSH it is the SSH server's: its chord and its record of who has been
// shown it, and the way back typed after `ssh -t host`. It reads keys from
// the channel's one input pump, which Bubble Tea hands it (SetStdin), never
// from the channel itself, and draws on the channel as it is. Its window is
// the channel's size at the start until SetWindow gives it the channel's
// own. It has no redial: the daemon it runs in going ends it.
func heldAttach(c *rotaclient.Client, id, terminals string, watch bool, ssh *sshd.TUISession) tui.Attachment {
	x := &tuiAttached{id: id}
	o := attach.Options{Key: attach.DaemonKey(terminals), Watch: watch, Settle: true, Teach: attach.TaughtFile(terminals)}
	if ssh == nil {
		o.Redial = func() (*rotaclient.Client, error) { return rotaclient.Dial(terminals) }
		if inside, err := heldSessionOf(os.Getpid(), terminals); err == nil {
			o.Inside = inside
		}
	} else {
		x.ssh = true
		o.Key, o.Teach = ssh.Key, ssh.Taught
		o.Again = func(w string) string { return "attach " + attach.SSHWord(x.session(), w) }
	}
	x.o = o
	x.cmd = attach.Command(c, id, o)
	if ssh != nil {
		cols, rows := ssh.Cols, ssh.Rows
		x.cmd.SetWindow(func() (int, int) { return cols, rows }, nil)
	}
	return x
}

// tuiAttached is heldAttach's attach as the TUI hands it the terminal: a
// tea.ExecCommand through cmd, saying how it ended both as the shell reads
// an attach (Ended, tui.Attached) and in the one line every tab says
// (Said, tui.Attachment).
type tuiAttached struct {
	cmd *attach.Cmd
	o   attach.Options
	id  string
	ssh bool

	// open, when set, runs as Run begins: what the attach needs held while
	// it runs (a place on the SSH server, the channel's window), given back
	// by done once it has ended. An error refuses the attach.
	open    func() (done func(), err error)
	refused error
}

// SetStdin is what the person types: this terminal locally, the channel's
// one input pump over SSH, which the attach receives from and never reads.
func (x *tuiAttached) SetStdin(r io.Reader) { x.cmd.SetStdin(r) }

// SetStdout is the person's screen. Over SSH the TUI's own, which adds a
// return to each newline, is the channel's beneath it: a session's bytes
// reach the screen as they are.
func (x *tuiAttached) SetStdout(w io.Writer) {
	if n, ok := w.(sshNewlines); ok && x.ssh {
		w = n.w
	}
	x.cmd.SetStdout(w)
}

// SetStderr is where the attach's last line goes: this terminal locally,
// under the TUI's screen once it is back. Over SSH it is the daemon's
// stderr, not the person's, and the line is the TUI's to say instead.
func (x *tuiAttached) SetStderr(w io.Writer) {
	if !x.ssh {
		x.cmd.SetStderr(w)
	}
}

// SetWindow is the screen's size and when it changes, for an attach that
// does not own the terminal: the SSH channel's.
func (x *tuiAttached) SetWindow(size func() (cols, rows int), resized <-chan struct{}) {
	x.cmd.SetWindow(size, resized)
}

// Run attaches until the person leaves, the session ends or the attach is
// lost or refused.
func (x *tuiAttached) Run() error {
	if x.open != nil {
		done, err := x.open()
		if err != nil {
			x.refused = err
			return err
		}
		defer done()
	}
	return x.cmd.Run()
}

// result is how the attach ended: refused before it began, or as it ran.
func (x *tuiAttached) result() attach.Result {
	if x.refused != nil {
		return attach.Result{Why: attach.Refused, Session: rotaclient.Session{ID: x.id}, Err: x.refused}
	}
	return x.cmd.Result()
}

// session is the session the attach showed last, called over SSH as the
// SSH server's list calls it: a terminal the server runs itself has no
// name, so it is called by its label, its folder or its id, which an SSH
// attach finds it by.
func (x *tuiAttached) session() rotaclient.Session {
	s := x.result().Session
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

// Ended is how the attach ended, in the TUI's words. A lost or refused one
// says why as the line an attach ends with says it, its way back included.
func (x *tuiAttached) Ended() tui.AttachEnd {
	r := x.result()
	if x.ssh {
		r.Session = x.session()
	}
	end := attachEnd(r)
	if end.Err != nil {
		end.Err = errors.New(strings.TrimPrefix(r.Line(x.o), "rota: "))
	}
	return end
}

// Said is the one line the attach ended with, the same words in every tab
// (M14): a leave, an end with its code, an end with none, or why it was
// lost or refused.
func (x *tuiAttached) Said() string { return tuiSessionsSaid(x.Ended()) }

// tuiSessionsSaid is end in Said's words, which are the words the Accounts
// tab's toast says for the same end (tui's heldEnded).
func tuiSessionsSaid(end tui.AttachEnd) string {
	switch {
	case end.Detached:
		return fmt.Sprintf("left session %s; it keeps running", end.Session)
	case end.Err != nil:
		return attach.OneLine(end.Err.Error())
	case end.Code < 0:
		return fmt.Sprintf("session %s was interrupted", end.Session)
	}
	return fmt.Sprintf("session %s ended (exit %d)", end.Session, end.Code)
}

// tuiSessionsWindow is the SSH channel's latest size, for the attaches the
// Sessions tab makes, which are handed no window of their own. It reads
// the channel's sizes as they come, the one reader of them, and hands each
// on to the TUI, which reads what it hands on as it would the channel's.
type tuiSessionsWindow struct {
	mu         sync.Mutex
	cols, rows int
	subs       map[chan struct{}]struct{}
}

// tuiSessionsWatch starts reading sizes, the channel's, from cols×rows. It
// answers the window and the sizes to give the TUI in the channel's place,
// nil when sizes is.
//
// The channel is never kept waiting: each size is taken as it comes, is
// the window's at once, and is handed on to the TUI when it next reads,
// sizes it has not read meanwhile coalesced into the latest. So a slow TUI
// never stalls the channel, and the TUI, which reads on while an attach
// holds the screen, has the latest size once it takes it back. It ends
// once done is closed, or once sizes is closed and the latest size handed
// on, closing what it answered.
func tuiSessionsWatch(done <-chan struct{}, cols, rows int, sizes <-chan [2]int) (*tuiSessionsWindow, <-chan [2]int) {
	w := &tuiSessionsWindow{cols: cols, rows: rows}
	if sizes == nil {
		return w, nil
	}
	out := make(chan [2]int)
	go func() {
		defer close(out)
		var latest [2]int
		var send chan [2]int // out while a size waits to be handed on
		for in := sizes; in != nil || send != nil; {
			select {
			case <-done:
				return
			case sz, ok := <-in:
				if !ok {
					in = nil
					continue
				}
				w.set(sz[0], sz[1])
				latest, send = sz, out
			case send <- latest:
				send = nil
			}
		}
	}()
	return w, out
}

func (w *tuiSessionsWindow) size() (cols, rows int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cols, w.rows
}

// set records a size and signals every watcher when it differs from the
// last. It never blocks.
func (w *tuiSessionsWindow) set(cols, rows int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cols == w.cols && rows == w.rows {
		return
	}
	w.cols, w.rows = cols, rows
	for ch := range w.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// watch is a signal for each change of size, until release.
func (w *tuiSessionsWindow) watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	w.mu.Lock()
	if w.subs == nil {
		w.subs = map[chan struct{}]struct{}{}
	}
	w.subs[ch] = struct{}{}
	w.mu.Unlock()
	return ch, sync.OnceFunc(func() {
		w.mu.Lock()
		delete(w.subs, ch)
		w.mu.Unlock()
	})
}
