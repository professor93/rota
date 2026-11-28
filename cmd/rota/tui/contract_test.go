package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// contractTab is a shellTab that also records each shownMsg it hears. It
// opens an overlay when it hears its own place, with opens set, and on e
// hands the terminal to Services' editor, with editor set.
type contractTab struct {
	*shellTab
	place  int
	shown  []int
	opens  bool
	editor ServiceBackend
}

func (c *contractTab) Update(msg tea.Msg) (tab, tea.Cmd) {
	if s, ok := msg.(shownMsg); ok {
		c.shown = append(c.shown, s.Place)
		if c.opens && s.Place == c.place {
			c.e.open(&shellOverlay{})
		}
	}
	if k, ok := msg.(tea.KeyPressMsg); ok && c.editor != nil && k.String() == "e" {
		// As the contract says: Edit is made inside the command, and
		// what it gives is handed over as it is, nil or not.
		sv := c.editor
		return c, func() tea.Msg {
			return handOffMsg{Cmd: execTail(sv.Edit()), Done: func(err error) tea.Msg {
				return toastMsg{Text: fmt.Sprintf("no editor: %v", err), Level: levelErr}
			}}
		}
	}
	c.shellTab.Update(msg)
	return c, nil
}

// contractTabs registers a contractTab at each place.
func contractTabs(t *testing.T, places ...int) map[int]*contractTab {
	t.Helper()
	shellRegistry(t)
	names := map[int]string{10: "Ten", 20: "Twenty", 30: "Thirty", 40: "Forty"}
	tabs := map[int]*contractTab{}
	for _, p := range places {
		ct := &contractTab{shellTab: &shellTab{title: names[p]}, place: p}
		tabs[p] = ct
		register(p, func(e *env) tab { ct.e = e; return ct })
	}
	return tabs
}

// R26: every tab hears which tab is shown, once after Init and again each
// time another is, by a key or a click on its title, and not when the one
// shown stays.
func TestShownIsSentOnEverySwitch(t *testing.T) {
	tabs := contractTabs(t, 10, 20)
	m := shellModel(t, &fakeBackend{}, &fakeTicks{})
	want := func(step string, places ...int) {
		t.Helper()
		for p, ct := range tabs {
			if !slices.Equal(ct.shown, places) {
				t.Errorf("after %s tab %d heard shown %v, want %v", step, p, ct.shown, places)
			}
		}
	}
	shellStart(t, m)
	want("Init", 10)

	run(t, m, press("2")...)
	want("2", 10, 20)
	run(t, m, press("[")...)
	want("[", 10, 20, 10)
	// The tab shown stays: nothing is said.
	run(t, m, press("1")...)
	want("1 again", 10, 20, 10)
	run(t, m, press("]")...)
	want("]", 10, 20, 10, 20)

	// A click on a tab's title shows it too.
	_, at := m.chromeLeft()
	run(t, m, tea.MouseClickMsg{X: at[0][0], Y: 0})
	want("a click on Ten", 10, 20, 10, 20, 10)

	// A switch is told at once, within the Update that made it, so two
	// quick switches are heard in order.
	m.Update(press("2")[0])
	want("2 within its Update", 10, 20, 10, 20, 10, 20)
}

// A key typed before Init's message arrives switches and tells every tab;
// Init's message then says nothing more, so no tab hears a place twice.
func TestATypedAheadSwitchIsToldOnce(t *testing.T) {
	tabs := contractTabs(t, 10, 20)
	m := shellModel(t, &fakeBackend{}, &fakeTicks{})
	start := m.Init()
	run(t, m, size(80, 24), press("2")[0], tea.BatchMsg{start})
	for p, ct := range tabs {
		if !slices.Equal(ct.shown, []int{20}) {
			t.Errorf("tab %d heard shown %v, want [20] once", p, ct.shown)
		}
	}
}

// An overlay a tab opens on hearing it is shown opens within the Update
// that switched, as env.open promises, so the next key reaches it.
func TestAnOverlayOpenedOnShownOpensAtOnce(t *testing.T) {
	tabs := contractTabs(t, 10, 20)
	tabs[20].opens = true
	m := shellModel(t, &fakeBackend{}, &fakeTicks{})
	shellStart(t, m)
	m.Update(press("2")[0])
	if len(m.stack) != 1 || len(m.e.opening) != 0 {
		t.Errorf("after the Update that switched: %d overlay(s) open, %d still waiting", len(m.stack), len(m.e.opening))
	}
	run(t, m, press("x")...)
	if o, ok := m.stack[0].(*shellOverlay); !ok || !slices.Equal(o.keys, []string{"x"}) || len(tabs[20].keys) != 0 {
		t.Errorf("the key after the switch went to the tab under the overlay: %q", tabs[20].keys)
	}
}

// Services' Edit is made inside a command, never in Update; and a nil one,
// where there is no terminal to hand, is never handed to Bubble Tea, which
// would panic on it: the hand-off's end says so instead.
func TestANilEditIsNeverHandedOver(t *testing.T) {
	tabs := contractTabs(t, 10)
	sv := &fakeServices{}
	tabs[10].editor = sv
	m := shellModel(t, &fakeBackend{}, &fakeTicks{})
	shellStart(t, m)
	m.Update(press("e")[0])
	if got := sv.calls(); len(got) != 0 {
		t.Errorf("Update called %q", got)
	}
	_, seen := run(t, m, press("e")...)
	if got := sv.calls(); !slices.Equal(got, []string{"Edit()"}) {
		t.Errorf("the command made %q, want one Edit()", got)
	}
	said := false
	for _, msg := range seen {
		if tm, ok := msg.(toastMsg); ok && strings.HasPrefix(tm.Text, "no editor: ") {
			said = true
		}
	}
	if !said {
		t.Errorf("a nil Edit was not said; the commands gave %#v", seen)
	}
}

