//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/notify"
	"github.com/professor93/rota/cmd/rota/tui"
	"github.com/professor93/rota/internal/fakecli"
	"github.com/professor93/rota/internal/holdwire"
)

// tuiServicesClaim makes this test the store's daemon, serving HTTP on
// addr when it is not empty, until the test ends.
func tuiServicesClaim(t *testing.T, terminals, addr string) {
	t.Helper()
	release, err := holdwire.ClaimDaemon(terminals, "1.4.0-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if addr != "" {
		if err := holdwire.RecordHTTP(terminals, addr); err != nil {
			t.Fatal(err)
		}
	}
}

// tuiServicesLocked holds a session's lock, as its holder does, until the
// test ends.
func tuiServicesLocked(t *testing.T, dir string) {
	t.Helper()
	release, err := holdwire.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// The daemon's record is read: running, with this process's pid, its
// version, start and HTTP address, and the sessions counted by their
// records, where a locked one is running.
func TestServiceStateReadsTheDaemonsRecord(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "127.0.0.1:8787")
	code := 0
	tuiServicesLocked(t, tuiRecord(t, terminals, "00000000000000a1", holdwire.Meta{Name: "api", Account: 1}))
	tuiServicesLocked(t, tuiRecord(t, terminals, "00000000000000a2", holdwire.Meta{Name: "web", Account: 1}))
	tuiRecord(t, terminals, "00000000000000b1", holdwire.Meta{Name: "done", Account: 1, Exit: &code})
	tuiRecord(t, terminals, "00000000000000b2", holdwire.Meta{Name: "cut", Account: 1})
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	if !s.Running || s.PID != os.Getpid() || s.Version != "1.4.0-test" || s.Started.IsZero() {
		t.Fatalf("the daemon read as %+v", s)
	}
	if s.HTTP != "127.0.0.1:8787" || s.SSH != "" || s.SSHKey != "" {
		t.Fatalf("addresses %q %q %q", s.HTTP, s.SSH, s.SSHKey)
	}
	if s.Live != 2 || s.Stopped != 2 {
		t.Fatalf("%d live, %d stopped", s.Live, s.Stopped)
	}
	if s.Err != "" {
		t.Fatalf("err %q", s.Err)
	}
}

// The daemon's SSH server is read from its record too.
func TestServiceStateReadsTheSSHServer(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "")
	if err := holdwire.Update(terminals, func(d *holdwire.Daemon) { d.SSH, d.SSHHostKey = "127.0.0.1:2222", "SHA256:abc" }); err != nil {
		t.Fatal(err)
	}
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	if s.SSH != "127.0.0.1:2222" || s.SSHKey != "SHA256:abc" || s.HTTP != "" {
		t.Fatalf("ssh %q %q http %q", s.SSH, s.SSHKey, s.HTTP)
	}
}

// tuiServicesStatus writes sinks.json as the daemon pid would.
func tuiServicesStatus(t *testing.T, terminals string, pid int, sinks ...notify.Status) {
	t.Helper()
	raw, err := json.Marshal(notify.StatusFile{PID: pid, Updated: time.Now(), Sinks: sinks})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notify.StatusPath(terminals), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The sinks are the running daemon's own, from sinks.json; one another
// process wrote is not believed, and the config's are said instead, off.
func TestSinksComeFromTheStatusFileOrTheConfig(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesConfig(t, home, "[[events.sink]]\ntype = \"webhook\"\nurl = \"http://127.0.0.1:1/hook\"\n")
	o := tuiServicesOptions{Home: home, Terminals: terminals, Local: true}

	tuiServicesStatus(t, terminals, os.Getpid(), notify.Status{Name: "telegram", Type: "telegram", Target: "chat 1", State: "failing",
		Sent: 3, Dropped: 1, LastError: "telegram answered 502", LastErrorAt: time.Unix(100, 0),
		LastTest: &notify.TestResult{ID: 4, OK: false, Error: "502"}})
	if s := serviceState(o); len(s.Sinks) != 1 || s.Sinks[0].Name != "webhook" || s.Sinks[0].State != "off" {
		t.Fatalf("with no daemon the sinks are %+v", s.Sinks)
	}

	tuiServicesClaim(t, terminals, "")
	s := serviceState(o)
	if len(s.Sinks) != 1 {
		t.Fatalf("sinks %+v", s.Sinks)
	}
	k := s.Sinks[0]
	if k.Name != "telegram" || k.Type != "telegram" || k.Target != "chat 1" || k.State != "failing" || k.Sent != 3 || k.Dropped != 1 ||
		k.LastError != "telegram answered 502" || !k.LastErrorAt.Equal(time.Unix(100, 0)) || k.LastTest != "failed: 502" {
		t.Fatalf("sink %+v", k)
	}

	tuiServicesStatus(t, terminals, os.Getpid()+1, notify.Status{Name: "stale", State: "ok"})
	if s := serviceState(o); len(s.Sinks) != 1 || s.Sinks[0].Name != "webhook" || s.Sinks[0].State != "off" {
		t.Fatalf("another process's file gave %+v", s.Sinks)
	}
}

// A unit that is there is said installed.
func TestTheUnitIsSaidInstalled(t *testing.T) {
	unitHome(t, true)
	home, terminals := tuiServicesStore(t)
	path := unitPath(home)
	if path == "" {
		t.Fatal("no unit path on a platform with a supervisor")
	}
	if s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true}); s.Unit != path || s.Installed {
		t.Fatalf("before: %q %v", s.Unit, s.Installed)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true}); !s.Installed {
		t.Fatal("an installed unit was not said")
	}
}

