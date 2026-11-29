package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// The picker under what changes around it: the floor, esc, the session
// changing, a deadline, stale answers, accounts dying, and the offer's
// conditions (Task 14's review).

// sessionsMoveMany is docs pass's account, #13, and n other claude
// accounts, #20 on, with a codex one beside them.
func sessionsMoveMany(n int) Listing {
	l := Listing{Accounts: []wire.Account{sessionsMoveAccount(13, 1, "home@example.com", 40, 12),
		{ID: 3, Provider: "codex", Email: "cdx@example.com", Status: rota.StatusOK, Order: 2}}}
	for i := range n {
		l.Accounts = append(l.Accounts, sessionsMoveAccount(20+i, 3+i, fmt.Sprintf("a%d@example.com", 20+i), 10, 5))
	}
	return l
}

func TestTheConversationNoteIsWholeAtTheFloor(t *testing.T) {
	note := func(id int) string {
		return fmt.Sprintf("rota cannot tell whether #%d is in the same organization: ", id) + holdwire.MoveThinking
	}
	for _, n := range []int{4, 8} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			made := client.Session{ID: "t-docs", Name: "docs pass", Provider: "claude", Account: 20 + n - 1, Started: p4FakesNow}
			f := &fakeSessions{CreateFn: func(context.Context, NewSession) (client.Session, bool, error) { return made, false, nil }}
			h := sessionsMoveOn(t, f, sessionsMoveMany(n))
			// 60×14 leaves the body 12 rows; 14 is drawn as well.
			h.e.width, h.body = 60, 12
			o := sessionsMovePick(t, h, "docs pass")
			for i := range n {
				for _, rows := range []int{12, 14} {
					view := o.View(60, rows)
					if strings.Count(view, "\n")+1 > rows {
						t.Errorf("the picker has more than %d lines", rows)
					}
					for _, l := range strings.Split(ansi.Strip(view), "\n") {
						if textWidth(l) > 60 {
							t.Errorf("%q is wider than 60", l)
						}
					}
					if !strings.Contains(sessionsMoveText(view), note(20+i)) {
						t.Errorf("at 60×%d with #%d chosen the note is not whole:\n%s", rows, 20+i, ansi.Strip(view))
					}
					if !strings.Contains(ansi.Strip(view), fmt.Sprintf(">   #%d ", 20+i)) {
						t.Errorf("at 60×%d the chosen #%d is not drawn:\n%s", rows, 20+i, ansi.Strip(view))
					}
				}
				if i == n-1 && n == 8 {
					golden(t, "move-60x14", sessionsPlain(o.View(60, 14)))
				}
				run(t, h, press("down")...)
			}
			// Too short for the note: ⏎ sends nothing until it is drawn whole.
			h.body = 6
			h.View()
			run(t, h, press("enter")...)
			if got := sessionsMoveCalls(f); len(got) != 0 {
				t.Errorf("⏎ sent %q with the note cut", got)
			}
			h.body = 12
			h.View()
			run(t, h, press("enter")...)
			want := fmt.Sprintf("Create(#%d,60x24,cwd=/home/me/docs,resume=d0c5a55e-1111-4222-8333-444455556666)", 20+n-1)
			// The Create, then the tab's attach to what it started (Task 12).
			if got := sessionsMoveCalls(f); !slices.Equal(got, []string{want, "Attach(t-docs)"}) {
				t.Errorf("the calls are %q, want %q and its attach", got, want)
			}
		})
	}
}

func TestEscBeforeTheConfirmSaysNothingMoved(t *testing.T) {
	release := make(chan struct{})
	f := &fakeSessions{MoveFn: func(context.Context, string, int, bool, int, int) (client.Session, error) {
		<-release
		return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "refactor is running"}
	}}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	sessionsMovePick(t, h, "refactor")
	run(t, h, press("enter")...)
	run(t, h, press("esc")...)
	if len(h.stack) != 0 {
		t.Fatal("esc left the picker open while its move was out")
	}
	close(release)
	await(t, h)
	if !slices.Contains(h.toasts, "refactor was not moved: refactor is running; m asks again") {
		t.Errorf("the toasts %q do not say nothing moved", h.toasts)
	}
	if got := sessionsMoveCalls(f); !slices.Equal(got, []string{"Move(t-refactor,13,80x24)"}) {
		t.Errorf("the calls are %q, want the unconfirmed one alone", got)
	}

	// A confirm already on its way to the picker is waited for: esc
	// leaves it open, to be asked.
	fix := sessionsFixture()
	o := newMovePicker(h.e, sessRow{S: &fix[0]}).(*sessionsMove)
	o.moving = "moving"
	o.leg.Store(sessionsMoveAsked)
	o.Update(press("esc")[0])
	if o.Closed() {
		t.Errorf("esc closed a picker whose confirm was on its way")
	}
}