// The fakes later tasks drive their tabs with are the contract's, and
// *client.Term is the stream the preview reads.
func TestTheFakesAreBackends(t *testing.T) {
	var _ SessionBackend = (*fakeSessions)(nil)
	var _ ServiceBackend = (*fakeServices)(nil)
	var _ termStream = (*fakeStream)(nil)
	var _ Attachment = (*fakeAttachment)(nil)
	var _ termStream = (*client.Term)(nil)

	ctx := context.Background()
	s := &fakeSessions{}
	if l, err := s.Sessions(ctx); l != nil || err != nil {
		t.Errorf("an unset Sessions answers %v, %v; want none", l, err)
	}
	if l, err := s.Conversations(ctx); l != nil || err != nil {
		t.Errorf("an unset Conversations answers %v, %v; want none", l, err)
	}
	s.Create(ctx, NewSession{Account: 12, Cwd: "/w", Label: "api", Resume: "c1", Worktree: true, RemoteControl: true, Cols: 80, Rows: 24})
	s.Create(ctx, NewSession{Cols: 120, Rows: 40})
	if _, err := s.Resume(ctx, "s1", 100, 30); err == nil {
		t.Error("an unset Resume answers no error")
	}
	s.Move(ctx, "s1", 13, true, 100, 30)
	s.Move(ctx, "s1", 13, false, 80, 24)
	s.Forget(ctx, "s1")
	s.Stop(ctx, "s1")
	s.Watch(ctx, "s1")
	s.Attach("s1", true)
	s.Attach("s1", false)
	s.Defaults()
	want := []string{
		"Sessions()", "Conversations()",
		"Create(#12,80x24,cwd=/w,label=api,resume=c1,worktree,remote-control)", "Create(auto,120x40)",
		"Resume(s1,100x30)", "Move(s1,13,confirm,100x30)", "Move(s1,13,80x24)",
		"Forget(s1)", "Stop(s1)", "Watch(s1)", "Attach(s1,watch)", "Attach(s1)",
	}
	if got := s.calls(); !slices.Equal(got, want) {
		t.Errorf("calls\n got %q\nwant %q", got, want)
	}

	v := &fakeServices{}
	if sv, err := v.Service(ctx); err != nil || sv.Running || sv.Local {
		t.Errorf("an unset Service answers %+v, %v; want a daemon that does not run", sv, err)
	}
	v.Act(ctx, "stop")
	if v.Edit() != nil {
		t.Error("an unset Edit has a command")
	}
	v.Invite(ctx, 10*time.Minute)
	v.TestSink(ctx, "tg")
	if got, want := v.calls(), []string{"Service()", "Act(stop)", "Edit()", "Invite(10m0s)", "TestSink(tg)"}; !slices.Equal(got, want) {
		t.Errorf("service calls\n got %q\nwant %q", got, want)
	}

	ran := 0
	a := &fakeAttachment{RunFn: func() error { ran++; return nil }, Line: "detached from s1"}
	if err := a.Run(); err != nil || ran != 1 || a.Said() != "detached from s1" {
		t.Errorf("the attachment ran %d time(s), %v, and said %q", ran, err, a.Said())
	}

	f := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	if f.Hello().Cols != 100 {
		t.Errorf("hello %+v", f.Hello())
	}
	f.output("hi")
	if fr, err := f.Next(); err != nil || string(fr.Output) != "hi" {
		t.Errorf("Next gave %q, %v", fr.Output, err)
	}
	boom := errors.New("boom")
	f.fail(boom)
	f.output("after")
	for i := range 2 {
		if fr, err := f.Next(); !errors.Is(err, boom) {
			t.Errorf("Next %d after fail gave %q, %v; an error is said again, as *client.Term's is", i+1, fr.Output, err)
		}
	}
	f.Close()
	f.Close()
	if f.Closes() != 2 {
		t.Errorf("%d closes were recorded, want 2", f.Closes())
	}
	g := &fakeStream{T: t}
	g.Close()
	if _, err := g.Next(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Next after Close gave %v", err)
	}

	// Anything but Hello, Next and Close fails the test.
	rec := &contractTB{TB: t}
	h := &fakeStream{T: rec, Hi: client.Hello{ID: "s1"}}
	h.Type([]byte("x"))
	h.Fit(80, 24)
	h.Claim(true)
	if len(rec.errs) != 3 {
		t.Errorf("Type, Fit and Claim reported %d failure(s), want 3: %q", len(rec.errs), rec.errs)
	}
}

// contractTB is a test that keeps the failures reported to it rather than
// failing.
type contractTB struct {
	testing.TB
	errs []string
}

func (c *contractTB) Errorf(format string, args ...any) {
	c.errs = append(c.errs, fmt.Sprintf(format, args...))
}

// newP4Env is an env at 80×24, without colour, on the tests' clock, for the
// role and listing given.
func TestTheP4EnvIsTheTestsOwn(t *testing.T) {
	list := Listing{Default: 1}
	e := newP4Env(t, Options{}, "watch", list)
	if e.width != 80 || e.height != 24 || !e.now().Equal(p4FakesNow) || e.control() || e.list.Default != 1 {
		t.Errorf("env %dx%d at %v, control %v, default %d", e.width, e.height, e.now(), e.control(), e.list.Default)
	}
	if c, r := e.win.size(); c != 80 || r != 24 {
		t.Errorf("window %dx%d", c, r)
	}
	if e := newP4Env(t, Options{}, "control", list); !e.control() || e.b == nil {
		t.Error("a control env cannot change things, or has no Backend")
	}
}