// An invite asks the daemon for ten minutes, and links its code at the
// address a phone reaches, never the made-up host of the socket.
func TestAnInviteTakesOnlyTheCode(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "0.0.0.0:8787")
	expires := time.Date(2026, 11, 10, 20, 27, 0, 0, time.UTC)
	answer := "http://rota/invite/CODE123"
	var asked string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked = r.Method + " " + r.URL.Path + " " + string(raw)
		_ = json.NewEncoder(w).Encode(map[string]any{"url": answer, "expires": expires})
	})
	cl, stop := rotaclient.InProcess(h)
	defer stop()
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Host: "box", Local: true,
		Dial: func() (*rotaclient.Client, error) { return cl, nil }})
	inv, err := svc.Invite(context.Background(), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if asked != `POST /v1/invites {"ttl":"10m"}` {
		t.Fatalf("asked %q", asked)
	}
	if inv.URL != "http://box:8787/invite/CODE123" || !inv.Expires.Equal(expires) {
		t.Fatalf("invite %+v", inv)
	}
	for _, bad := range []string{"http://rota/elsewhere", "http://rota/invite/", "http://rota/invite/a/../b", "http://rota/invite/a?b"} {
		answer = bad
		if inv, err := svc.Invite(context.Background(), 10*time.Minute); err == nil {
			t.Fatalf("an answer %q gave %+v", bad, inv)
		}
	}
}

// A refused invite is said in the daemon's words.
func TestARefusedInviteIsSaid(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "127.0.0.1:8787")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"a watcher cannot invite"}`)
	})
	cl, stop := rotaclient.InProcess(h)
	defer stop()
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: false,
		Dial: func() (*rotaclient.Client, error) { return cl, nil }})
	if _, err := svc.Invite(context.Background(), 10*time.Minute); err == nil || err.Error() != "a watcher cannot invite" {
		t.Fatalf("refused: %v", err)
	}
}

// A sink test goes through the daemon and is answered from sinks.json.
func TestASinkTestIsAnsweredFromTheStatusFile(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "")
	tuiServicesStatus(t, terminals, os.Getpid(),
		notify.Status{Name: "telegram", State: "ok", LastTest: &notify.TestResult{ID: 7, OK: true}},
		notify.Status{Name: "webhook", State: "failing"})
	var asked string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked = r.Method + " " + r.URL.Path + " " + string(raw)
		_, _ = io.WriteString(w, `{"id":7}`)
	})
	cl, stop := rotaclient.InProcess(h)
	defer stop()
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Dial: func() (*rotaclient.Client, error) { return cl, nil }})
	got, err := svc.TestSink(context.Background(), "telegram")
	if err != nil {
		t.Fatal(err)
	}
	if asked != `POST /v1/events {"type":"test","sink":"telegram"}` {
		t.Fatalf("asked %q", asked)
	}
	if len(got) != 1 || got[0].Sink != "telegram" || !got[0].Answered || !got[0].OK {
		t.Fatalf("outcomes %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.TestSink(ctx, "webhook"); err == nil {
		t.Fatal("a test past its context went on")
	}
}

// A sink test whose caller goes, as the tab is left, ends then with the
// caller's error, not at its own 15 seconds.
func TestASinkTestEndsWithItsCaller(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "")
	tuiServicesStatus(t, terminals, os.Getpid(), notify.Status{Name: "webhook", State: "ok"})
	posted := make(chan struct{}, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":7}`)
		posted <- struct{}{}
	})
	cl, stop := rotaclient.InProcess(h)
	defer stop()
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Dial: func() (*rotaclient.Client, error) { return cl, nil }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-posted
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	began := time.Now()
	_, err := svc.TestSink(ctx, "")
	if took := time.Since(began); !errors.Is(err, context.Canceled) || took > 5*time.Second {
		t.Fatalf("a sink test whose caller went: %v after %s", err, took)
	}
}