func TestAConfirmClosesWhenItsSessionChanges(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*client.Session)
	}{
		{"moved", func(s *client.Session) { s.Account, s.AccountLabel = 14, "old@example.com" }},
		{"ended", func(s *client.Session) { s.State, s.Ended = "ended", sessionsTime(p4FakesNow) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeSessions{MoveFn: func(context.Context, string, int, bool, int, int) (client.Session, error) {
				return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "sure?"}
			}}
			h := sessionsMoveOn(t, f, sessionsMoveListing(40))
			o := sessionsMovePick(t, h, "refactor")
			run(t, h, press("enter")...)
			if o.ask == nil {
				t.Fatal("no confirm")
			}
			list := sessionsFixture()
			c.change(&list[0])
			run(t, h, sessionsMsg{List: list})
			if len(h.stack) != 0 {
				t.Fatal("the confirm outlived the change")
			}
			if !slices.Contains(h.toasts, "refactor changed; m asks again") {
				t.Errorf("the toasts %q do not say it changed", h.toasts)
			}
			run(t, h, press("y")...)
			if got := sessionsMoveCalls(f); !slices.Equal(got, []string{"Move(t-refactor,13,80x24)"}) {
				t.Errorf("the calls are %q: y sent something", got)
			}
		})
	}

	// While it is still being chosen for, the picker follows the session:
	// moved to #13, it offers #12 and no longer #13.
	h := sessionsMoveOn(t, &fakeSessions{}, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "refactor")
	list := sessionsFixture()
	list[0].Account = 13
	run(t, h, sessionsMsg{List: list})
	if view := ansi.Strip(o.View(80, 24)); h.top() != o || !strings.Contains(view, "#12 work@") || strings.Contains(view, "#13 home@") {
		t.Errorf("the picker did not follow the session to #13:\n%s", view)
	}
}

func TestGoneStaysWhenItsSessionIsListedAgain(t *testing.T) {
	f := &fakeSessions{}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "refactor")
	out := sessionsMsg{List: sessionsFixture()[1:]}
	run(t, h, out, out)
	if !o.gone {
		t.Fatal("two polls without it did not make it gone")
	}
	run(t, h, sessionsMsg{List: sessionsFixture()})
	const gone = "session refactor is gone (forgotten, or moved elsewhere)"
	if view := sessionsMoveText(o.View(80, 24)); !o.gone || !strings.Contains(view, gone) {
		t.Errorf("listed again, the picker no longer says it is gone:\n%s", view)
	}
	if keys := o.Keys(); len(keys) != 1 || keys[0].Help().Desc != "close" {
		t.Errorf("listed again, the keys are %q, want close alone", sessionsMoveBindingKeys(keys))
	}
	run(t, h, press("enter")...)
	if len(h.stack) != 0 {
		t.Errorf("⏎ did not close it")
	}
	if got := sessionsMoveCalls(f); len(got) != 0 {
		t.Errorf("⏎ sent %q", got)
	}
}

func TestAnAccountGoneFromTheListingIsUnmarked(t *testing.T) {
	h := sessionsMoveOn(t, &fakeSessions{}, sessionsMoveListing(90))
	if !h.tab().over[12] {
		t.Fatal("#12 over at the first listing is not marked")
	}
	l := sessionsMoveListing(90)
	l.Accounts = l.Accounts[1:]
	run(t, h, listingMsg{Listing: l})
	if _, ok := h.tab().over[12]; ok {
		t.Errorf("#12, gone from the listing, is still marked")
	}
}

