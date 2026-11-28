//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/fakecli"
)

// tsshPump is a channel's one reader as an attach receives from it: each
// chunk typed, on Input.
type tsshPump struct{ c chan []byte }

func (p *tsshPump) Input() <-chan []byte     { return p.c }
func (p *tsshPump) Read([]byte) (int, error) { return 0, io.EOF }

// typ types s, or fails once nobody has received it in five seconds.
func (p *tsshPump) typ(t *testing.T, s string) {
	t.Helper()
	select {
	case p.c <- []byte(s):
	case <-time.After(5 * time.Second):
		t.Fatalf("nobody received %q", s)
	}
}

// tsshRig is the API with the terminal group on, running its terminals
// itself, over the store shortHome makes, whose one account runs the tty
// fake as claude. Every create it is sent is kept, as its JSON reads.
type tsshRig struct {
	srv *api.Server
	c   *rotaclient.Client // me, to see what was done

	mu      sync.Mutex
	created []map[string]any
}

func tsshTerminals(t *testing.T) *tsshRig {
	t.Helper()
	shortHome(t)
	bin := t.TempDir()
	fakecli.Install(t, bin, "claude", fakecli.Spec{Tty: true})
	t.Setenv("PATH", bin)
	r := &tsshRig{srv: tsshServer(t, true)}
	c, stop := rotaclient.InProcess(r.srv.LocalHandler(&tsshMe))
	t.Cleanup(stop)
	r.c = c
	return r
}

// as is the API as p, keeping each create.
func (r *tsshRig) as(p api.Principal) http.Handler {
	h := r.srv.LocalHandler(&p)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/terminals" {
			raw, _ := io.ReadAll(req.Body)
			var doc map[string]any
			_ = json.Unmarshal(raw, &doc)
			r.mu.Lock()
			r.created = append(r.created, doc)
			r.mu.Unlock()
			req.Body = io.NopCloser(bytes.NewReader(raw))
		}
		h.ServeHTTP(w, req)
	})
}

func (r *tsshRig) creates() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.created...)
}

// tsshOptions starts sshTUI on s and gives the Options it started the TUI
// with; the TUI stays open until the test ends.
func tsshOptions(t *testing.T, s sshd.TUISession) tui.Options {
	t.Helper()
	got := make(chan tui.Options, 1)
	quit := make(chan struct{})
	tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		got <- o
		<-quit
		return tui.Result{}, nil
	})
	ended := make(chan error, 1)
	go func() { ended <- sshTUI(context.Background(), s) }()
	t.Cleanup(func() {
		close(quit)
		<-ended
	})
	select {
	case o := <-got:
		return o
	case <-time.After(10 * time.Second):
		t.Fatal("sshTUI never started the TUI")
		return tui.Options{}
	}
}

// tsshPlaces counts the places an attach takes, as the SSH server's Slot
// gives them.
type tsshPlaces struct{ n atomic.Int32 }

func (p *tsshPlaces) slot() (func(), error) {
	p.n.Add(1)
	var once sync.Once
	return func() { once.Do(func() { p.n.Add(-1) }) }, nil
}

// ⏎ over SSH opens a held session for the person, at the window's size and
// with the daemon's environment, none sent from here, and attaches to it
// on the channel: the chord is the server's, the card is shown to a person
// not yet shown it, the attach takes one of the server's places until it
// ends, what is typed reaches the CLI, and Ctrl-\ d leaves it running. The
// line the attach ends with is the TUI's to show, never written to the
// daemon's stderr.
func TestSSHAttachStartsAHeldSessionAndAttaches(t *testing.T) {
	r := tsshTerminals(t)
	s, _, _ := tsshSession(t, r.as(tsshMe), 120, 40)
	places := &tsshPlaces{}
	asked := make(chan string, 4)
	s.Key, s.Slot = attach.DefaultKey, places.slot
	s.Taught = func(person string) bool { asked <- person; return true }
	o := tsshOptions(t, s)

	size := func() (int, int) { return 100, 30 }
	att, err := o.Attach(context.Background(), 1, size, nil)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if n := places.n.Load(); n != 1 {
		t.Fatalf("an attach about to run holds %d places, want 1", n)
	}
	creates := r.creates()
	if len(creates) != 1 {
		t.Fatalf("%d creates were sent, want 1", len(creates))
	}
	if doc := creates[0]; doc["account"] != float64(1) || doc["cols"] != float64(100) || doc["rows"] != float64(30) || doc["env"] != nil {
		t.Fatalf("the create sent %v; want account 1 at 100×30 and no env", doc)
	}
	pump := &tsshPump{c: make(chan []byte)}
	var screen, stderr tsshOut
	att.SetStdin(pump)
	att.SetStdout(&screen)
	att.SetStderr(&stderr)
	ran := make(chan error, 1)
	go func() { ran <- att.Run() }()
	tsshWait(t, &screen, "ready 100x30")
	select {
	case who := <-asked:
		if who != "me" {
			t.Errorf("Taught was asked about %q, want me", who)
		}
	case <-time.After(5 * time.Second):
		t.Error("Taught was never asked")
	}
	pump.typ(t, "hi\r")
	tsshWait(t, &screen, "got:hi")
	pump.typ(t, "\x1cd")
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Ctrl-\\ d: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Ctrl-\\ d never ended the attach")
	}
	end := att.Ended()
	all, err := r.c.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("list: %v %+v", err, all)
	}
	if !end.Detached || end.Err != nil || end.Session == "" || (end.Session != all[0].Name && end.Session != all[0].ID) {
		t.Errorf("Ended says %+v; want detached from %q", end, all[0].Name)
	}
	if all[0].Ended != nil {
		t.Errorf("the session did not go on: %+v", all[0])
	}
	if n := places.n.Load(); n != 0 {
		t.Errorf("after the attach %d places are held, want none", n)
	}
	if stderr.String() != "" {
		t.Errorf("the attach wrote %q to the stderr it was given", stderr.String())
	}
}