// A sink's last test is said as the CLI says one: delivered, or failed with
// its reason when it has one.
func TestASinksLastTestIsWorded(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "")
	tuiServicesStatus(t, terminals, os.Getpid(),
		notify.Status{Name: "a", State: "ok", LastTest: &notify.TestResult{ID: 1, OK: true}},
		notify.Status{Name: "b", State: "failing", LastTest: &notify.TestResult{ID: 1, OK: false}},
		notify.Status{Name: "c", State: "failing", LastTest: &notify.TestResult{ID: 1, OK: false, Error: "502\x1b[2J\nbad"}},
		notify.Status{Name: "d", State: "waiting"})
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	var got []string
	for _, k := range s.Sinks {
		got = append(got, k.Name+"="+k.LastTest)
	}
	want := []string{"a=delivered", "b=failed", "c=failed: 502  bad", "d="}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A server.toml whose error names a folder with control characters in it is
// said with none of them, nor what they would have done.
func TestABrokenServerTomlsErrorIsCleaned(t *testing.T) {
	home := filepath.Join(t.TempDir(), "s\x1b[2J\nx")
	terminals := filepath.Join(home, "terminals")
	if err := os.MkdirAll(terminals, 0o700); err != nil {
		t.Fatal(err)
	}
	tuiServicesConfig(t, home, "[server\n")
	s := serviceState(tuiServicesOptions{Home: home, Terminals: terminals, Local: true})
	if s.Err == "" || strings.ContainsAny(s.Err, "\x1b\n") || strings.Contains(s.Err, "[2J") || !strings.Contains(s.Err, "s  x") {
		t.Fatalf("err %q", s.Err)
	}
}

// A log_file that is a FIFO is no log to read: the audit tail does not wait
// on it for a writer.
func TestAFIFOLogIsNotWaitedOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo.log")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan []tui.AuditLine, 1)
	go func() { done <- auditTail(path, 20) }()
	select {
	case got := <-done:
		if got != nil {
			t.Fatalf("a FIFO gave %+v", got)
		}
	case <-time.After(5 * time.Second):
		w, _ := os.OpenFile(path, os.O_WRONLY, 0)
		if w != nil {
			w.Close()
		}
		<-done
		t.Fatal("the audit tail waited on a FIFO")
	}
}

// A run that exits 0 but leaves a helper holding its output open is done
// within a moment of its exit, and done well: WaitDelay ends the wait.
func TestActIsNotHeldByWhatTheRunLeftBehind(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "helper.pid")
	helper := fakecli.Install(t, dir, "helper", fakecli.Spec{Sleep: "60s", Ready: ready})
	fake := fakecli.Install(t, dir, "rota-fake", fakecli.Spec{Detach: helper, Stdout: []string{"rota daemon started (pid 1)"}})
	home, terminals := tuiServicesStore(t)
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Run: func(args ...string) *exec.Cmd { return exec.Command(fake, args...) }})
	began := time.Now()
	said, err := svc.Act(context.Background(), "start")
	took := time.Since(began)
	if pid := fakecli.WaitReady(t, ready); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	if err != nil || said != "rota daemon started (pid 1)" {
		t.Fatalf("said %q, %v", said, err)
	}
	if took > tuiServicesActWait+5*time.Second {
		t.Fatalf("Act waited %v on the helper", took)
	}
}

// A sink that does not answer is said as no answer, beside the answer of
// one that did, before the caller's own deadline. The tab gives 15
// seconds; 3 asks the same of the rule, a second's slack before it.
func TestASilentSinkIsNoAnswerWithinTheCallersDeadline(t *testing.T) {
	home, terminals := tuiServicesStore(t)
	tuiServicesClaim(t, terminals, "")
	tuiServicesStatus(t, terminals, os.Getpid(),
		notify.Status{Name: "telegram", State: "ok", LastTest: &notify.TestResult{ID: 7, OK: true}},
		notify.Status{Name: "webhook", State: "ok"})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"id":7}`) })
	cl, stop := rotaclient.InProcess(h)
	defer stop()
	svc := newTUIServices(tuiServicesOptions{Home: home, Terminals: terminals, Local: true,
		Dial: func() (*rotaclient.Client, error) { return cl, nil }})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got, err := svc.TestSink(ctx, "")
	if err != nil {
		t.Fatalf("err %v, outcomes %+v", err, got)
	}
	if ctx.Err() != nil {
		t.Fatal("the answer came after the caller's deadline")
	}
	want := []tui.SinkOutcome{{Sink: "telegram", Answered: true, OK: true}, {Sink: "webhook"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	short, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel2()
	if _, err := svc.TestSink(short, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a deadline too short to wait in: %v", err)
	}
}