func TestAConfirmClosesWhenOnlyItsStateChanges(t *testing.T) {
	f := &fakeSessions{MoveFn: func(context.Context, string, int, bool, int, int) (client.Session, error) {
		return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "sure?"}
	}}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "fix-tests")
	run(t, h, press("enter")...)
	if o.ask == nil {
		t.Fatal("no confirm")
	}
	// Interrupted to ended: the same account, stopped both times.
	list := sessionsFixture()
	list[2].State = "ended"
	run(t, h, sessionsMsg{List: list})
	if len(h.stack) != 0 || !slices.Contains(h.toasts, "fix-tests changed; m asks again") {
		t.Fatalf("the confirm outlived a change of state: open %d, toasts %q", len(h.stack), h.toasts)
	}
	run(t, h, press("y")...)
	if got := sessionsMoveCalls(f); !slices.Equal(got, []string{"Move(t-fix,13,80x24)"}) {
		t.Errorf("the calls are %q: y sent something", got)
	}
}

func TestAMoveThatTimesOutIsStillRunning(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, fmt.Errorf("no answer: %w", context.DeadlineExceeded)} {
		f := &fakeSessions{MoveFn: func(context.Context, string, int, bool, int, int) (client.Session, error) {
			return client.Session{}, err
		}}
		h := sessionsMoveOn(t, f, sessionsMoveListing(40))
		sessionsMovePick(t, h, "fix-tests")
		run(t, h, press("enter")...)
		if !slices.Contains(h.toasts, "the move of fix-tests is still running on the server; it shows in the list when done") ||
			slices.ContainsFunc(h.toasts, func(s string) bool { return strings.Contains(s, "was not moved") }) {
			t.Errorf("a move cut by its deadline says %q", h.toasts)
		}
	}
}

func TestAStaleAnswerReachesOnlyItsPicker(t *testing.T) {
	h := sessionsMoveOn(t, &fakeSessions{}, sessionsMoveListing(40))
	fix := sessionsFixture()
	old := newMovePicker(h.e, sessRow{S: &fix[2]}).(*sessionsMove)
	o := sessionsMovePick(t, h, "refactor")
	run(t, h, sessionsMoveMsg{o: old, ask: &client.Refusal{Reason: "confirm", Message: "sure?"}}, sessionsMoveMsg{o: old})
	if o.ask != nil || o.Closed() || h.top() != o {
		t.Errorf("another picker's answer reached this one: ask %v, closed %v", o.ask, o.Closed())
	}
}

func TestTheChoiceLeavesAnAccountThatDies(t *testing.T) {
	f := &fakeSessions{}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "refactor")
	l := sessionsMoveListing(40)
	l.Accounts[2].Status = rota.StatusReauth // #13; #14 is dead already
	run(t, h, listingMsg{Listing: l})
	if o.sel != 0 {
		t.Errorf("the choice stayed on dead #%d", o.sel)
	}
	run(t, h, press("enter")...)
	if got := sessionsMoveCalls(f); len(got) != 0 {
		t.Errorf("⏎ with every account dead sent %q", got)
	}
	run(t, h, press("esc")...)
	notes := sessionsMovePick(t, h, "notes")
	if notes.sel != 12 {
		t.Fatalf("notes chose #%d, want #12", notes.sel)
	}
	l.Accounts[0].Status = rota.StatusReauth
	l.Accounts[2].Status = rota.StatusOK
	run(t, h, listingMsg{Listing: l})
	if notes.sel != 13 {
		t.Errorf("the choice is #%d after #12 died, want #13", notes.sel)
	}
}