// A sign-in that may only watch starts nothing, and takes no place to be
// told so by the API. Its attach is a watch: nothing it types reaches the
// CLI, which the API refuses anyway.
func TestSSHAWatchersAttachIsAWatch(t *testing.T) {
	r := tsshTerminals(t)
	s, _, _ := tsshSession(t, r.as(tsshEye), 100, 30)
	places := &tsshPlaces{}
	s.Slot = places.slot
	o := tsshOptions(t, s)
	size := func() (int, int) { return 80, 24 }
	if _, err := o.Attach(context.Background(), 1, size, nil); err == nil || !strings.Contains(err.Error(), "may only watch") {
		t.Fatalf("a watcher's Attach: %v; want the API's refusal", err)
	}
	if n := places.n.Load(); n != 0 {
		t.Errorf("a watcher's refused start holds %d places", n)
	}
	if all, err := r.c.List(); err != nil || len(all) != 0 {
		t.Fatalf("a watcher started %+v (%v)", all, err)
	}

	// me starts one; eye's attach to it, as the TUI makes one, watches.
	held, err := r.c.Create(rotaclient.Create{Account: 1, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	a := &sshAttacher{s: s, who: tui.NewHTTP(s.Client.HTTP(), "http://rota").Who}
	watch, err := a.watching(context.Background())
	if err != nil || !watch {
		t.Fatalf("eye watching: %v %v", watch, err)
	}
	att := a.command(held.ID, watch, size, nil, func() {})
	pump := &tsshPump{c: make(chan []byte)}
	var screen tsshOut
	att.SetStdin(pump)
	att.SetStdout(&screen)
	ran := make(chan error, 1)
	go func() { ran <- att.Run() }()
	tsshWait(t, &screen, "ready 80x24")
	pump.typ(t, "x\r")
	time.Sleep(200 * time.Millisecond)
	tm, err := r.c.Attach(held.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()
	if err := tm.Type([]byte("y\r")); err != nil {
		t.Fatal(err)
	}
	tsshWait(t, &screen, "got:y")
	if strings.Contains(screen.String(), "got:x") {
		t.Errorf("the watcher's keys reached the CLI: %q", screen.String())
	}
	pump.typ(t, "\x1cd")
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Ctrl-\\ d: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Ctrl-\\ d never ended the watch")
	}
	if end := att.Ended(); !end.Detached {
		t.Errorf("Ended says %+v; want detached", end)
	}
}

// An attach that cannot be made gives its place back, and says why in the
// line an attach ends with, for the TUI to show.
func TestSSHARefusedAttachSaysWhyAndGivesItsPlaceBack(t *testing.T) {
	r := tsshTerminals(t)
	s, _, _ := tsshSession(t, r.as(tsshMe), 100, 30)
	places := &tsshPlaces{}
	s.Slot = places.slot
	o := tsshOptions(t, s)
	size := func() (int, int) { return 80, 24 }
	// No account 7: the create is refused and the place given back.
	if _, err := o.Attach(context.Background(), 7, size, nil); err == nil {
		t.Fatal("an attach to an account there is none of was made")
	}
	if n := places.n.Load(); n != 0 {
		t.Errorf("a refused create holds %d places", n)
	}
	// The server has no place left: nothing is started.
	s.Slot = func() (func(), error) { return nil, io.ErrShortBuffer }
	o = tsshOptions(t, s)
	if _, err := o.Attach(context.Background(), 1, size, nil); err != io.ErrShortBuffer {
		t.Fatalf("with no place: %v", err)
	}
	if all, _ := r.c.List(); len(all) != 0 {
		t.Fatalf("with no place a session was started: %+v", all)
	}
	// An attach to a session gone: refused, with the line's why.
	s.Slot = places.slot
	a := &sshAttacher{s: s}
	att := a.command("0123456789abcdef", false, size, nil, func() {})
	att.SetStdin(&tsshPump{c: make(chan []byte)})
	att.SetStdout(io.Discard)
	if err := att.Run(); err == nil {
		t.Fatal("an attach to no session ran")
	}
	if end := att.Ended(); end.Detached || end.Err == nil || strings.HasPrefix(end.Err.Error(), "rota: ") {
		t.Errorf("Ended says %+v; want why, as the line says it", end)
	}
}

// An attach from the TUI that is lost says the way back as the SSH server's
// own attach does: typed after `ssh -t host`, so a name a shell would
// change, or one zsh reads as a command's path, is given as the session's
// id, and a plain one as it is.
func TestSSHALostAttachSaysAWayBackTypedAsItIs(t *testing.T) {
	r := tsshTerminals(t)
	for _, c := range []struct{ label, word string }{
		{"fix login bug", ""}, // "" is the session's id
		{"=api", ""},
		{"api", "api"},
	} {
		t.Run(c.label, func(t *testing.T) {
			held, err := r.c.Create(rotaclient.Create{Account: 1, Label: c.label, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.c.Stop(held.ID) })
			cl, stop := rotaclient.InProcess(r.srv.LocalHandler(&tsshMe))
			defer stop()
			a := &sshAttacher{s: sshd.TUISession{Client: cl}}
			att := a.command(held.ID, false, func() (int, int) { return 80, 24 }, nil, func() {})
			var screen tsshOut
			att.SetStdin(&tsshPump{c: make(chan []byte)})
			att.SetStdout(&screen)
			ran := make(chan error, 1)
			go func() { ran <- att.Run() }()
			tsshWait(t, &screen, "ready 80x24")
			stop() // the link to the daemon goes
			select {
			case <-ran:
			case <-time.After(20 * time.Second):
				t.Fatal("the attach never ended with its link")
			}
			end := att.Ended()
			word := c.word
			if word == "" {
				word = held.ID
			}
			if end.Err == nil || !strings.HasSuffix(end.Err.Error(), "; attach "+word+" tries again") {
				t.Fatalf("Ended says %+v; want the way back by %q", end, word)
			}
		})
	}
}

// The places an attach took and never ran with are given back when the TUI
// ends.
func TestSSHGivesBackThePlacesOfAttachesNeverRun(t *testing.T) {
	r := tsshTerminals(t)
	s, _, _ := tsshSession(t, r.as(tsshMe), 100, 30)
	places := &tsshPlaces{}
	s.Slot = places.slot
	attached := make(chan error, 1)
	tsshStarts(t, func(ctx context.Context, o tui.Options) (tui.Result, error) {
		_, err := o.Attach(ctx, 1, func() (int, int) { return 80, 24 }, nil)
		attached <- err
		return tui.Result{}, nil
	})
	if err := sshTUI(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
	if n := places.n.Load(); n != 0 {
		t.Errorf("after the TUI ended %d places are held", n)
	}
}

// The TUI the SSH server is handed runs an Ask with no folder of its own in
// the home of the daemon's user, unless the daemon confines runs to roots:
// then it sends none, and the API picks the first root, where it would
// refuse the home.
func TestSSHAskRunsInTheFirstRootWhereRunsAreConfined(t *testing.T) {
	shortHome(t)
	srv := tsshServer(t, false)
	home, _ := os.UserHomeDir()
	for _, c := range []struct {
		roots []string
		want  string
	}{{nil, home}, {[]string{t.TempDir()}, ""}} {
		cfg := api.DefaultConfig()
		cfg.SSH.Enabled = true
		cfg.Runs.Roots = c.roots
		o, err := sshOptions(cfg, t.TempDir(), t.TempDir(), srv, nil)
		if err != nil {
			t.Fatal(err)
		}
		s, _, _ := tsshSession(t, srv.LocalHandler(&tsshMe), 100, 30)
		var got tui.Options
		tsshStarts(t, func(_ context.Context, o tui.Options) (tui.Result, error) {
			got = o
			return tui.Result{}, nil
		})
		if err := o.TUI(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if !got.Remote || got.Cwd != c.want {
			t.Errorf("roots %q: remote %v, cwd %q; want %q", c.roots, got.Remote, got.Cwd, c.want)
		}
	}
}

// tsshWait waits until the screen has shown want.
func tsshWait(t *testing.T, screen *tsshOut, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(screen.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%q never showed; it showed %q", want, screen.String())
		}
	}
}

// tsshBare is the SSH server as the daemon runs it (sshOptions) over srv,
// with me signed in by key, and a bare `ssh` on a cols×rows terminal open
// to it, showing the TUI.
func tsshBare(t *testing.T, srv *api.Server, cols, rows int) *sshwTerm {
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
	if o.TUI == nil {
		t.Fatal("the SSH server has no TUI")
	}
	server, err := sshd.Listen(o)
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve()
	t.Cleanup(func() { server.Close() })
	c := sshwDial(t, server.Addr(), server.Fingerprint(), key)
	a := sshwOpen(t, c, "", cols, rows)
	tsshShows(t, a, "", cols, rows)
	return a
}

// tsshShows waits until a's screen shows the TUI's header as me, and the
// account, and no longer shows gone.
func tsshShows(t *testing.T, a *sshwTerm, gone string, cols, rows int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		screen := tsshScreen(a.out.String(), cols, rows)
		all := strings.Join(screen, "\n")
		if strings.Contains(screen[0], "me · control") && strings.HasPrefix(screen[1], "pos") && strings.Contains(all, "a@x") && (gone == "" || !strings.Contains(all, gone)) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the TUI never showed over SSH:\n%s\nstderr %q", strings.Join(screen, "\n"), a.err.String())
		}
	}
}

// tsshQuit presses q twice, and the channel's command ends, exit 0.
func tsshQuit(t *testing.T, a *sshwTerm) {
	t.Helper()
	a.typ("q")
	time.Sleep(50 * time.Millisecond)
	a.typ("q")
	if code := a.end(); code != 0 {
		t.Fatalf("q twice: exit %d; stderr %q", code, a.err.String())
	}
}

// A bare `ssh` on a terminal, to the SSH server as the daemon runs it,
// opens the TUI, as the person the key belongs to; q twice ends it, exit 0.
func TestABareSSHOpensTheTUI(t *testing.T) {
	shortHome(t)
	a := tsshBare(t, tsshServer(t, true), 120, 40)
	tsshQuit(t, a)
}

// ⏎ in the TUI over SSH, end to end: the channel's one reader goes from the
// TUI to the attach and back with nothing lost. The session opens at the
// TUI's size. A window-change while attached reaches the attach, and
// Ctrl-\ z fits the session to it. What is typed reaches the CLI, and the
// session's bytes reach the channel as they are, with no return added to
// a newline as the TUI's own output has. Ctrl-\ d comes back to the TUI,
// drawn at the new size and reading keys again, and the session goes on.
func TestSSHEnterAttachesAndComesBack(t *testing.T) {
	r := tsshTerminals(t)
	a := tsshBare(t, r.srv, 120, 40)
	a.typ("\r")
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(a.out.String(), "ready 120x40"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("⏎ never attached; the TUI showed:\n%s", strings.Join(tsshScreen(a.out.String(), 120, 40), "\n"))
		}
	}
	a.wait("rota: to leave, press Ctrl-\\ then d; the session goes on")
	start := len(a.out.String())
	if err := a.sess.WindowChange(30, 100); err != nil {
		t.Fatal(err)
	}
	a.wait("this window 100x30")
	a.typ("\x1cz")
	a.wait("size 100x30")
	a.typ("hi\r")
	a.wait("got:hi")
	time.Sleep(100 * time.Millisecond)
	// The pty's echo of hi ends with one return, its own ONLCR's; the fake
	// writes its own return, so got:hi may legitimately end with two.
	during := a.out.String()[start:]
	if !strings.Contains(during, "hi\r\ngot:hi") || strings.Contains(during, "\r\r\r\n") {
		t.Errorf("the session's bytes did not reach the channel as they are: %q", during)
	}
	a.typ("\x1cd")
	tsshShows(t, a, "got:hi", 100, 30)
	tsshQuit(t, a)
	all, err := r.c.List()
	if err != nil || len(all) != 1 || all[0].Ended != nil {
		t.Fatalf("after the TUI over SSH: %v %+v; want one session, still running", err, all)
	}
}
