package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"

	"github.com/professor93/rota/api"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/store"
	"github.com/professor93/rota/wire"
)

// The TUI over SSH: sshTUI on a TUISession made here as the SSH server
// makes one, reaching an API served in this process as the person a key
// would sign in.

// sshTUI is sshTUIFor's TUI for a daemon with no roots, on the store this
// process names, as the tests open it. It drops daemonStore's error, since
// a test's store is always named.
func sshTUI(ctx context.Context, s sshd.TUISession) error {
	home, terminals, _ := daemonStore()
	return sshTUIIn(ctx, s, false, home, terminals)
}

// tsshMe and tsshEye are the two people: one who may control, one who may
// only watch. Neither is "local": a sign-in by key never is.
var (
	tsshMe  = api.Principal{Name: "me", Role: api.RoleControl, Via: "user"}
	tsshEye = api.Principal{Name: "eye", Role: api.RoleWatch, Via: "user"}
)

// tsshOut is the person's screen, written by the program's goroutines and
// read while they write.
type tsshOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *tsshOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *tsshOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// tsshScreen is a window of cols×rows as a terminal draws what it was sent,
// one string per row.
func tsshScreen(sent string, cols, rows int) []string {
	em := vt.NewEmulator(cols, rows)
	go func() { _, _ = io.Copy(io.Discard, em) }() // the replies it owes nobody
	defer func() {
		if c, ok := em.InputPipe().(io.Closer); ok {
			_ = c.Close()
		}
	}()
	_, _ = em.Write([]byte(sent))
	return strings.Split(em.String(), "\n")
}

