package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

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
			want: []toastMsg{{Text: "session api was interrupted", Level: levelWarn}}},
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
			if got, want := launchToasts(seen), (toastMsg{Text: "opening a session on #2 home@example.com…", Level: levelInfo}); len(got) != 1 || got[0] != want {
				t.Errorf("as it opened the toasts were %+v, want %+v", got, want)
			}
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
	want := []toastMsg{{Text: "opening a session on #1 work@example.com…", Level: levelInfo}, {Text: busy, Level: levelErr}}
	if got := heldSorted(launchToasts(seen)); !slices.Equal(got, want) {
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
	if got := launchToasts(seen); len(got) != 1 || got[0].Text != "opening a session on #1 work@example.com…" {
		t.Errorf("the toasts are %+v, want only the opening", got)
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
		{"nil", func(int) (Attached, error) { return nil, nil }, "#1 work@example.com: there was no session to attach to"},
		{"panic", func(int) (Attached, error) { panic("boom") }, "#1 work@example.com: the attach failed: boom"},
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
			if got := heldSorted(launchToasts(seen)); len(got) != 2 || got[1] != (toastMsg{Text: c.want, Level: levelErr}) {
				t.Errorf("the toasts are %+v, want the opening and an error %q", got, c.want)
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

// heldExecOf is the command a Bubble Tea program would run for cmd, as
// Update returned it: the ExecCommand inside the tea.Exec message it gives,
// which Bubble Tea keeps in an unexported field, read here as it is.
func heldExecOf(t *testing.T, cmd tea.Cmd) tea.ExecCommand {
	t.Helper()
	var found []tea.ExecCommand
	var walk func(msg tea.Msg)
	walk = func(msg tea.Msg) {
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				if c != nil {
					walk(c())
				}
			}
			return
		}
		v := reflect.ValueOf(msg)
		if !v.IsValid() || v.Kind() != reflect.Struct || v.Type().String() != "tea.execMsg" {
			return
		}
		cp := reflect.New(v.Type()).Elem()
		cp.Set(v)
		f := cp.FieldByName("cmd")
		found = append(found, reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface().(tea.ExecCommand))
	}
	walk(cmd())
	if len(found) != 1 {
		t.Fatalf("the command gave %d tea.Exec, want 1", len(found))
	}
	return found[0]
}

// heldWriter is a screen an attach is handed, told apart by its name.
type heldWriter struct{ io.Writer }

// Over SSH the TUI and an attach take turns at one pump: it is held in
// Update as the attach is handed the terminal, and resumed at the end of
// the attach's own Run, never before. What Bubble Tea is given to run is
// what Update returned, so one handed the attach unwrapped, whose pump is
// then never resumed and leaves the TUI deaf, fails here.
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
	c := heldExecOf(t, cmd)
	// As Bubble Tea's exec does: its input, its screen, then Run.
	screen := &heldWriter{io.Discard}
	c.SetStdin(pump)
	c.SetStdout(screen)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if got := pump.calls(); !slices.Equal(got, []string{"hold", "run", "resume"}) {
		t.Errorf("the pump was %q, want held, run, then resumed", got)
	}
	if f.in != io.Reader(pump) {
		t.Errorf("the attach was given %T as its input, not the pump", f.in)
	}
	// A panic in the attach still resumes the pump.
	pump.said = nil
	g := &heldFake{onRun: func() { panic("boom") }}
	_, cmd = m.Update(handOffMsg{Cmd: g, Done: done})
	func() {
		defer func() { _ = recover() }()
		_ = heldExecOf(t, cmd).Run()
	}()
	if got := pump.calls(); !slices.Equal(got, []string{"hold", "resume"}) {
		t.Errorf("an attach that panicked left the pump %q, want held then resumed", got)
	}
	// Nothing but an attach holds it: a command that reads stdin would
	// read an input held from it.
	pump.said = nil
	tl := &tailed{c: &exec.Cmd{}}
	_, cmd = m.Update(handOffMsg{Cmd: tl, Done: done})
	if got := pump.calls(); len(got) != 0 {
		t.Errorf("a command not an attach did %q to the pump", got)
	}
	if c := heldExecOf(t, cmd); c != tea.ExecCommand(tl) {
		t.Errorf("a command not an attach was handed over as %T", c)
	}
	// And over an In that cannot be held the attach is handed over as it is.
	m2, _ := accountsModel(t, accountsThree(), func(o *Options) { o.In = strings.NewReader("") })
	_, cmd = m2.Update(handOffMsg{Cmd: f, Done: done})
	if c := heldExecOf(t, cmd); c != tea.ExecCommand(f) {
		t.Errorf("an attach over a plain reader was handed over as %T", c)
	}
}

