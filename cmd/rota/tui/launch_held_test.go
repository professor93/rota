package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/internal/fakecli"
)

// heldFake is an attach as Options.Attach makes one: Run plays it, and
// Ended says what end was set.
type heldFake struct {
	mu    sync.Mutex
	end   AttachEnd
	err   error // what Run returns
	ran   int
	in    io.Reader
	onRun func()
}

func (f *heldFake) SetStdin(r io.Reader) { f.mu.Lock(); f.in = r; f.mu.Unlock() }
func (f *heldFake) SetStdout(io.Writer)  {}
func (f *heldFake) SetStderr(io.Writer)  {}

func (f *heldFake) Run() error {
	if f.onRun != nil {
		f.onRun()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran++
	return f.err
}

func (f *heldFake) Ended() AttachEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.end
}

// heldAsk is one call of Options.Attach: the account, and the size it was
// given then.
type heldAsk struct {
	account, cols, rows int
	resized             bool
}

// heldAttach is an Options.Attach that records each call and answers with
// what answer gives.
type heldAttach struct {
	mu     sync.Mutex
	asked  []heldAsk
	answer func(account int) (Attached, error)
}

func (h *heldAttach) attach(_ context.Context, account int, size func() (int, int), resized <-chan struct{}) (Attached, error) {
	c, r := size()
	h.mu.Lock()
	h.asked = append(h.asked, heldAsk{account: account, cols: c, rows: r, resized: resized != nil})
	h.mu.Unlock()
	return h.answer(account)
}

