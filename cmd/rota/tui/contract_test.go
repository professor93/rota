package tui

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// contractTab is a shellTab that also records each shownMsg it hears.
type contractTab struct {
	*shellTab
	shown []int
}

func (c *contractTab) Update(msg tea.Msg) (tab, tea.Cmd) {
	if s, ok := msg.(shownMsg); ok {
		c.shown = append(c.shown, s.Place)
	}
	c.shellTab.Update(msg)
	return c, nil
}

// R26: every tab hears which tab is shown, once after Init and again each
// time another is, by a key or a click on its title, and not when the one
// shown stays.
func TestShownIsSentOnEverySwitch(t *testing.T) {
	shellRegistry(t)
	tabs := map[int]*contractTab{}
	for _, p := range []int{10, 20} {
		ct := &contractTab{shellTab: &shellTab{title: map[int]string{10: "Ten", 20: "Twenty"}[p]}}
		tabs[p] = ct
		register(p, func(e *env) tab { ct.e = e; return ct })
	}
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
	// quick switches are heard in order. Init's message, should it come
	// after a switch, says the tab shown when it arrives.
	m.Update(press("2")[0])
	want("2 within its Update", 10, 20, 10, 20, 10, 20)
	run(t, m, shownMsg{})
	want("Init's message late", 10, 20, 10, 20, 10, 20, 20)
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
	s.Conversations(ctx)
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
	v.Service(ctx)
	v.Act(ctx, "stop")
	v.Invite(ctx, 10*time.Minute)
	v.TestSink(ctx, "tg")
	if v.Edit() != nil {
		t.Error("an unset Edit has a command")
	}
	if got, want := v.calls(), []string{"Service()", "Act(stop)", "Invite(10m0s)", "TestSink(tg)"}; !slices.Equal(got, want) {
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
	if _, err := f.Next(); !errors.Is(err, boom) {
		t.Errorf("Next after fail gave %v", err)
	}
	f.Close()
	f.Close()
	if _, err := f.Next(); !errors.Is(err, net.ErrClosed) || f.Closes() != 2 {
		t.Errorf("after Close: Next gave %v, and %d closes were recorded", err, f.Closes())
	}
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