// tsshServer is the API on the store ROTA_HOME names, as a daemon serves it,
// with the terminal group on when terminals is.
func tsshServer(t *testing.T, terminals bool) *api.Server {
	t.Helper()
	srv, err := api.New(api.Options{
		Dir: os.Getenv("ROTA_HOME"), Token: "x", RefreshEvery: -1,
		Routes: &api.Routes{API: true, WebSocket: true, Terminal: terminals},
		Log:    slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

// tsshSession is a TUISession for p at cols×rows, as a bare `ssh host`
// on a pty would hand it over, with In a pipe whose writing end it returns.
func tsshSession(t *testing.T, h http.Handler, cols, rows int) (sshd.TUISession, *io.PipeWriter, *tsshOut) {
	t.Helper()
	c, stop := rotaclient.InProcess(h)
	t.Cleanup(stop)
	r, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	out := &tsshOut{}
	return sshd.TUISession{
		In: r, Out: out, Env: []string{"TERM=xterm-256color"},
		Cols: cols, Rows: rows, Client: c,
	}, w, out
}

// tsshStarts puts f where sshTUI starts the TUI, for this test alone.
func tsshStarts(t *testing.T, f func(ctx context.Context, o tui.Options) (tui.Result, error)) {
	t.Helper()
	was := sshStartTUI
	sshStartTUI = f
	t.Cleanup(func() { sshStartTUI = was })
}

// The same TUI bare rota opens, on the person's channel, allowed what the
// key's user may do and no more: the header says who is asking, and a
// watcher is offered no action that changes anything, nor a run. q twice
// ends it, and the channel's command with it.
func TestSSHRunsTheSameModel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bubble Tea reads no keys from an io.Pipe on Windows, and the SSH server runs on linux and macOS")
	}
	shortHome(t) // one claude account, a@x
	srv := tsshServer(t, false)
	const cols, rows = 160, 40
	for _, c := range []struct {
		p      api.Principal
		header string
		offers bool
	}{
		{tsshMe, "me · control", true},
		{tsshEye, "eye · watch", false},
	} {
		t.Run(c.p.Name, func(t *testing.T) {
			s, in, out := tsshSession(t, srv.LocalHandler(&c.p), cols, rows)
			ended := make(chan error, 1)
			go func() { ended <- sshTUI(context.Background(), s) }()
			// The header says the daemon runs once the TUI has asked it,
			// which is a call of its own that a loaded machine may answer
			// after the accounts: until then it says what it knows, none.
			var screen []string
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				screen = tsshScreen(out.String(), cols, rows)
				if strings.Contains(screen[0], c.header) && strings.Contains(screen[0], "● daemon") &&
					strings.HasPrefix(screen[1], "pos") && strings.Contains(strings.Join(screen, "\n"), "a@x") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the TUI over SSH never showed %q, that the daemon runs, and the account:\n%s", c.header, strings.Join(screen, "\n"))
				}
			}
			footer := screen[len(screen)-1]
			for _, k := range []string{"⏎ run", "move up", "max usage", "x out of rotation", "u use first", "n add"} {
				if strings.Contains(footer, k) != c.offers {
					t.Errorf("%s: the footer offering %q is %v, want %v: %q", c.p.Name, k, !c.offers, c.offers, footer)
				}
			}
			if !strings.Contains(footer, "q quit") {
				t.Errorf("the footer has no q: %q", footer)
			}
			go in.Write([]byte("q"))
			time.Sleep(50 * time.Millisecond)
			go in.Write([]byte("q"))
			select {
			case err := <-ended:
				if err != nil {
					t.Fatalf("sshTUI: %v", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("q twice did not end the TUI over SSH")
			}
		})
	}
}

// Over SSH the TUI runs inside the daemon, or the foreground serve, that
// serves the SSH: the daemon always runs, it is this process, and the
// sessions it lists are the person's to see. A listing that fails says why
// and still says it runs. Nothing on the person's own machine is the TUI's:
// it runs nothing here and opens no browser.
func TestSSHSeesTheDaemonAlways(t *testing.T) {
	shortHome(t)
	srv := tsshServer(t, false)
	s, _, out := tsshSession(t, srv.LocalHandler(&tsshEye), 100, 30)
	resize := make(chan [2]int)
	s.Resize = resize
	var got tui.Options
	var daemon tui.Daemon
	var sized [2]int
	tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		got, daemon = o, o.Daemon(ctx)
		if o.Resize == nil {
			return tui.Result{}, nil // the second TUI below, on a channel with no sizes
		}
		// The channel's sizes reach the TUI, the last one included, through
		// the reader the Sessions tab's attaches follow too; read late, the
		// TUI is handed the latest, and the channel never waits on it.
		for _, sz := range [][2]int{{90, 25}, {91, 26}} {
			select {
			case resize <- sz:
			case <-time.After(5 * time.Second):
				t.Error("the channel's size was not taken")
			}
		}
		for deadline := time.After(5 * time.Second); sized != [2]int{91, 26}; {
			select {
			case sized = <-o.Resize:
			case <-deadline:
				return tui.Result{}, nil
			}
		}
		return tui.Result{}, nil
	})
	if err := sshTUI(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	if !got.Remote || got.Host != host || got.Cwd != home {
		t.Errorf("remote %v, host %q, cwd %q; want remote on %q for %q", got.Remote, got.Host, got.Cwd, host, home)
	}
	// The screen is the channel's, each newline given its return.
	if got.In != s.In || got.Out != io.Writer(sshNewlines{s.Out}) || got.Cols != 100 || got.Rows != 30 || sized != [2]int{91, 26} ||
		strings.Join(got.Env, " ") != "TERM=xterm-256color" {
		t.Errorf("the TUI was not started on the session's terminal: %+v", got)
	}
	if got.Backend == nil || got.Daemon == nil || got.Attach == nil {
		t.Errorf("the TUI was started without its Backend, Daemon or Attach")
	}
	if got.Exec != nil || got.OpenURL != nil {
		t.Errorf("the TUI over SSH may run something or open a browser on the daemon's machine")
	}
	if !daemon.Running || daemon.PID != os.Getpid() || daemon.Err != "" || len(daemon.Live) != 0 {
		t.Errorf("Daemon says %+v; want it running as this process, holding nothing", daemon)
	}
	if out.String() != "" {
		t.Errorf("a TUI that left nothing open said %q", out.String())
	}

	// The sessions cannot be listed: it still runs.
	broken := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/terminals" {
			http.Error(w, `{"error":"no"}`, http.StatusInternalServerError)
			return
		}
		srv.LocalHandler(&tsshEye).ServeHTTP(w, r)
	})
	s, _, _ = tsshSession(t, broken, 100, 30)
	if err := sshTUI(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if !daemon.Running || daemon.Err == "" || len(daemon.Live) != 0 {
		t.Errorf("a failed listing says %+v; want it running, and why", daemon)
	}
}