func TestTheOfferNeedsACrossingAndAMovableSession(t *testing.T) {
	const offer = "#12 work@example.com is over its 80%: m moves refactor to another account"
	// Over at the first listing: marked at once, and no crossing, so no
	// offer, then or after.
	h := sessionsMoveOn(t, &fakeSessions{}, sessionsMoveListing(90))
	if len(h.toasts) != 0 || !h.tab().over[12] {
		t.Errorf("an account over at the first listing: toasts %q, marked %v; want a mark and no offer", h.toasts, h.tab().over[12])
	}
	if view := ansi.Strip(h.tab().View(120, 40)); !strings.Contains(view, "over") {
		t.Errorf("the mark is not drawn:\n%s", view)
	}
	run(t, h, listingMsg{Listing: sessionsMoveListing(95)})
	if len(h.toasts) != 0 || !h.tab().over[12] {
		t.Errorf("still over: toasts %q, marked %v", h.toasts, h.tab().over[12])
	}
	// #13 crosses with nothing m can move running on it: marked, no offer;
	// and back below, unmarked.
	h = sessionsMoveOn(t, &fakeSessions{}, sessionsMoveListing(40))
	l := sessionsMoveListing(40)
	l.Accounts[2] = sessionsMoveAccount(13, 3, "home@example.com", 95, 12)
	run(t, h, listingMsg{Listing: l})
	if len(h.toasts) != 0 || !h.tab().over[13] {
		t.Errorf("an account with no session crossed: toasts %q, marked %v; want a mark and no offer", h.toasts, h.tab().over[13])
	}
	run(t, h, listingMsg{Listing: sessionsMoveListing(40)})
	if h.tab().over[13] {
		t.Errorf("#13 is back below and still marked")
	}
	// A watch principal is marked and offered nothing.
	h = sessionsMoveOnAs(t, &fakeSessions{}, sessionsMoveListing(70), "watch")
	run(t, h, listingMsg{Listing: sessionsMoveListing(85)})
	if slices.Contains(h.toasts, offer) || !h.tab().over[12] {
		t.Errorf("watch: toasts %q, marked %v; want no offer and a mark", h.toasts, h.tab().over[12])
	}
}

func TestGoneIsNotJudgedWhileAMoveIsOut(t *testing.T) {
	e := newP4Env(t, Options{Sessions: &fakeSessions{}}, "control", sessionsMoveListing(40))
	fix := sessionsFixture()
	o := newMovePicker(e, sessRow{S: &fix[0]}).(*sessionsMove)
	o.View(80, 24)
	o.Update(press("enter")[0])
	if o.moving == "" {
		t.Fatal("enter sent no move")
	}
	for range 3 {
		o.Update(sessionsMsg{List: fix[1:]})
	}
	if o.gone {
		t.Errorf("the session was judged gone while its move was out")
	}
}

func TestTheConfirmsYesGoesWhereItWasAsked(t *testing.T) {
	f := &fakeSessions{MoveFn: func(_ context.Context, _ string, _ int, confirm bool, _, _ int) (client.Session, error) {
		if !confirm {
			return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "sure?"}
		}
		return sessionsFixture()[0], nil
	}}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	sessionsMovePick(t, h, "refactor")
	run(t, h, press("enter")...)
	l := sessionsMoveListing(40)
	l.Accounts = []wire.Account{l.Accounts[3], l.Accounts[0], sessionsMoveAccount(15, 5, "new@example.com", 1, 1)}
	run(t, h, listingMsg{Listing: l})
	run(t, h, press("y")...)
	want := []string{"Move(t-refactor,13,80x24)", "Move(t-refactor,13,confirm,80x24)"}
	if got := sessionsMoveCalls(f); !slices.Equal(got, want) {
		t.Errorf("the calls are %q, want %q", got, want)
	}
}

// A conversation's move given up on by esc while its Create is out (N5):
// the person left, so the session it starts is not attached to, whenever
// the Create answers. It is kept, selected, and said once, with how to
// attach to it. One that answers before esc attaches, as ever.
func TestEscWhileAConversationMovesDoesNotAttach(t *testing.T) {
	made := client.Session{ID: "t-docs", Name: "docs pass", Provider: "claude", Account: 12, Kind: "account",
		Started: p4FakesNow, Conversation: "d0c5a55e-1111-4222-8333-444455556666"}
	release := make(chan struct{})
	f := &fakeSessions{CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
		<-release
		return made, true, nil
	}, Def: Defaults{Store: "/home/me/.rota"}}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "docs pass")
	o.View(80, 24)
	run(t, h, press("down")...)
	o.View(80, 24)
	run(t, h, press("enter")...)
	if o.moving == "" {
		t.Fatal("enter sent no Create")
	}
	run(t, h, press("esc")...)
	if len(h.stack) != 0 {
		t.Fatal("esc left the picker open while its Create was out")
	}
	close(release)
	_, msgs := await(t, h)
	if got := sessionsMoveCalls(f); !slices.Equal(got, []string{"Create(#12,80x24,cwd=/home/me/docs,resume=d0c5a55e-1111-4222-8333-444455556666)"}) {
		t.Errorf("the calls are %q, want the Create alone and no attach", got)
	}
	if c := sessionsMoveChanged(msgs); len(c) != 1 || c[0].Attach || c[0].Session.ID != "t-docs" {
		t.Errorf("the move said %+v, want one change that does not attach", c)
	}
	if h.tab().sel != "s:t-docs" {
		t.Errorf("the selection is %q, want the session started", h.tab().sel)
	}
	said := "moved docs pass to #12 work@example.com; it runs there, and ⏎ in Sessions attaches to it"
	if n := slices.Index(h.toasts, said); n < 0 || slices.Contains(h.toasts[n+1:], said) {
		t.Errorf("the toasts %q do not say %q once", h.toasts, said)
	}
	if !slices.Contains(h.toasts, "started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)") {
		t.Errorf("the toasts %q do not say the daemon started", h.toasts)
	}

}

