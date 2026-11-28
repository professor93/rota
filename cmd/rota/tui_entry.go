package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/pty"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/store"
)

// tuiTerminal says whether bare rota opens the TUI on these two ends: only
// when both are a terminal, the terminal is not a dumb one, and this is
// Linux or macOS (R4). Anywhere else bare rota prints the short usage, as
// it always has. A variable so a test can say yes for a buffer.
var tuiTerminal = func(in io.Reader, out io.Writer) bool {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return false
	}
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, ok := in.(*os.File)
	fo, ok2 := out.(*os.File)
	return ok && ok2 && isTerminal(fi) && isTerminal(fo)
}

// startTUI runs the TUI, and tuiServer makes the API it is answered by.
// Variables so a test can stand in for the one and see what the other is
// made with.
var (
	startTUI  = tui.Run
	tuiServer = api.New
)

// tuiRunCap is how long a run the local TUI starts may go on, one that
// stays open as well: a day, where the API's own default would cut an Ask
// at ten minutes and a foreground `rota run` is never cut at all.
const tuiRunCap = 24 * time.Hour

// quitSayAfter is how long quitting may wait silently for what the server
// in the TUI still has under way before it says so.
var quitSayAfter = time.Second

// openTUI is bare rota on a terminal: the TUI, answered by rota's own API
// served inside this process to the local principal (R1). No port and no
// socket is opened for it, and no daemon is started or claimed; the daemon,
// when one runs, is asked only for the sessions it holds.
//
// The signals a command's look at its accounts takes (interrupted) are this
// process's from the start until the server has stopped: the TUI refreshes
// accounts in this process, and a signal's default would end it between a
// provider's answer and the save, with the token it replaced already spent.
// A hang-up — the window closed — or a terminate ends the TUI as quitting
// does, and the command as interrupted ends one, with 130. An interrupt is
// Bubble Tea's while the program runs (a ^C typed into a CLI the TUI has
// handed the terminal to reaches this process too, and is the CLI's), and
// once it has ended is let pass, so the wait for the save finishes; the
// line quitSaid says tells what it is waiting for.
func (c *cli) openTUI() error {
	home, terminals, err := daemonStore()
	if err != nil {
		return err
	}
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	sigs := make(chan os.Signal, 4)
	release := tuiSignals(sigs, interruptSignals()...)
	defer release()
	cut := make(chan struct{})
	ended := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case sig := <-sigs:
				if sig == syscall.SIGHUP || sig == syscall.SIGTERM {
					select {
					case <-cut:
					default:
						close(cut)
						hangUp()
					}
				}
			case <-ended:
				return
			}
		}
	}()
	defer func() {
		close(ended)
		<-watched
	}()

	srv, err := tuiServer(api.Options{
		Dir:          home,
		Token:        rand.Text(),
		RefreshEvery: -1,
		Routes:       &api.Routes{API: true, WebSocket: true, Health: true},
		Timeout:      tuiRunCap,
		InputTimeout: tuiRunCap,
		Log:          slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return err
	}
	cl, stop := rotaclient.InProcess(srv.LocalHandler(&ctlControl))
	quit := sync.OnceFunc(func() {
		stop()
		srv.Stop()
	})
	// The wait is counted from the program's end, the screen given back:
	// the TUI leaving what it holds open is part of it.
	said := &quitSaid{w: c.err}
	defer said.done()
	defer quit() // a panic out of the TUI still waits for the save
	host, _ := os.Hostname()
	res, err := startTUI(ctx, tui.Options{
		Backend: tui.NewHTTP(cl.HTTP(), "http://rota"),
		In:      c.in,
		Out:     c.out,
		Daemon:  localDaemon(terminals),
		Exec:    selfCmd,
		Attach:  localAttach(terminals),
		OpenURL: localBrowser(),
		Host:    host,
		Ended:   said.begin,
	})
	said.begin() // a TUI that ended without saying so has ended now
	quit()
	said.done()
	if l := res.Pending; l != nil {
		// The TUI's reading of the login carries no state, and finishLater
		// needs none: the id and the kind say the command (R18). One that
		// has run out is open for nobody, and is not offered.
		if ends := time.UnixMilli(l.CreatedAt).Add(loginTTL); time.Now().Before(ends) {
			fmt.Fprintf(c.err, "The login stays open for %s: %s\n", timeLeft(ends), finishLater(&rota.Login{ID: l.ID, Kind: l.Kind}))
		}
	}
	select {
	case <-cut:
		return errInterrupted
	default:
	}
	if errors.Is(err, tea.ErrInterrupted) {
		return errInterrupted
	}
	return err
}