// A login put aside and never finished stays parked on the daemon's machine
// when the TUI over SSH ends: the person is told for how long, the command
// that finishes it, and that it is run there, not where they sit.
func TestSSHLeavesAPendingLoginOnTheHost(t *testing.T) {
	t.Setenv("ROTA_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no vendor CLI anywhere
	srv := tsshServer(t, false)
	host, _ := os.Hostname()
	for _, c := range []struct {
		name string
		ago  time.Duration
		left string
	}{
		{"just begun", 0, strconv.Itoa(int(loginTTL/time.Minute)) + "m"},
		{"run out", loginTTL + time.Minute, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, out := tsshSession(t, srv.LocalHandler(&tsshMe), 80, 24)
			tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
				l, err := o.Backend.BeginLogin(ctx, tui.LoginBegin{Provider: "t-cli-fake"})
				if err != nil {
					t.Fatal(err)
				}
				l.CreatedAt -= c.ago.Milliseconds()
				return tui.Result{Pending: &l}, nil
			})
			if err := sshTUI(context.Background(), s); err != nil {
				t.Fatal(err)
			}
			if c.left == "" {
				if out.String() != "" {
					t.Fatalf("a login that has run out: %q", out.String())
				}
				return
			}
			// The channel's terminal is raw: the line ends with a return.
			want := `^The login stays open for ` + c.left + `: rota login [0-9a-f]{6} <key>; run it on ` + regexp.QuoteMeta(host) + "\r\n$"
			if !regexp.MustCompile(want).MatchString(out.String()) {
				t.Fatalf("on the way out: %q, want %s", out.String(), want)
			}
		})
	}
}

// The TUI's own failure is the channel's, said as any command's is; one
// that comes from the channel or the server going is nobody's to read.
func TestSSHSaysTheTUIsFailureOnlyWhileSomebodyIsThere(t *testing.T) {
	shortHome(t)
	srv := tsshServer(t, false)
	s, _, _ := tsshSession(t, srv.LocalHandler(&tsshMe), 80, 24)
	tsshStarts(t, func(context.Context, tui.Options) (tui.Result, error) {
		return tui.Result{}, io.ErrUnexpectedEOF
	})
	if err := sshTUI(context.Background(), s); err != io.ErrUnexpectedEOF {
		t.Fatalf("sshTUI: %v, want the TUI's own error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sshTUI(ctx, s); err != nil {
		t.Fatalf("sshTUI once its channel has gone: %v, want nothing", err)
	}
}

// Remote Control is this machine's own user's to change. The local TUI's
// server answers it as that user (Via "local"), so its form changes the
// setting; the TUI over SSH answers as the key's person (Via "user"), and
// the server refuses the change there, which its form never sends anyway.
func TestOnlyTheLocalTUIChangesRemoteControl(t *testing.T) {
	shortHome(t)
	t.Setenv("PATH", t.TempDir())
	tuiAt(t, true)
	var changed bool
	var err error
	tuiStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		var a wire.Account
		a, err = o.Backend.Change(ctx, 1, tui.Change{RemoteControl: new(true)})
		changed = a.RemoteControl
		return tui.Result{}, nil
	})
	var out, errs bytes.Buffer
	if code := run(nil, &out, &errs); code != 0 {
		t.Fatalf("bare rota: %d %q", code, errs.String())
	}
	if err != nil || !changed {
		t.Fatalf("the local TUI's change of remote_control: %v %v", changed, err)
	}
	st, err := store.Open(os.Getenv("ROTA_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	on := st.Find(1).RemoteControl
	st.Close()
	if !on {
		t.Fatal("the local TUI's change of remote_control was not kept")
	}

	srv := tsshServer(t, false)
	s, _, _ := tsshSession(t, srv.LocalHandler(&tsshMe), 100, 30)
	tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		_, err = o.Backend.Change(ctx, 1, tui.Change{RemoteControl: new(false)})
		return tui.Result{}, nil
	})
	if err := sshTUI(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	var no *rotaclient.Refusal
	if !errors.As(err, &no) || no.Status != 403 || !strings.Contains(no.Message, "remote_control is taken only over the control socket") {
		t.Fatalf("over SSH a change of remote_control: %v", err)
	}
}
