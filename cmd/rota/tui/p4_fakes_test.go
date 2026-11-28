package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/professor93/rota/cmd/rota/client"
)

// The fakes the Sessions and Services tabs are driven with (phase 4, Tasks
// 10 to 16 and 19). Each records its calls and answers from the Fn field
// the test set; later tests configure them and never edit them.

// p4FakesNow is the tests' clock: Tuesday 2026-11-10 20:17 UTC, as phase
// 3's.
var p4FakesNow = time.Date(2026, 11, 10, 20, 17, 0, 0, time.UTC)

// newP4Env is the env a tab is made with: o's Backend (a fakeBackend when
// nil), Sessions and Services, Who answered with role ("control" or
// "watch"), list as the listing, an 80×24 terminal, no colour, and the
// tests' clock unless o sets Now. o's Tick is kept; nil is a fakeTicks the
// test cannot reach, so nothing waits on real time. The test's tab
// registry is left as it is. A watch role's principal is Via "ssh", but
// o.Remote stays as given: a test of the TUI over SSH (the preview's 1 s
// rest, Services' remote lines) sets Remote itself.
func newP4Env(t *testing.T, o Options, role string, list Listing) *env {
	t.Helper()
	if o.Backend == nil {
		o.Backend = &fakeBackend{}
	}
	if o.Now == nil {
		o.Now = func() time.Time { return p4FakesNow }
	}
	if o.Tick == nil {
		o.Tick = (&fakeTicks{clock: p4FakesNow}).tick
	}
	if o.Loc == nil {
		o.Loc = time.UTC
	}
	if o.Env == nil {
		o.Env = []string{}
	}
	p := colorprofile.Ascii
	o.Profile = &p
	saved := tabsRegistry
	tabsRegistry = nil
	e := New(o).e
	tabsRegistry = saved
	e.th = NewTheme(colorprofile.Ascii, true)
	if role == "control" {
		e.who = Principal{Name: "local", Role: role, Via: "local"}
	} else {
		e.who = Principal{Name: "w", Role: role, Via: "ssh"}
	}
	e.list = list
	e.width, e.height = 80, 24
	e.win.set(80, 24)
	return e
}

// p4FakesUnset is the error a call answers when the test set no answer.
func p4FakesUnset(method string) error { return fmt.Errorf("fake: %s is not set", method) }

// p4FakesLog is the calls a fake took, each as one line.
type p4FakesLog struct {
	mu  sync.Mutex
	log []string
}

func (l *p4FakesLog) took(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.log = append(l.log, fmt.Sprintf(format, a...))
}

// calls is every call taken, in order.
func (l *p4FakesLog) calls() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.log...)
}

// fakeSessions is a SessionBackend. Each call is recorded, as calls()
// writes it:
//
//	Sessions()  Conversations()
//	Create(#12,80x24,cwd=/w,label=api,resume=c1,worktree,remote-control)
//	Create(auto,120x40)           (account 0: the rotation's choice)
//	Resume(<id>,<cols>x<rows>)
//	Move(<id>,<account>,confirm,<cols>x<rows>)  Move(<id>,<account>,<cols>x<rows>)
//	Forget(<id>)  Stop(<id>)  Watch(<id>)
//	Attach(<id>,watch)  Attach(<id>)
//
// Create's options appear only when set. Defaults is not a call: it
// answers Def and is not recorded, so Update may read it.
//
// Unset, Sessions and Conversations answer none, and every other call an
// error saying it is not set; Watch's is a fakeStream's job, so set WatchFn.
type fakeSessions struct {
	p4FakesLog
	// Created is every NewSession Create was given, in order.
	Created []NewSession

	SessionsFn      func(ctx context.Context) ([]client.Session, error)
	ConversationsFn func(ctx context.Context) ([]Conversation, error)
	CreateFn        func(ctx context.Context, n NewSession) (client.Session, bool, error)
	ResumeFn        func(ctx context.Context, id string, cols, rows int) (client.Session, error)
	MoveFn          func(ctx context.Context, id string, account int, confirm bool, cols, rows int) (client.Session, error)
	ForgetFn        func(ctx context.Context, id string) error
	StopFn          func(ctx context.Context, id string) error
	WatchFn         func(ctx context.Context, id string) (termStream, error)
	AttachFn        func(id string, watch bool) (Attachment, error)
	Def             Defaults
}

func (f *fakeSessions) Sessions(ctx context.Context) ([]client.Session, error) {
	f.took("Sessions()")
	if f.SessionsFn != nil {
		return f.SessionsFn(ctx)
	}
	return nil, nil
}

func (f *fakeSessions) Conversations(ctx context.Context) ([]Conversation, error) {
	f.took("Conversations()")
	if f.ConversationsFn != nil {
		return f.ConversationsFn(ctx)
	}
	return nil, nil
}