// tuiSignals has c told of sigs until release is called: signal.Notify, a
// variable so a test can send the signals itself.
var tuiSignals = func(c chan<- os.Signal, sigs ...os.Signal) (release func()) {
	signal.Notify(c, sigs...)
	return func() { signal.Stop(c) }
}

// quitSaid is the line quitting says when its wait goes on: the TUI leaving
// what it holds open, then the server's stop, which waits for a refresh
// under way to be answered and saved, up to store.RefreshTimeout, and for a
// run kept open to be closed. begin starts the count, once; once
// quitSayAfter has passed with done not yet called, the line is said on w,
// once, so that nobody takes a TUI that has gone for one that hangs.
// Nothing is said after done.
type quitSaid struct {
	w     io.Writer
	mu    sync.Mutex
	t     *time.Timer
	ended bool
}

func (q *quitSaid) begin() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.t != nil || q.ended {
		return
	}
	q.t = time.AfterFunc(quitSayAfter, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if !q.ended {
			fmt.Fprintln(q.w, "rota: waiting for what the TUI started to finish, a refresh being saved among it")
		}
	})
}

func (q *quitSaid) done() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ended = true
	if q.t != nil {
		q.t.Stop()
	}
}

// localDaemon is what the header says about this store's daemon. When one
// holds the lock it is asked over its socket for the sessions it holds, as
// `rota list --sessions` asks it. When none does, the holders still running
// are read from their records: a session outlives the daemon that started
// it, and is still there to attach to. Each call ends when ctx does and
// leaves nothing running behind it.
func localDaemon(terminals string) func(ctx context.Context) tui.Daemon {
	return func(ctx context.Context) tui.Daemon {
		d, running := holdwire.RunningDaemon(terminals)
		if !running {
			return heldLeft(terminals)
		}
		out := tui.Daemon{Running: true, PID: d.PID}
		if err := ctx.Err(); err != nil {
			out.Err = err.Error()
			return out
		}
		cl, err := rotaclient.DialNow(terminals)
		if errors.Is(err, rotaclient.ErrNoDaemon) {
			return heldLeft(terminals) // it stopped meanwhile
		}
		if err != nil {
			out.Err = err.Error()
			return out
		}
		sessions, err := daemonSessions(ctx, cl)
		if err != nil {
			out.Err = err.Error()
			return out
		}
		out.Live = liveSessions(sessions)
		return out
	}
}

// liveSessions is the sessions the daemon listed that are still running.
func liveSessions(sessions []rotaclient.Session) []tui.Live {
	var live []tui.Live
	for _, s := range sessions {
		if s.Ended == nil {
			live = append(live, tui.Live{ID: s.ID, Name: s.Name, Account: s.Account})
		}
	}
	return live
}

