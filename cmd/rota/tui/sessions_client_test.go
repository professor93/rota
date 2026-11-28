package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/fakecli"
)

/* ------------------------------------------------------------- the rigs --- */

// sessionsClientDials is a Dial that hands out one client and keeps every
// start it was asked with, and says it started the daemon when asked to.
type sessionsClientDials struct {
	c   *client.Client
	err error

	mu     sync.Mutex
	starts []bool
}

func (d *sessionsClientDials) dial(start bool) (*client.Client, bool, error) {
	d.mu.Lock()
	d.starts = append(d.starts, start)
	d.mu.Unlock()
	if d.err != nil {
		return nil, false, d.err
	}
	return d.c, start, nil
}

func (d *sessionsClientDials) asked() []bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]bool(nil), d.starts...)
}

// sessionsClientRig is a real in-process server with the terminal group
// on, reached as this machine's own user, over a store whose one claude
// account runs the tty fake and keeps its conversations in a home of its
// own (conversations).
type sessionsClientRig struct {
	b             SessionBackend
	c             *client.Client
	dials         *sessionsClientDials
	conversations string
	// sockets counts the terminal sockets the server is serving now: its
	// handler for one returns only once the socket has ended. opened counts
	// every one it was asked for.
	sockets, opened atomic.Int32
	// gate, when set, holds a terminal socket before it is answered.
	gate atomic.Pointer[sessionsClientGate]
}

func sessionsClientServe(t *testing.T) *sessionsClientRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("held sessions and the rota daemon run on linux and macOS")
	}
	// Short, rather than t.TempDir: the store may hold a unix socket.
	home, err := os.MkdirTemp("", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	work, err := os.MkdirTemp("", "w")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	conv := t.TempDir()
	doc, _ := json.Marshal(map[string]any{"accounts": []map[string]any{{"id": 1, "provider": "claude", "email": "a@x",
		"config_dir": conv, "token": map[string]string{"accessToken": "t"}}}})
	if err := os.WriteFile(filepath.Join(home, "accounts.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROTA_HOME", home)
	bin := t.TempDir()
	fakecli.Install(t, bin, "claude", fakecli.Spec{Tty: true})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	srv, err := api.New(api.Options{Token: "x", Dir: home, Roots: []string{work}, RefreshEvery: -1,
		Routes: &api.Routes{API: true, WebSocket: true, Terminal: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	r := &sessionsClientRig{conversations: conv}
	local := srv.LocalHandler(&api.Principal{Name: "local", Role: api.RoleControl, Via: "local"})
	c, stop := client.InProcess(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/ws") {
			if g := r.gate.Load(); g != nil {
				g.hold()
			}
			// In this order, so a socket counted as opened is already
			// counted as served.
			r.sockets.Add(1)
			r.opened.Add(1)
			defer r.sockets.Add(-1)
		}
		local.ServeHTTP(w, req)
	}))
	t.Cleanup(stop)
	r.c, r.dials = c, &sessionsClientDials{c: c}
	r.b = NewSessions(SessionsConfig{API: c.HTTP(), Dial: r.dials.dial})
	return r
}

// sessionsClientCall is one request the recording handler took.
type sessionsClientCall struct {
	Method, Path string
	Body         map[string]any
}

// sessionsClientRecorder answers every request as the daemon would, with a
// session's description, and keeps what it was asked.
type sessionsClientRecorder struct {
	mu    sync.Mutex
	calls []sessionsClientCall
}

func (rec *sessionsClientRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			body = map[string]any{"unreadable": string(raw)}
		}
	}
	rec.mu.Lock()
	rec.calls = append(rec.calls, sessionsClientCall{r.Method, r.URL.RequestURI(), body})
	rec.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/terminals":
		io.WriteString(w, `{"terminals":[]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts":
		io.WriteString(w, `{"accounts":[],"sessions":[{"provider":"claude","id":"c1","account":2,"label":"b@x"}]}`)
	case r.Method == http.MethodPatch && body["account"] != nil && body["confirm"] != true:
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"Move api to #13 b@x?","reason":"confirm","warnings":["turn"]}`)
	case r.Method == http.MethodDelete || body["forget"] == true:
		io.WriteString(w, `{"ok":true}`)
	default:
		io.WriteString(w, `{"id":"0123456789abcdef","name":"api","state":"live","kind":"claude"}`)
	}
}