func (h *heldAttach) calls() []heldAsk {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

// heldModel is the Accounts tab with a daemon running, Exec over a fake
// rota that must not be run unless a test says so, and Attach as h.
func heldModel(t *testing.T, h *heldAttach) (*Model, *fakeBackend, *launchExec) {
	t.Helper()
	x := launchFake(t, fakecli.Spec{})
	m, b := accountsModel(t, accountsThree(), func(o *Options) {
		o.Exec = x.exec
		o.Daemon = func(context.Context) Daemon { return Daemon{Running: true} }
		o.Attach = h.attach
	})
	run(t, m, tea.BatchMsg{m.Init()}, size(100, 30))
	if !m.e.daemon.Running {
		t.Fatal("the daemon is not running")
	}
	return m, b, x
}

// heldWatchers is how many watchers of the window are still signed up.
func heldWatchers(m *Model) int {
	m.e.win.mu.Lock()
	defer m.e.win.mu.Unlock()
	return len(m.e.win.subs)
}

func TestEnterOpensAHeldSessionWhenADaemonRuns(t *testing.T) {
	cases := []struct {
		name  string
		end   AttachEnd
		err   error // Run's
		done  error // what the hand-off's end says
		want  []toastMsg
		level int
	}{
		{name: "detached", end: AttachEnd{Detached: true, Session: "api"},
			want: []toastMsg{{Text: "left session api; it keeps running", Level: levelInfo}}},
		{name: "ended", end: AttachEnd{Session: "api", Code: 0},
			want: []toastMsg{{Text: "session api ended (exit 0)", Level: levelInfo}}},
		{name: "ended badly", end: AttachEnd{Session: "api", Code: 3},
			want: []toastMsg{{Text: "session api ended (exit 3)", Level: levelWarn}}},
		{name: "no exit code", end: AttachEnd{Session: "api", Code: -1},
			want: []toastMsg{{Text: "session api ended with no exit code", Level: levelWarn}}},
		// Over SSH the attach's own last line goes to the daemon's stderr,
		// so the TUI says why it was lost itself, once.
		{name: "lost", end: AttachEnd{Session: "api", Err: errors.New("lost api: the daemon went; rota run --attach api tries again")},
			err: errors.New("lost"), done: errors.New("lost"),
			want: []toastMsg{{Text: "lost api: the daemon went; rota run --attach api tries again", Level: levelErr}}},
		// A terminal that did not come back after an attach that went well
		// is said beside how it went.
		{name: "terminal lost", end: AttachEnd{Detached: true, Session: "api"}, done: errors.New("the terminal did not come back"),
			want: []toastMsg{{Text: "left session api; it keeps running", Level: levelInfo},
				{Text: "session api: the terminal did not come back", Level: levelErr}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &heldFake{end: c.end, err: c.err}
			h := &heldAttach{answer: func(int) (Attached, error) { return f, nil }}
			m, b, x := heldModel(t, h)
			stale := launchStale(b)
			// Update starts nothing: the attach is opened by the command it
			// returns.
			_, cmd := m.Update(press("down")[0])
			_ = cmd
			_, cmd = m.Update(press("enter")[0])
			if cmd == nil || len(h.calls()) != 0 {
				t.Fatalf("Update gave %v and asked for %+v", cmd, h.calls())
			}
			_, seen := run(t, m, tea.BatchMsg{cmd})
			hand := launchHandedOff(t, seen)
			if got := h.calls(); len(got) != 1 || got[0] != (heldAsk{account: 2, cols: 100, rows: 30, resized: true}) {
				t.Fatalf("Attach was asked %+v, want account 2 at 100x30 once", got)
			}
			if got := x.runs(); len(got) != 0 {
				t.Fatalf("the CLI was run here too: %q", got)
			}
			if hand.Cmd != Attached(f) {
				t.Fatalf("the hand-off is %T, not the attach", hand.Cmd)
			}
			if n := launchStale(b); n != stale {
				t.Errorf("the listing was read while the terminal was handed over")
			}
			if err := hand.Cmd.Run(); !errors.Is(err, c.err) {
				t.Fatalf("the attach ran %v", err)
			}
			if heldWatchers(m) != 1 {
				t.Errorf("%d watchers of the window while the attach holds it, want 1", heldWatchers(m))
			}
			_, seen = run(t, m, hand.Done(c.done))
			if got := launchToasts(seen); !slices.Equal(got, c.want) {
				t.Errorf("the toasts are %+v, want %+v", got, c.want)
			}
			if n := launchStale(b); n != stale+1 {
				t.Errorf("after the attach the stale reads went from %d to %d, want one more", stale, n)
			}
			if heldWatchers(m) != 0 {
				t.Errorf("the window is still watched for an attach that has ended")
			}
			if p := plain(m); !strings.Contains(p, c.want[0].Text) {
				t.Errorf("the screen does not say %q:\n%s", c.want[0].Text, p)
			}
			// ⏎ works again.
			_, seen = run(t, m, press("enter")...)
			launchHandedOff(t, seen)
			if got := h.calls(); len(got) != 2 {
				t.Errorf("a second ⏎ after the first came back asked %d times in all, want 2", len(got))
			}
		})
	}
}

// The daemon refuses an account another session runs, in a sentence that
// names that session, which is said as it is; nothing is handed over and
// nothing runs here.
func TestABusyAccountNamesItsSession(t *testing.T) {
	const busy = "account is already running — held by session api (0123456789abcdef)"
	h := &heldAttach{answer: func(int) (Attached, error) { return nil, errors.New(busy) }}
	m, b, x := heldModel(t, h)
	stale := launchStale(b)
	_, seen := run(t, m, press("enter")...)
	for _, msg := range seen {
		if _, ok := msg.(handOffMsg); ok {
			t.Errorf("a refused attach was handed the terminal")
		}
	}
	want := toastMsg{Text: busy, Level: levelErr}
	if got := launchToasts(seen); len(got) != 1 || got[0] != want {
		t.Errorf("the toasts are %+v, want %+v", got, want)
	}
	if p := plain(m); !strings.Contains(p, "held by session api") {
		t.Errorf("the screen does not name the session:\n%s", p)
	}
	if got := x.runs(); len(got) != 0 {
		t.Errorf("the CLI was run here: %q", got)
	}
	if n := launchStale(b); n != stale {
		t.Errorf("the listing was read again though nothing ran")
	}
	if heldWatchers(m) != 0 {
		t.Errorf("the window is still watched for an attach that never began")
	}
	// The refusal ends the launch: ⏎ asks again.
	run(t, m, press("enter")...)
	if got := h.calls(); len(got) != 2 {
		t.Errorf("Attach was asked %d times after two ⏎, want 2", len(got))
	}
}

// A daemon that stopped since the header last looked is no daemon: the CLI
// runs here, exactly as with none.
func TestADaemonGoneRunsTheCLIHere(t *testing.T) {
	h := &heldAttach{answer: func(int) (Attached, error) {
		return nil, fmt.Errorf("dialling: %w", ErrNoDaemon)
	}}
	m, b, x := heldModel(t, h)
	_, seen := run(t, m, press("enter")...)
	hand := launchHandedOff(t, seen)
	if got := x.runs(); len(got) != 1 || !slices.Equal(got[0], []string{"run", "1"}) {
		t.Fatalf("Exec was asked for %q, want one run 1", got)
	}
	if got := launchToasts(seen); len(got) != 0 {
		t.Errorf("the toasts are %+v", got)
	}
	if heldWatchers(m) != 0 {
		t.Errorf("the window is still watched for an attach that never began")
	}
	if _, _, err := launchPlay(hand); err != nil {
		t.Fatalf("the run ended %v", err)
	}
	stale := launchStale(b)
	run(t, m, hand.Done(nil))
	if n := launchStale(b); n != stale+1 {
		t.Errorf("after the run the stale reads went from %d to %d, want one more", stale, n)
	}
}

// An Attach that answers nothing, or panics, ends the launch with a toast
// and hands nothing over.
func TestAnAttachThatGivesNothingSaysSo(t *testing.T) {
	cases := []struct {
		name   string
		answer func(int) (Attached, error)
		want   string
	}{
		{"nil", func(int) (Attached, error) { return nil, nil }, "account 1: there was no session to attach to"},
		{"panic", func(int) (Attached, error) { panic("boom") }, "account 1: the attach failed: boom"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &heldAttach{answer: c.answer}
			m, _, x := heldModel(t, h)
			_, seen := run(t, m, press("enter")...)
			for _, msg := range seen {
				if _, ok := msg.(handOffMsg); ok {
					t.Errorf("nothing was handed the terminal")
				}
			}
			if got := launchToasts(seen); len(got) != 1 || got[0] != (toastMsg{Text: c.want, Level: levelErr}) {
				t.Errorf("the toasts are %+v, want an error %q", got, c.want)
			}
			if len(x.runs()) != 0 {
				t.Errorf("the CLI ran here")
			}
			run(t, m, press("enter")...)
			if got := h.calls(); len(got) != 2 {
				t.Errorf("Attach was asked %d times after two ⏎, want 2", len(got))
			}
		})
	}
}