// heldScreen records the screen an attach is handed.
type heldScreen struct {
	heldFake
	out io.Writer
}

func (s *heldScreen) SetStdout(w io.Writer) { s.out = w }

// The wrapper that resumes the pump hands the attach its screen exactly as
// Bubble Tea gives it: over SSH the attach takes its own channel back from
// what the TUI writes through.
func TestAHeldAttachGetsItsScreenAsGiven(t *testing.T) {
	pump := &heldPump{Reader: strings.NewReader("")}
	s := &heldScreen{}
	m, _ := accountsModel(t, accountsThree(), func(o *Options) { o.In = pump })
	_, cmd := m.Update(handOffMsg{Cmd: s, Done: func(error) tea.Msg { return nil }})
	c := heldExecOf(t, cmd)
	w := &heldWriter{io.Discard}
	c.SetStdout(w)
	if s.out != io.Writer(w) {
		t.Errorf("the attach was handed %T as its screen, not what was given", s.out)
	}
	_ = c.Run()
}

// heldSorted is toasts with "opening…" first, then the rest as they came.
func heldSorted(toasts []toastMsg) []toastMsg {
	out := slices.Clone(toasts)
	slices.SortStableFunc(out, func(a, b toastMsg) int {
		ao, bo := strings.HasPrefix(a.Text, "opening "), strings.HasPrefix(b.Text, "opening ")
		switch {
		case ao && !bo:
			return -1
		case bo && !ao:
			return 1
		}
		return 0
	})
	return out
}

// While a held session is being opened, a further ⏎ waits and is told so
// once, and quitting names the session it would stop.
func TestOpeningASessionSaysSo(t *testing.T) {
	gate := make(chan struct{})
	f := &heldFake{end: AttachEnd{Detached: true, Session: "api"}}
	h := &heldAttach{answer: func(int) (Attached, error) { <-gate; return f, nil }}
	m, _, _ := heldModel(t, h)
	_, seen := run(t, m, press("enter", "enter", "enter")...)
	wait := toastMsg{Text: "the session on #1 work@example.com is still opening; ⏎ waits until it is back", Level: levelInfo}
	// The opening toast and the wait come from commands running side by
	// side: in either order, each once.
	want := []toastMsg{{Text: "opening a session on #1 work@example.com…", Level: levelInfo}, wait}
	if got := heldSorted(launchToasts(seen)); !slices.Equal(got, want) {
		t.Errorf("⏎⏎⏎ said %+v, want %+v", got, want)
	}
	if p := plain(m); !strings.Contains(p, wait.Text) {
		t.Errorf("the screen does not say it waits:\n%s", p)
	}
	run(t, m, press("q")...)
	if p := plain(m); !strings.Contains(p, "the session being opened on #1 work@example.com ends too") {
		t.Errorf("the quit ask does not name the session being opened:\n%s", p)
	}
	close(gate)
	_, seen = await(t, m)
	hand := launchHandedOff(t, seen)
	if got := h.calls(); len(got) != 1 {
		t.Fatalf("Attach was asked %d times, want once", len(got))
	}
	run(t, m, hand.Done(nil))
	if b := accountsOf(m).Busy(); b != "" {
		t.Errorf("after the attach came back the tab is busy with %q", b)
	}
	// The next ⏎ that waits is told again.
	gate2 := make(chan struct{})
	h.answer = func(int) (Attached, error) { <-gate2; return f, nil }
	_, seen = run(t, m, press("enter", "enter")...)
	if got := heldSorted(launchToasts(seen)); !slices.Equal(got, want) {
		t.Errorf("a second launch's ⏎⏎ said %+v", got)
	}
	close(gate2)
	await(t, m)
}

// A ⏎ while `rota run` is being started is told so too.
func TestRunStartingSaysSo(t *testing.T) {
	gate := make(chan struct{})
	x := launchFake(t, fakecli.Spec{})
	inner := x.exec
	m, _ := accountsModel(t, accountsThree(), func(o *Options) {
		o.Exec = func(args ...string) *exec.Cmd { <-gate; return inner(args...) }
	})
	run(t, m, tea.BatchMsg{m.Init()}, size(80, 24))
	_, seen := run(t, m, press("enter", "enter")...)
	want := toastMsg{Text: "rota run 1 is starting; ⏎ waits until it is back", Level: levelInfo}
	if got := launchToasts(seen); len(got) != 1 || got[0] != want {
		t.Errorf("⏎⏎ said %+v, want %+v", got, want)
	}
	if b := accountsOf(m).Busy(); b != "" {
		t.Errorf("a run here starting makes the tab busy with %q", b)
	}
	close(gate)
	await(t, m)
}