func (rec *sessionsClientRecorder) took() []sessionsClientCall {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]sessionsClientCall(nil), rec.calls...)
}

// sessionsClientRecording is a backend whose daemon is rec, with env as
// its Env (nil sends none), and the attach it was asked for kept in made.
func sessionsClientRecording(t *testing.T, env func() []string) (SessionBackend, *sessionsClientRecorder, *sessionsClientDials, *[]string) {
	t.Helper()
	rec := &sessionsClientRecorder{}
	c, stop := client.InProcess(rec)
	t.Cleanup(stop)
	d := &sessionsClientDials{c: c}
	var made []string
	b := NewSessions(SessionsConfig{Dial: d.dial, Env: env, Attach: func(got *client.Client, id string, watch bool) (Attachment, error) {
		if got != c {
			t.Errorf("Attach was handed another client than Dial's")
		}
		w := ""
		if watch {
			w = ",watch"
		}
		made = append(made, id+w)
		return &fakeAttachment{}, nil
	}})
	return b, rec, d, &made
}

func sessionsClientJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

/* ------------------------------------------------------------ the tests --- */

func TestSessionsListsWhatTheDaemonHolds(t *testing.T) {
	// A server-run terminal is named by its label: the name a held one
	// takes from its CLI is the holder's, which these have none of.
	r := sessionsClientServe(t)
	ctx := context.Background()
	made := map[string]string{}
	for _, label := range []string{"api", "web"} {
		s, started, err := r.b.Create(ctx, NewSession{Account: 1, Label: label, Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		if !started {
			t.Fatalf("the rig's Dial starts a daemon when asked, and Create did not say so")
		}
		made[s.ID] = label
	}
	list, err := r.b.Sessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range list {
		got[s.ID] = s.Label
	}
	if !reflect.DeepEqual(got, made) {
		t.Fatalf("listed %v, made %v", got, made)
	}
}

func TestNoDaemonIsAnAnswer(t *testing.T) {
	d := &sessionsClientDials{err: client.ErrNoDaemon}
	b := NewSessions(SessionsConfig{Dial: d.dial, Attach: func(*client.Client, string, bool) (Attachment, error) {
		t.Error("an attach was made with no daemon")
		return nil, nil
	}})
	ctx := context.Background()
	if _, err := b.Sessions(ctx); !errors.Is(err, client.ErrNoDaemon) {
		t.Fatalf("Sessions: %v", err)
	}
	_, err1 := b.Resume(ctx, "x", 80, 24)
	_, err2 := b.Move(ctx, "x", 2, true, 80, 24)
	err3 := b.Forget(ctx, "x")
	err4 := b.Stop(ctx, "x")
	w, err5 := b.Watch(ctx, "x")
	a, err6 := b.Attach("x", false)
	for i, err := range []error{err1, err2, err3, err4, err5, err6} {
		if !errors.Is(err, client.ErrNoDaemon) {
			t.Errorf("call %d: %v", i+1, err)
		}
	}
	if w != nil || a != nil {
		t.Fatalf("no daemon, yet a watch %v or an attach %v", w, a)
	}
	for _, start := range d.asked() {
		if start {
			t.Fatalf("a daemon was asked to start by something other than Create: %v", d.asked())
		}
	}
	// Nor does a backend with no Dial at all reach anything.
	if _, err := NewSessions(SessionsConfig{}).Sessions(ctx); !errors.Is(err, client.ErrNoDaemon) {
		t.Fatalf("no Dial: %v", err)
	}
}

func TestCreateStartsTheDaemonOnlyForASession(t *testing.T) {
	b, _, d, made := sessionsClientRecording(t, nil)
	ctx := context.Background()
	s, started, err := b.Create(ctx, NewSession{Cols: 80, Rows: 24})
	if err != nil || !started || s.ID != "0123456789abcdef" {
		t.Fatalf("Create: %+v %v %v", s, started, err)
	}
	if got := d.asked(); !reflect.DeepEqual(got, []bool{true}) {
		t.Fatalf("Create dialled %v", got)
	}
	if _, err := b.Sessions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Resume(ctx, "0123456789abcdef", 80, 24); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Move(ctx, "0123456789abcdef", 2, true, 80, 24); err != nil {
		t.Fatal(err)
	}
	if err := b.Forget(ctx, "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if a, err := b.Attach("0123456789abcdef", true); err != nil || a == nil {
		t.Fatalf("Attach: %v %v", a, err)
	}
	if got := d.asked(); !reflect.DeepEqual(got, []bool{true, false, false, false, false, false, false}) {
		t.Fatalf("only Create may start a daemon; dialled %v", got)
	}
	if !reflect.DeepEqual(*made, []string{"0123456789abcdef,watch"}) {
		t.Fatalf("attaches made: %v", *made)
	}
}

func TestANewSessionCarriesWhatWasChosen(t *testing.T) {
	b, rec, _, _ := sessionsClientRecording(t, func() []string { return []string{"PATH=/bin", "LANG=C"} })
	ctx := context.Background()
	n := NewSession{Account: 12, Cwd: "/w", Label: "api", Resume: "c1", Worktree: true, RemoteControl: true, Cols: 100, Rows: 30}
	if _, _, err := b.Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	want := sessionsClientJSON(t, `{"account":12,"args":["--worktree"],"cwd":"/w","cols":100,"rows":30,"label":"api",
		"env":["PATH=/bin","LANG=C"],"resume":"c1","remote_control":true}`)
	calls := rec.took()
	if len(calls) != 1 || calls[0].Method != "POST" || calls[0].Path != "/v1/terminals" || !reflect.DeepEqual(calls[0].Body, want) {
		t.Fatalf("sent %+v, want POST /v1/terminals %v", calls, want)
	}

	// With no Env, no environment; with nothing chosen, nothing said.
	b, rec, _, _ = sessionsClientRecording(t, nil)
	if _, _, err := b.Create(ctx, NewSession{}); err != nil {
		t.Fatal(err)
	}
	if calls := rec.took(); len(calls) != 1 || len(calls[0].Body) != 0 {
		t.Fatalf("an empty NewSession sent %+v", calls)
	}
	if _, _, err := b.Create(ctx, NewSession{Account: 3, Cols: 90, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	if got := rec.took()[1].Body; !reflect.DeepEqual(got, sessionsClientJSON(t, `{"account":3,"cols":90,"rows":20}`)) {
		t.Fatalf("sent %v", got)
	}
}

func TestChangesArePATCHes(t *testing.T) {
	ctx := context.Background()
	const id = "0123456789abcdef"
	b, rec, _, _ := sessionsClientRecording(t, func() []string { return []string{"PATH=/bin"} })
	if s, err := b.Resume(ctx, id, 100, 30); err != nil || s.ID != id {
		t.Fatalf("Resume: %+v %v", s, err)
	}
	if _, err := b.Move(ctx, id, 13, true, 90, 20); err != nil {
		t.Fatal(err)
	}
	// A move that costs something is the daemon's question, in its words,
	// as the refusal Task 14's confirm reads.
	_, err := b.Move(ctx, id, 13, false, 90, 20)
	var no *client.Refusal
	if !errors.As(err, &no) || no.Status != http.StatusConflict || no.Reason != "confirm" || no.Message != "Move api to #13 b@x?" {
		t.Fatalf("an unconfirmed move: %T %v", err, err)
	}
	if err := b.Forget(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	want := []sessionsClientCall{
		{"PATCH", "/v1/terminals/" + id, sessionsClientJSON(t, `{"resume":true,"cols":100,"rows":30,"env":["PATH=/bin"]}`)},
		{"PATCH", "/v1/terminals/" + id, sessionsClientJSON(t, `{"account":13,"confirm":true,"cols":90,"rows":20,"env":["PATH=/bin"]}`)},
		{"PATCH", "/v1/terminals/" + id, sessionsClientJSON(t, `{"account":13,"cols":90,"rows":20,"env":["PATH=/bin"]}`)},
		{"PATCH", "/v1/terminals/" + id, sessionsClientJSON(t, `{"forget":true}`)},
		{"DELETE", "/v1/terminals/" + id, nil},
	}
	if got := rec.took(); !reflect.DeepEqual(got, want) {
		t.Fatalf("sent\n%+v\nwant\n%+v", got, want)
	}

	// With no Env, a resume sends none.
	b, rec, _, _ = sessionsClientRecording(t, nil)
	if _, err := b.Resume(ctx, id, 100, 30); err != nil {
		t.Fatal(err)
	}
	if got := rec.took()[0].Body; !reflect.DeepEqual(got, sessionsClientJSON(t, `{"resume":true,"cols":100,"rows":30}`)) {
		t.Fatalf("sent %v", got)
	}
}

func TestWatchStreamsTheTerminal(t *testing.T) {
	r := sessionsClientServe(t)
	ctx := context.Background()
	s, _, err := r.b.Create(ctx, NewSession{Account: 1, Cols: 90, Rows: 20})
	if err != nil {
		t.Fatal(err)
	}
	ts, err := r.b.Watch(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	// A watch: nobody holds the keyboard, the preview least of all, or
	// every session it rested on would refuse rota send and its viewers'
	// typing (R13).
	if h := ts.Hello(); h.ID != s.ID || h.Cols != 90 || h.Rows != 20 || h.Holder != "" {
		t.Fatalf("hello %+v, want %s at 90x20 with nobody holding the keyboard", h, s.ID)
	}
	list, err := r.b.Sessions(ctx)
	if err != nil || len(list) != 1 || list[0].Holder != "" || len(list[0].Viewers) != 1 {
		t.Fatalf("while watched, the session is listed as %+v (%v), want one viewer and nobody holding the keyboard", list, err)
	}
	if got := r.dials.asked(); !reflect.DeepEqual(got, []bool{true, false, false}) {
		t.Fatalf("dialled %v", got)
	}
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		for {
			f, err := ts.Next()
			if err != nil {
				done <- err
				return
			}
			out.Write(f.Output)
			if strings.Contains(out.String(), "ready 90x20") {
				done <- nil
				return
			}
		}
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Next ended before the terminal's output: %v (%q)", err, out.String())
		}
	case <-time.After(10 * time.Second):
		ts.Close()
		<-done
		t.Fatalf("no output within 10s: %q", out.String())
	}
}

func TestConversationsComeFromTheListing(t *testing.T) {
	r := sessionsClientServe(t)
	const id = "abcdef12-3456-7890-abcd-ef1234567890"
	project := filepath.Join(r.conversations, "projects", "-w-api")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"user","cwd":"/w/api","sessionId":"` + id + `","message":{"role":"user","content":"hi"}}` + "\n" +
		`{"type":"ai-title","aiTitle":"store mirror names","sessionId":"` + id + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := r.b.Conversations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("listed %+v", list)
	}
	c := list[0]
	if c.ID != id || c.Name != "store mirror names" || c.Dir != "/w/api" || c.Account != 1 || c.Provider != "claude" ||
		c.Label != "a@x" || c.Shared || c.At.IsZero() {
		t.Fatalf("listed %+v", c)
	}
	if got := r.dials.asked(); len(got) != 0 {
		t.Fatalf("the conversations are the accounts', not the daemon's, and it was dialled %v", got)
	}

	// With no API there is nothing to ask, and nothing on the network is.
	if _, err := NewSessions(SessionsConfig{}).Conversations(context.Background()); err == nil {
		t.Fatal("conversations with no API")
	}
}

func TestACallEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	b := NewSessions(SessionsConfig{Dial: func(bool) (*client.Client, bool, error) {
		<-release
		return nil, false, client.ErrNoDaemon
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := b.Sessions(ctx)
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Sessions: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Sessions outlived its context")
	}
	if _, _, err := b.Create(ctx, NewSession{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Create after its context: %v", err)
	}
}

func TestDefaultsAreWhatWasGiven(t *testing.T) {
	def := Defaults{Cwd: "/w", Host: "h", Store: "/s", OwnEnv: true, RemoteControl: true}
	if got := NewSessions(SessionsConfig{Defaults: def}).Defaults(); got != def {
		t.Fatalf("%+v", got)
	}
}

func TestConversationsAskForTheTenNewest(t *testing.T) {
	rec := &sessionsClientRecorder{}
	c, stop := client.InProcess(rec)
	t.Cleanup(stop)
	list, err := NewSessions(SessionsConfig{API: c.HTTP()}).Conversations(context.Background())
	if err != nil || len(list) != 1 || list[0] != (Conversation{Provider: "claude", ID: "c1", Account: 2, Label: "b@x"}) {
		t.Fatalf("%+v %v", list, err)
	}
	// Without recent, the listing is every conversation of every account.
	if calls := rec.took(); len(calls) != 1 || calls[0].Method != "GET" || calls[0].Path != "/v1/accounts?sessions=1&recent=10" {
		t.Fatalf("asked %+v", calls)
	}
}

// sessionsClientSocketsEnd waits for every terminal socket the rig was
// asked for to have ended, and fails if one is still open.
func sessionsClientSocketsEnd(t *testing.T, r *sessionsClientRig, opened int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && (r.opened.Load() < opened || r.sockets.Load() != 0) {
		time.Sleep(10 * time.Millisecond)
	}
	if o, n := r.opened.Load(), r.sockets.Load(); o < opened || n != 0 {
		t.Fatalf("%d terminal sockets asked for, %d still open; want %d asked for and none open", o, n, opened)
	}
	list, err := r.b.Sessions(context.Background())
	if err != nil || len(list) != 1 || len(list[0].Viewers) != 0 {
		t.Fatalf("listed %+v %v, want nobody watching", list, err)
	}
}

// sessionsClientGate holds whoever reaches it: entered is closed when the
// first one gets there, and each goes on once the gate is opened. A test
// that ends first opens it, so nothing is left held.
type sessionsClientGate struct {
	entered, release chan struct{}
	in, out          sync.Once
}

func newSessionsClientGate(t *testing.T) *sessionsClientGate {
	g := &sessionsClientGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *sessionsClientGate) hold() {
	g.in.Do(func() { close(g.entered) })
	<-g.release
}

func (g *sessionsClientGate) open() { g.out.Do(func() { close(g.release) }) }

// sessionsClientAwait waits for ch to close, and fails rather than hangs.
func sessionsClientAwait(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: not within 10s", what)
	}
}

// sessionsClientGiveUp makes call and gives up on it while it is held at
// g: the call must answer the context's error at once. Only then is g
// opened, so what the call goes on to do is done for a caller already gone.
func sessionsClientGiveUp(t *testing.T, g *sessionsClientGate, what string, call func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- call(ctx) }()
	sessionsClientAwait(t, g.entered, what+" reaching the gate")
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s given up on: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s outlived its context", what)
	}
	g.open()
}

func TestAWatchGivenUpOnIsClosed(t *testing.T) {
	r := sessionsClientServe(t)
	s, _, err := r.b.Create(context.Background(), NewSession{Account: 1, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	// The socket answers after the caller gave up: the watch made all the
	// same is closed, and no viewer nobody reads is left on the session.
	g := newSessionsClientGate(t)
	r.gate.Store(g)
	sessionsClientGiveUp(t, g, "Watch", func(ctx context.Context) error {
		ts, err := r.b.Watch(ctx, s.ID)
		if ts != nil {
			t.Errorf("a watch given up on was answered: %v", ts)
		}
		return err
	})
	sessionsClientSocketsEnd(t, r, 1)
	r.gate.Store(nil)

	// A dial that ends after the caller gave up asks for no socket at all.
	g, dialled := newSessionsClientGate(t), make(chan struct{})
	b := NewSessions(SessionsConfig{Dial: func(bool) (*client.Client, bool, error) {
		defer close(dialled)
		g.hold()
		return r.c, false, nil
	}})
	sessionsClientGiveUp(t, g, "Watch", func(ctx context.Context) error {
		_, err := b.Watch(ctx, s.ID)
		return err
	})
	sessionsClientAwait(t, dialled, "the dial ending")
	// What would be asked for goes at once; nothing is.
	time.Sleep(300 * time.Millisecond)
	if n := r.opened.Load(); n != 1 {
		t.Fatalf("%d terminal sockets asked for, want only the first watch's", n)
	}
	sessionsClientSocketsEnd(t, r, 1)
}

func TestACallGivenUpOnSendsNothing(t *testing.T) {
	rec := &sessionsClientRecorder{}
	c, stop := client.InProcess(rec)
	t.Cleanup(stop)
	const id = "0123456789abcdef"
	for _, call := range []struct {
		what string
		do   func(b SessionBackend, ctx context.Context) error
	}{
		{"Create", func(b SessionBackend, ctx context.Context) error {
			_, _, err := b.Create(ctx, NewSession{Label: "late"})
			return err
		}},
		{"Sessions", func(b SessionBackend, ctx context.Context) error { _, err := b.Sessions(ctx); return err }},
		{"Resume", func(b SessionBackend, ctx context.Context) error { _, err := b.Resume(ctx, id, 80, 24); return err }},
		{"Move", func(b SessionBackend, ctx context.Context) error {
			_, err := b.Move(ctx, id, 2, true, 80, 24)
			return err
		}},
		{"Forget", func(b SessionBackend, ctx context.Context) error { return b.Forget(ctx, id) }},
		{"Stop", func(b SessionBackend, ctx context.Context) error { return b.Stop(ctx, id) }},
	} {
		g, dialled := newSessionsClientGate(t), make(chan struct{})
		b := NewSessions(SessionsConfig{Dial: func(start bool) (*client.Client, bool, error) {
			defer close(dialled)
			g.hold()
			return c, start, nil
		}})
		sessionsClientGiveUp(t, g, call.what, func(ctx context.Context) error { return call.do(b, ctx) })
		sessionsClientAwait(t, dialled, call.what+"'s dial ending")
		// What would be sent goes at once; nothing does.
		time.Sleep(300 * time.Millisecond)
		if calls := rec.took(); len(calls) != 0 {
			t.Fatalf("%s given up on reached the daemon: %+v", call.what, calls)
		}
	}
}

func TestADaemonStartedIsSaidEvenWhenUnreachable(t *testing.T) {
	gone := errors.New("the rota daemon is not answering")
	b := NewSessions(SessionsConfig{Dial: func(start bool) (*client.Client, bool, error) { return nil, start, gone }})
	if _, started, err := b.Create(context.Background(), NewSession{}); !started || !errors.Is(err, gone) {
		t.Fatalf("Create: started %v, %v", started, err)
	}
}

func TestAPanicIsAnError(t *testing.T) {
	ctx := context.Background()
	// A Dial that answers neither a client nor why.
	b := NewSessions(SessionsConfig{Dial: func(bool) (*client.Client, bool, error) { return nil, false, nil },
		Attach: func(*client.Client, string, bool) (Attachment, error) { return &fakeAttachment{}, nil }})
	if _, err := b.Sessions(ctx); err == nil {
		t.Fatal("Sessions with no client")
	}
	if _, _, err := b.Create(ctx, NewSession{}); err == nil {
		t.Fatal("Create with no client")
	}
	if _, err := b.Attach("x", true); err == nil {
		t.Fatal("Attach with no client")
	}
	// A Dial or an Env that panics is the call's error, not the process's
	// end, which over SSH is the daemon's.
	b = NewSessions(SessionsConfig{Dial: func(bool) (*client.Client, bool, error) { panic("dial") }})
	if _, err := b.Sessions(ctx); err == nil || !strings.Contains(err.Error(), "dial") {
		t.Fatalf("Sessions: %v", err)
	}
	rec := &sessionsClientRecorder{}
	c, stop := client.InProcess(rec)
	t.Cleanup(stop)
	b = NewSessions(SessionsConfig{Dial: func(bool) (*client.Client, bool, error) { return c, false, nil },
		Env: func() []string { panic("env") }})
	if _, _, err := b.Create(ctx, NewSession{}); err == nil || !strings.Contains(err.Error(), "env") {
		t.Fatalf("Create: %v", err)
	}
}

func TestSizesFitTheWire(t *testing.T) {
	for _, c := range []struct{ cols, rows, wc, wr int }{
		{80, 24, 80, 24}, {0, 0, 0, 0}, {-1, 5, 0, 5}, {70000, 40, 0xffff, 40}, {0xffff, 0x10000, 0xffff, 0xffff},
	} {
		if gc, gr := sessionsClientSize(c.cols, c.rows); int(gc) != c.wc || int(gr) != c.wr {
			t.Errorf("%dx%d: %dx%d, want %dx%d", c.cols, c.rows, gc, gr, c.wc, c.wr)
		}
	}
	b, rec, _, _ := sessionsClientRecording(t, nil)
	if _, _, err := b.Create(context.Background(), NewSession{Cols: 70000, Rows: -3}); err != nil {
		t.Fatal(err)
	}
	if got := rec.took()[0].Body; !reflect.DeepEqual(got, sessionsClientJSON(t, `{"cols":65535}`)) {
		t.Fatalf("sent %v", got)
	}
}