func (f *fakeSessions) Create(ctx context.Context, n NewSession) (client.Session, bool, error) {
	who := "auto"
	if n.Account != 0 {
		who = fmt.Sprintf("#%d", n.Account)
	}
	parts := []string{who, fmt.Sprintf("%dx%d", n.Cols, n.Rows)}
	for _, kv := range [][2]string{{"cwd", n.Cwd}, {"label", n.Label}, {"resume", n.Resume}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	if n.Worktree {
		parts = append(parts, "worktree")
	}
	if n.RemoteControl {
		parts = append(parts, "remote-control")
	}
	f.mu.Lock()
	f.Created = append(f.Created, n)
	f.mu.Unlock()
	f.took("Create(%s)", strings.Join(parts, ","))
	if f.CreateFn != nil {
		return f.CreateFn(ctx, n)
	}
	return client.Session{}, false, p4FakesUnset("Create")
}

func (f *fakeSessions) Resume(ctx context.Context, id string, cols, rows int) (client.Session, error) {
	f.took("Resume(%s,%dx%d)", id, cols, rows)
	if f.ResumeFn != nil {
		return f.ResumeFn(ctx, id, cols, rows)
	}
	return client.Session{}, p4FakesUnset("Resume")
}

func (f *fakeSessions) Move(ctx context.Context, id string, account int, confirm bool, cols, rows int) (client.Session, error) {
	if confirm {
		f.took("Move(%s,%d,confirm,%dx%d)", id, account, cols, rows)
	} else {
		f.took("Move(%s,%d,%dx%d)", id, account, cols, rows)
	}
	if f.MoveFn != nil {
		return f.MoveFn(ctx, id, account, confirm, cols, rows)
	}
	return client.Session{}, p4FakesUnset("Move")
}

func (f *fakeSessions) Forget(ctx context.Context, id string) error {
	f.took("Forget(%s)", id)
	if f.ForgetFn != nil {
		return f.ForgetFn(ctx, id)
	}
	return p4FakesUnset("Forget")
}

func (f *fakeSessions) Stop(ctx context.Context, id string) error {
	f.took("Stop(%s)", id)
	if f.StopFn != nil {
		return f.StopFn(ctx, id)
	}
	return p4FakesUnset("Stop")
}

func (f *fakeSessions) Watch(ctx context.Context, id string) (termStream, error) {
	f.took("Watch(%s)", id)
	if f.WatchFn != nil {
		return f.WatchFn(ctx, id)
	}
	return nil, p4FakesUnset("Watch")
}

func (f *fakeSessions) Attach(id string, watch bool) (Attachment, error) {
	if watch {
		f.took("Attach(%s,watch)", id)
	} else {
		f.took("Attach(%s)", id)
	}
	if f.AttachFn != nil {
		return f.AttachFn(id, watch)
	}
	return nil, p4FakesUnset("Attach")
}

func (f *fakeSessions) Defaults() Defaults { return f.Def }

// fakeStream is a termStream fed by the test: output, doc and fail queue
// what Next returns, in order, and Next waits for the next one. Once Next
// has returned an error it returns it again, as *client.Term's does, and
// after Close that error is net.ErrClosed. It records
// every Close, and fails the test if anything else is called on it:
// Type, Fit and Claim, which *client.Term has and a preview must never
// call, fail it. A literal &fakeStream{T: t, Hi: hello} is ready to use.
type fakeStream struct {
	T  testing.TB
	Hi client.Hello

	once   sync.Once
	queue  chan p4FakesNext
	closed chan struct{}
	shut   sync.Once
	closes atomic.Int32
	ended  error // what Next ended with; Next's alone
}

// p4FakesNext is one answer of a fakeStream's Next.
type p4FakesNext struct {
	frame client.Frame
	err   error
}

func (f *fakeStream) init() {
	f.once.Do(func() {
		f.queue = make(chan p4FakesNext, 256)
		f.closed = make(chan struct{})
	})
}

// output queues the CLI's output s.
func (f *fakeStream) output(s string) { f.send(client.Frame{Output: []byte(s)}) }

// doc queues a document, as the server sends one after hello.
func (f *fakeStream) doc(d client.Doc) { f.send(client.Frame{Doc: &d}) }

func (f *fakeStream) send(fr client.Frame) {
	f.init()
	f.queue <- p4FakesNext{frame: fr}
}

// fail queues err: Next returns it where it stands in the queue, and on
// every call after.
func (f *fakeStream) fail(err error) {
	f.init()
	f.queue <- p4FakesNext{err: err}
}

// Closes is how many times Close was called.
func (f *fakeStream) Closes() int { return int(f.closes.Load()) }

// ClosedWithin reports whether Close is called within d. The preview
// closes its stream on a goroutine of its own, so a test waits for it.
func (f *fakeStream) ClosedWithin(d time.Duration) bool {
	f.init()
	select {
	case <-f.closed:
		return true
	case <-time.After(d):
		return false
	}
}

func (f *fakeStream) Hello() client.Hello { return f.Hi }

func (f *fakeStream) Next() (client.Frame, error) {
	f.init()
	if f.ended != nil {
		return client.Frame{}, f.ended
	}
	var n p4FakesNext
	select {
	case <-f.closed:
		n.err = net.ErrClosed
	default:
		select {
		case n = <-f.queue:
		case <-f.closed:
			n.err = net.ErrClosed
		}
	}
	f.ended = n.err
	return n.frame, n.err
}

func (f *fakeStream) Close() error {
	f.init()
	f.closes.Add(1)
	f.shut.Do(func() { close(f.closed) })
	return nil
}

// Type, Fit and Claim are *client.Term's, which the preview never calls:
// it never types, never resizes and never takes the keyboard.
func (f *fakeStream) Type(p []byte) error {
	f.T.Errorf("the stream of %s was typed into: %q", f.Hi.ID, p)
	return errors.New("fake: a preview never types")
}

func (f *fakeStream) Fit(cols, rows uint16) error {
	f.T.Errorf("the stream of %s was resized to %dx%d", f.Hi.ID, cols, rows)
	return errors.New("fake: a preview never resizes")
}

func (f *fakeStream) Claim(force bool) error {
	f.T.Errorf("the stream of %s claimed the keyboard (force %v)", f.Hi.ID, force)
	return errors.New("fake: a preview never takes the keyboard")
}

// fakeAttachment is an Attachment: Run calls RunFn (nil returns nil), and
// Said returns Line. It counts its runs and keeps what the shell set.
type fakeAttachment struct {
	RunFn func() error
	Line  string

	runs           atomic.Int32
	stdin          io.Reader
	stdout, stderr io.Writer
}

func (a *fakeAttachment) Run() error {
	a.runs.Add(1)
	if a.RunFn != nil {
		return a.RunFn()
	}
	return nil
}

func (a *fakeAttachment) SetStdin(r io.Reader)  { a.stdin = r }
func (a *fakeAttachment) SetStdout(w io.Writer) { a.stdout = w }
func (a *fakeAttachment) SetStderr(w io.Writer) { a.stderr = w }
func (a *fakeAttachment) Said() string          { return a.Line }

// Runs is how many times Run was called.
func (a *fakeAttachment) Runs() int { return int(a.runs.Load()) }

// fakeServices is a ServiceBackend. Each call is recorded, as calls()
// writes it: Service(), Act(<act>), Edit(), Invite(<ttl>) and
// TestSink(<sink>). Edit is a call like the others: the real one may look
// on disk for the editor, so a tab calls it inside a command, and a test
// of Update's no I/O sees it if Update does. It answers EditFn's command,
// nil when unset, as where there is no terminal to hand.
//
// Unset, Service answers a daemon that does not run, Edit nil, and every
// other call an error saying it is not set.
type fakeServices struct {
	p4FakesLog

	ServiceFn  func(ctx context.Context) (Service, error)
	ActFn      func(ctx context.Context, act string) (string, error)
	EditFn     func() *exec.Cmd
	InviteFn   func(ctx context.Context, ttl time.Duration) (Invite, error)
	TestSinkFn func(ctx context.Context, sink string) ([]SinkOutcome, error)
}

func (f *fakeServices) Service(ctx context.Context) (Service, error) {
	f.took("Service()")
	if f.ServiceFn != nil {
		return f.ServiceFn(ctx)
	}
	return Service{}, nil
}

func (f *fakeServices) Act(ctx context.Context, act string) (string, error) {
	f.took("Act(%s)", act)
	if f.ActFn != nil {
		return f.ActFn(ctx, act)
	}
	return "", p4FakesUnset("Act")
}

func (f *fakeServices) Edit() *exec.Cmd {
	f.took("Edit()")
	if f.EditFn != nil {
		return f.EditFn()
	}
	return nil
}

func (f *fakeServices) Invite(ctx context.Context, ttl time.Duration) (Invite, error) {
	f.took("Invite(%s)", ttl)
	if f.InviteFn != nil {
		return f.InviteFn(ctx, ttl)
	}
	return Invite{}, p4FakesUnset("Invite")
}

func (f *fakeServices) TestSink(ctx context.Context, sink string) ([]SinkOutcome, error) {
	f.took("TestSink(%s)", sink)
	if f.TestSinkFn != nil {
		return f.TestSinkFn(ctx, sink)
	}
	return nil, p4FakesUnset("TestSink")
}