// daemonSessions is the client's List under ctx: GET /v1/terminals, cut
// short when ctx ends, where List keeps going for its own thirty seconds.
func daemonSessions(ctx context.Context, cl *rotaclient.Client) ([]rotaclient.Session, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://rota/v1/terminals", nil)
	if err != nil {
		return nil, err
	}
	resp, err := cl.HTTP().Do(req)
	if err != nil {
		// The URL is the client's own, and says nothing.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("the rota daemon did not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the rota daemon answered %s", resp.Status)
	}
	var doc struct {
		Terminals []rotaclient.Session `json:"terminals"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("the rota daemon's sessions could not be read: %w", err)
	}
	return doc.Terminals, nil
}

// heldLeft is no daemon, and the sessions whose holders still run.
func heldLeft(terminals string) tui.Daemon {
	var out tui.Daemon
	for _, r := range holdwire.Scan(terminals) {
		if r.State == holdwire.StateLive && r.Meta != nil {
			out.Live = append(out.Live, tui.Live{ID: r.ID, Name: r.Name(), Account: r.Meta.Account})
		}
	}
	return out
}

// localAttach is ⏎ on an account in a local TUI while the store's daemon
// runs: a held session on the account, opened as `rota run <id> --detach`
// opens one, in this folder, with this process's environment less its
// secrets and at the TUI's size; then an attach to it, as `rota run
// --attach` makes one, which the TUI hands this terminal to. The chord
// leaves it with the session still running. The attach settles the
// replies the terminal still owes the TUI first, shows the chord's card to
// whoever has not seen it, dials the daemon again when it goes, and passes
// over the held session this TUI itself runs in. It follows this
// terminal's own window, so resized is not read.
//
// A daemon not running is tui.ErrNoDaemon, and the TUI then runs the CLI
// here. A refusal is the daemon's sentence: one for an account another
// session runs names that session.
func localAttach(terminals string) func(ctx context.Context, account int, size func() (cols, rows int), resized <-chan struct{}) (tui.Attached, error) {
	return func(ctx context.Context, account int, size func() (cols, rows int), _ <-chan struct{}) (tui.Attached, error) {
		if !pty.Supported {
			return nil, holdwire.ErrPlatform
		}
		cl, err := rotaclient.Dial(terminals)
		if errors.Is(err, rotaclient.ErrNoDaemon) {
			return nil, tui.ErrNoDaemon
		}
		if err != nil {
			return nil, err
		}
		req := rotaclient.Create{Account: account}
		if req.Env, err = absoluteDirs(store.HostEnv()); err != nil {
			return nil, err
		}
		if req.Cwd, err = os.Getwd(); err != nil {
			return nil, err
		}
		req.Cols, req.Rows = heldSize(size)
		// The person may have quit while the daemon was dialled: no session
		// is opened for nobody to see.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, err := cl.Create(req)
		if err != nil {
			return nil, err
		}
		// Create takes no context and can wait on a holder for a minute: a
		// TUI quit meanwhile would leave a session nobody saw, so it is
		// stopped. A process that has gone by then cannot, and leaves it
		// held and listed, as --detach does.
		if err := ctx.Err(); err != nil {
			_ = cl.Stop(s.ID)
			return nil, err
		}
		inside, err := heldSessionOf(os.Getpid(), terminals)
		if err != nil {
			inside = ""
		}
		return tuiAttach{attach.Command(cl, s.ID, attach.Options{
			Key:    attach.DaemonKey(terminals),
			Settle: true,
			Teach:  attach.TaughtFile(terminals),
			Redial: func() (*rotaclient.Client, error) { return rotaclient.Dial(terminals) },
			Inside: inside,
		})}, nil
	}
}

// heldSize is the size a session ⏎ opens starts at: the TUI's, else this
// terminal's own, else --detach's when neither can say. Never 0×0.
func heldSize(size func() (cols, rows int)) (cols, rows uint16) {
	if c, r := size(); c > 0 && r > 0 && c <= math.MaxUint16 && r <= math.MaxUint16 {
		return uint16(c), uint16(r)
	}
	if c, r, err := pty.Size(os.Stdin); err == nil && c > 0 && r > 0 {
		return c, r
	}
	return detachCols, detachRows
}

// tuiAttach is an attach as the TUI hands it the terminal, saying how it
// ended in the TUI's words. A lost or refused attach is said by its own
// last line, which names the session and how to come back.
type tuiAttach struct{ *attach.Cmd }

func (x tuiAttach) Ended() tui.AttachEnd { return attachEnd(x.Result()) }

// attachEnd is r in the TUI's words.
func attachEnd(r attach.Result) tui.AttachEnd {
	end := tui.AttachEnd{Session: attach.OneLine(r.Session.Name)}
	if end.Session == "" {
		end.Session = attach.OneLine(r.Session.ID)
	}
	switch r.Why {
	case attach.Detached:
		end.Detached = true
	case attach.Ended:
		end.Code = r.Code
	default:
		end.Err = errors.New(strings.TrimPrefix(r.Line(attach.Options{}), "rota: "))
	}
	return end
}

// selfCmd is this rota with args, on the environment it has and nothing
// more. Its three ends are left for Bubble Tea to fill in when it hands the
// terminal over.
func selfCmd(args ...string) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = os.Environ()
	return cmd
}

// browserOS and browserCommands are where a browser is opened from, and
// with what: variables so a test can point them at a fake.
var (
	browserOS       = runtime.GOOS
	browserCommands = map[string]string{"darwin": "open", "linux": "xdg-open"}
)

// browserWait is how long an opener is given to say it failed. One still
// running after it, as xdg-open waiting on a browser it started, is taken
// as having opened the page.
var browserWait = 5 * time.Second

// localBrowser opens a page in a browser on this machine (R19): open on macOS,
// and xdg-open on Linux when a display is there to show one. Elsewhere it
// is nil, and the TUI offers no o.
func localBrowser() func(url string) error {
	switch browserOS {
	case "darwin":
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return nil
		}
	default:
		return nil
	}
	name := browserCommands[browserOS]
	if name == "" {
		return nil
	}
	return func(url string) error {
		cmd := browserCmd(name, url)
		if err := cmd.Start(); err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }() // reaps it, however long it runs
		t := time.NewTimer(browserWait)
		defer t.Stop()
		select {
		case err := <-done:
			return err
		case <-t.C:
			return nil
		}
	}
}

// browserCmd is the opener with the URL as its one argument, no shell
// between: nothing in a URL is ever read as a command. Its ends are
// /dev/null, so nothing it says lands on the TUI's screen.
func browserCmd(name, url string) *exec.Cmd {
	return exec.Command(name, url)
}