// Two ⏎ read together open one session, or run the CLI once: the second is
// ignored until the first has come back (Task 18's M1).
func TestTwoEntersLaunchOnce(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		f := &heldFake{end: AttachEnd{Detached: true, Session: "api"}}
		h := &heldAttach{answer: func(int) (Attached, error) { return f, nil }}
		m, _, x := heldModel(t, h)
		_, seen := run(t, m, press("enter", "enter", "down", "enter")...)
		hand := launchHandedOff(t, seen)
		if got := h.calls(); len(got) != 1 || len(x.runs()) != 0 {
			t.Fatalf("⏎⏎ asked Attach %+v and ran %q, want one attach", got, x.runs())
		}
		run(t, m, hand.Done(nil))
		_, seen = run(t, m, press("enter")...)
		launchHandedOff(t, seen)
		if got := h.calls(); len(got) != 2 || got[1].account != 2 {
			t.Errorf("after the attach came back ⏎ asked %+v", got)
		}
	})
	t.Run("here", func(t *testing.T) {
		x := launchFake(t, fakecli.Spec{})
		m, _ := accountsModel(t, accountsThree(), func(o *Options) { o.Exec = x.exec })
		run(t, m, tea.BatchMsg{m.Init()}, size(80, 24))
		_, seen := run(t, m, press("enter", "enter")...)
		hand := launchHandedOff(t, seen)
		if got := x.runs(); len(got) != 1 {
			t.Fatalf("⏎⏎ ran %q, want one run", got)
		}
		if _, _, err := launchPlay(hand); err != nil {
			t.Fatal(err)
		}
		run(t, m, hand.Done(nil))
		_, seen = run(t, m, press("enter")...)
		launchHandedOff(t, seen)
		if got := x.runs(); len(got) != 2 {
			t.Errorf("after the run came back ⏎ ran %q, want a second run", got)
		}
	})
	// A run that could not be made ends the launch too.
	t.Run("not made", func(t *testing.T) {
		x := launchFake(t, fakecli.Spec{})
		x.make = func(...string) *exec.Cmd { return nil }
		m, _ := accountsModel(t, accountsThree(), func(o *Options) { o.Exec = x.exec })
		run(t, m, tea.BatchMsg{m.Init()}, size(80, 24))
		run(t, m, press("enter")...)
		run(t, m, press("enter")...)
		if got := x.runs(); len(got) != 2 {
			t.Errorf("two ⏎ asked for %q, want two runs", got)
		}
	})
}

// heldPump is an In that can be held, as the SSH server's pump is: each
// call is recorded in order, with what the attach saw.
type heldPump struct {
	io.Reader
	mu   sync.Mutex
	said []string
}

func (p *heldPump) Hold()   { p.say("hold") }
func (p *heldPump) Resume() { p.say("resume") }
func (p *heldPump) say(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.said = append(p.said, s)
}

func (p *heldPump) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.said)
}

// Over SSH the TUI and an attach take turns at one pump: it is held in
// Update as the attach is handed the terminal, and resumed at the end of
// the attach's own Run, never before.
func TestAnAttachHoldsTheInputItShares(t *testing.T) {
	pump := &heldPump{Reader: strings.NewReader("")}
	f := &heldFake{end: AttachEnd{Detached: true, Session: "api"}}
	f.onRun = func() { pump.say("run") }
	m, _ := accountsModel(t, accountsThree(), func(o *Options) { o.In = pump })
	done := func(error) tea.Msg { return nil }
	_, cmd := m.Update(handOffMsg{Cmd: f, Done: done})
	if cmd == nil {
		t.Fatal("the hand-off gave no command")
	}
	if got := pump.calls(); !slices.Equal(got, []string{"hold"}) {
		t.Fatalf("Update left the pump %q, want held", got)
	}
	c := heldInput(pump, f)
	c.SetStdin(pump)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if got := pump.calls(); !slices.Equal(got, []string{"hold", "hold", "run", "resume"}) {
		t.Errorf("the pump was %q, want held, run, then resumed", got)
	}
	if f.in != io.Reader(pump) {
		t.Errorf("the attach was given %T as its input, not the pump", f.in)
	}
	// Nothing but an attach holds it: a command that reads stdin would
	// read an input held from it.
	pump.said = nil
	m.Update(handOffMsg{Cmd: &tailed{}, Done: done})
	if got := pump.calls(); len(got) != 0 {
		t.Errorf("a command not an attach did %q to the pump", got)
	}
	// And an In that cannot be held is handed over as it is.
	if c := heldInput(strings.NewReader(""), f); c != tea.ExecCommand(f) {
		t.Errorf("an attach over a plain reader was wrapped: %T", c)
	}
}
