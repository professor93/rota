package tui

import (
	"context"
	"io"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
)

// inputPump is an In shared as the SSH server's is (sshd.TUISession.In):
// the one reader of what is typed, read by the TUI through Read and by an
// attach on Input, one at a time. Hold ends a waiting Read with io.EOF,
// taking nothing, and refuses Reads until Resume; it returns once no Read
// is under way. Each Hold and Resume is recorded, in order. Close ends a
// waiting Read with io.EOF and every Read after it, as the channel ending does.
type inputPump struct {
	c      chan []byte
	closed chan struct{}
	close  sync.Once

	mu      sync.Mutex
	held    bool
	wake    chan struct{}
	reading int
	idle    *sync.Cond
	front   []byte // what a Read could not fit, for the next receiver
	said    []string
}

func newInputPump() *inputPump {
	p := &inputPump{c: make(chan []byte), closed: make(chan struct{}), wake: make(chan struct{})}
	p.idle = sync.NewCond(&p.mu)
	return p
}

func (p *inputPump) Input() <-chan []byte { return p.c }

func (p *inputPump) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	if p.held {
		p.mu.Unlock()
		return 0, io.EOF
	}
	select {
	case <-p.closed:
		p.mu.Unlock()
		return 0, io.EOF
	default:
	}
	if len(p.front) > 0 {
		n := copy(b, p.front)
		p.front = p.front[n:]
		p.mu.Unlock()
		return n, nil
	}
	p.reading++
	wake := p.wake
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.reading--; p.reading == 0 {
			p.idle.Broadcast()
		}
		p.mu.Unlock()
	}()
	select {
	case chunk := <-p.c:
		n := copy(b, chunk)
		if n < len(chunk) {
			p.mu.Lock()
			p.front = append(p.front, chunk[n:]...)
			p.mu.Unlock()
		}
		return n, nil
	case <-wake:
		return 0, io.EOF
	case <-p.closed:
		return 0, io.EOF
	}
}

func (p *inputPump) Close() error {
	p.close.Do(func() { close(p.closed) })
	return nil
}

func (p *inputPump) Hold() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.said = append(p.said, "hold")
	if !p.held {
		p.held = true
		close(p.wake)
	}
	for p.reading > 0 {
		p.idle.Wait()
	}
}

func (p *inputPump) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.said = append(p.said, "resume")
	if p.held {
		p.held = false
		p.wake = make(chan struct{})
	}
}

func (p *inputPump) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.said)
}

// typ types s as one chunk, or fails once nobody has received it in five
// seconds.
func (p *inputPump) typ(t *testing.T, s string) {
	t.Helper()
	select {
	case p.c <- []byte(s):
	case <-time.After(5 * time.Second):
		t.Fatalf("nobody received %q", s)
	}
}

// X2, in a running program: a Sessions-tab attach over an input shared as
// the SSH server's is gets the first key typed after the hand-off. The
// shell holds the input for an Attached (Ended) as it hands the terminal
// over, so Bubble Tea's Read, still waiting, does not take that key; and
// it resumes the input once the attach has returned, so the TUI reads keys
// again. (The same over a real SSH channel, end to end, comes with the
// Sessions tab reached over SSH, phase 4 Task 17.)
func TestASessionsAttachGetsTheFirstKeyTypedAfterIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bubble Tea does not read keys from a reader that is not the console on Windows; the model tests cover the hand-off")
	}
	shellRegistry(t)
	register(tabsSessions, newSessions)
	pump := newInputPump()
	programCloses(t, pump)
	running, first := make(chan struct{}, 1), make(chan string, 1)
	att := &fakeAttachment{Line: "left session audit; it keeps running"}
	att.RunFn = func() error {
		in, ok := att.stdin.(interface{ Input() <-chan []byte })
		if !ok {
			first <- "an input that is no pump"
			return nil
		}
		running <- struct{}{}
		select {
		case b := <-in.Input():
			first <- string(b)
		case <-time.After(10 * time.Second):
			first <- ""
		}
		return nil
	}
	audit := sessionsFixture()[1]
	f := &fakeSessions{
		SessionsFn: func(context.Context) ([]client.Session, error) { return []client.Session{audit}, nil },
		WatchFn:    func(context.Context, string) (termStream, error) { return &fakeStream{T: t}, nil },
		AttachFn:   func(string, bool) (Attachment, error) { return att, nil },
	}
	ended := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), Options{
			Backend: &fakeBackend{}, Sessions: f, In: pump, Out: &programOut{},
			Env: []string{"TERM=xterm-256color"}, Remote: true, Cols: 120, Rows: 40,
		})
		ended <- err
	}()
	// The preview opens on the selected row once the listing is read: the
	// session is there to attach to.
	for deadline := time.Now().Add(20 * time.Second); !slices.Contains(f.calls(), "Watch(t-audit)"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the Sessions tab never showed the session; its backend took %q", f.calls())
		}
	}
	pump.typ(t, "\r")
	programRecv(t, running, "⏎ never handed the terminal to the attach")
	if got := pump.calls(); !slices.Equal(got, []string{"hold"}) {
		t.Fatalf("the attach runs with the input %q, want held", got)
	}
	pump.typ(t, "x")
	if got := programRecv(t, first, "the attach never ended"); got != "x" {
		t.Fatalf("the first key typed after the attach reached it as %q, want x", got)
	}
	for deadline := time.Now().Add(5 * time.Second); !slices.Equal(pump.calls(), []string{"hold", "resume"}); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after the attach the input was %q, want held then resumed", pump.calls())
		}
	}
	// The TUI reads keys again: q twice ends it.
	pump.typ(t, "q")
	time.Sleep(50 * time.Millisecond)
	pump.typ(t, "q")
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("q twice after the attach did not end the TUI")
	}
}