// sessionsMoveConvOut is the Sessions tab over a Create that waits for
// release and then answers with made, started and err, its picker on docs
// pass with #12 chosen and the Create sent.
func sessionsMoveConvOut(t *testing.T, release chan struct{}, made client.Session, started bool, err error) (*sessionsMoveHost, *fakeSessions, *sessionsMove) {
	t.Helper()
	f := &fakeSessions{CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
		<-release
		return made, started, err
	}, Def: Defaults{Store: "/home/me/.rota"},
		AttachFn: func(string, bool) (Attachment, error) { return &fakeAttachment{}, nil }}
	h := sessionsMoveOn(t, f, sessionsMoveListing(40))
	o := sessionsMovePick(t, h, "docs pass")
	o.View(80, 24)
	run(t, h, press("down")...)
	o.View(80, 24)
	run(t, h, press("enter")...)
	if o.moving == "" {
		t.Fatal("enter sent no Create")
	}
	return h, f, o
}

// An answer already on its way when esc comes is waited for: esc leaves
// the picker open, and the tab attaches to the session as ever.
func TestEscAfterAConversationsCreateAnsweredStillAttaches(t *testing.T) {
	made := client.Session{ID: "t-docs", Name: "docs pass", Provider: "claude", Account: 12, Kind: "account",
		Started: p4FakesNow, Conversation: "d0c5a55e-1111-4222-8333-444455556666"}
	release := make(chan struct{})
	h, f, o := sessionsMoveConvOut(t, release, made, false, nil)
	close(release)
	for deadline := time.Now().Add(5 * time.Second); o.leg.Load() != sessionsMoveAsked; {
		if time.Now().After(deadline) {
			t.Fatal("the Create's answer never came")
		}
		time.Sleep(time.Millisecond)
	}
	h.Update(press("esc")[0])
	if len(h.stack) != 1 {
		t.Fatal("esc closed a picker whose conversation's session was on its way")
	}
	_, msgs := await(t, h)
	if c := sessionsMoveChanged(msgs); len(c) != 1 || !c[0].Attach || c[0].Session.ID != "t-docs" {
		t.Errorf("the move said %+v, want one change that attaches", c)
	}
	if got := sessionsMoveCalls(f); !slices.Contains(got, "Attach(t-docs)") {
		t.Errorf("the calls are %q, want the attach", got)
	}
	if len(h.stack) != 0 {
		t.Errorf("the picker stayed open after its answer")
	}
}

// A conversation's Create that fails after starting a daemon still says
// the daemon started, as r and n do, whether or not esc left the picker
// first.
func TestAConversationMoveThatFailsSaysTheDaemonStarted(t *testing.T) {
	for _, esc := range []bool{false, true} {
		release := make(chan struct{})
		h, f, _ := sessionsMoveConvOut(t, release, client.Session{}, true, errors.New("no room"))
		if esc {
			run(t, h, press("esc")...)
			if len(h.stack) != 0 {
				t.Fatal("esc left the picker open while its Create was out")
			}
		}
		close(release)
		await(t, h)
		for _, say := range []string{"docs pass was not moved: no room",
			"started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)"} {
			if !slices.Contains(h.toasts, say) {
				t.Errorf("esc %v: the toasts %q do not say %q", esc, h.toasts, say)
			}
		}
		if got := sessionsMoveCalls(f); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "Attach(") }) {
			t.Errorf("esc %v: the calls are %q: a failed move attached", esc, got)
		}
	}
}
