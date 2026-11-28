package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	rota "github.com/professor93/rota/lib"
)

// sessionsActOn is the Sessions tab over a fake backend holding the
// fixture, which set may configure further, for role, shown and with its
// first poll read.
func sessionsActOn(t *testing.T, role string, o Options, set func(f *fakeSessions)) (*sessionsHost, *fakeSessions) {
	t.Helper()
	f := &fakeSessions{
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil },
	}
	if set != nil {
		set(f)
	}
	o.Sessions = f
	host, _ := sessionsOn(t, role, o)
	return host, f
}

// sessionsActToasts is the text of every toast among seen.
func sessionsActToasts(seen []tea.Msg) []string {
	var out []string
	for _, m := range seen {
		if ts, ok := m.(toastMsg); ok {
			out = append(out, ts.Text)
		}
	}
	return out
}

// sessionsActHand is the one hand-off among seen.
func sessionsActHand(t *testing.T, seen []tea.Msg) handOffMsg {
	t.Helper()
	var hands []handOffMsg
	for _, m := range seen {
		if h, ok := m.(handOffMsg); ok {
			hands = append(hands, h)
		}
	}
	if len(hands) != 1 {
		t.Fatalf("%d hand-offs, not 1, among %v", len(hands), seen)
	}
	return hands[0]
}

// sessionsActCount is how many of calls are call.
func sessionsActCount(calls []string, call string) int {
	n := 0
	for _, c := range calls {
		if c == call {
			n++
		}
	}
	return n
}

// sessionsActAttaches answers every Attach with a fakeAttachment that ends
// saying line.
func sessionsActAttaches(line string) func(f *fakeSessions) {
	return func(f *fakeSessions) {
		f.AttachFn = func(string, bool) (Attachment, error) { return &fakeAttachment{Line: line}, nil }
	}
}

// sessionsActLive is fix-tests as a resume answers it: live again, started
// at the tests' clock.
func sessionsActLive() client.Session {
	s := sessionsFixture()[2]
	s.State, s.Status, s.Ended, s.Exit, s.Started, s.Resumable = "live", "running", nil, nil, p4FakesNow, false
	return s
}

func TestEnterAttachesAndComesBack(t *testing.T) {
	said := "left session refactor; it keeps running"
	host, f := sessionsActOn(t, "control", Options{}, sessionsActAttaches(said))
	sessionsSelect(t, host.tab(), "refactor")
	_, seen := run(t, host, press("enter")...)
	if got := f.calls(); !slices.Contains(got, "Attach(t-refactor)") {
		t.Fatalf("enter on a live session called %q", got)
	}
	hand := sessionsActHand(t, seen)
	// X2: the shell knows an attach by Attached, and over SSH holds the
	// shared input for one, so the first key after it reaches the session.
	x, ok := hand.Cmd.(Attached)
	if !ok {
		t.Fatalf("the attach handed over, %T, is not an Attached", hand.Cmd)
	}
	if err := x.Run(); err != nil {
		t.Fatalf("the attach's Run: %v", err)
	}
	if end := x.Ended(); end.Session != "refactor" || end.Err != nil {
		t.Errorf("the attach ended as %+v", end)
	}
	polls := sessionsActCount(f.calls(), "Sessions()")
	_, seen = run(t, host, hand.Done(nil))
	if got := sessionsActToasts(seen); !slices.Equal(got, []string{said}) {
		t.Errorf("coming back said %q, not %q", got, said)
	}
	if n := sessionsActCount(f.calls(), "Sessions()"); n != polls+1 {
		t.Errorf("coming back polled %d times, not once", n-polls)
	}
	// What the attach said is cleaned, and a failed hand-off is said too.
	sessionsSelect(t, host.tab(), "audit")
	_, seen = run(t, host, press("enter")...)
	sessionsActHand(t, seen)
	// A failed attach is said once, as an error: its last line, else its
	// error. A clean end says its line as information.
	levels := func(seen []tea.Msg) []toastMsg {
		var out []toastMsg
		for _, m := range seen {
			if ts, ok := m.(toastMsg); ok {
				out = append(out, ts)
			}
		}
		return out
	}
	_, seen = run(t, host, attachedMsg{ID: "t-audit", Said: "the session went away\x1b[2J", Err: errors.New("attach: read: connection reset")})
	if got, want := levels(seen), []toastMsg{{Text: "the session went away", Level: levelErr}}; !slices.Equal(got, want) {
		t.Errorf("an attach that failed said %+v, not %+v", got, want)
	}
	run(t, host, press("enter")...)
	_, seen = run(t, host, attachedMsg{ID: "t-audit", Err: errors.New("the terminal did not come back")})
	if got, want := levels(seen), []toastMsg{{Text: "the terminal did not come back", Level: levelErr}}; !slices.Equal(got, want) {
		t.Errorf("an attach that failed with no line said %+v, not %+v", got, want)
	}
	run(t, host, press("enter")...)
	_, seen = run(t, host, attachedMsg{ID: "t-audit", Said: "left session audit; it keeps running"})
	if got, want := levels(seen), []toastMsg{{Text: "left session audit; it keeps running", Level: levelInfo}}; !slices.Equal(got, want) {
		t.Errorf("an attach that ended well said %+v, not %+v", got, want)
	}
	// An attach that cannot be made is said, and the next ⏎ attaches.
	f.AttachFn = func(string, bool) (Attachment, error) { return nil, client.ErrNoDaemon }
	_, seen = run(t, host, press("enter")...)
	if got := sessionsActToasts(seen); len(got) != 1 || !strings.Contains(got[0], client.ErrNoDaemon.Error()) {
		t.Errorf("an attach with no daemon said %q", got)
	}
	f.AttachFn = func(string, bool) (Attachment, error) { return nil, nil }
	_, seen = run(t, host, press("enter")...)
	if got := sessionsActToasts(seen); !slices.Equal(got, []string{"there was nothing to attach to"}) {
		t.Errorf("an attach that answered nothing said %q", got)
	}
	if host.tab().act.attached != "" {
		t.Errorf("the tab still thinks %q is attached", host.tab().act.attached)
	}
}

func TestThePreviewClosesWhileAttached(t *testing.T) {
	ticks := &fakeTicks{clock: p4FakesNow}
	var mu sync.Mutex
	var streams []*fakeStream
	host, f := sessionsActOn(t, "control", Options{Tick: ticks.tick}, func(f *fakeSessions) {
		sessionsActAttaches("left")(f)
		f.WatchFn = func(_ context.Context, id string) (termStream, error) {
			s := &fakeStream{T: t, Hi: client.Hello{ID: id, Cols: 120, Rows: 40}}
			mu.Lock()
			streams = append(streams, s)
			mu.Unlock()
			return s, nil
		}
	})
	opened := func() []*fakeStream {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(streams)
	}
	s := host.tab()
	sessionsSelect(t, s, "refactor")
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	before := opened()

	_, seen := run(t, host, press("enter")...)
	hand := sessionsActHand(t, seen)
	// The tab says it follows the session attached to, so follow opens no
	// preview of it while the terminal is handed over.
	if s.act.attached != "t-refactor" || s.following != "t-refactor" {
		t.Errorf("while attached: attached %q, following %q", s.act.attached, s.following)
	}
	for _, st := range before {
		if st.Closes() == 0 {
			t.Errorf("the preview's stream of %s was not closed before the hand-off", st.Hi.ID)
		}
	}
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	if n := len(opened()); n != len(before) {
		t.Errorf("%d previews were opened while attached", n-len(before))
	}
	run(t, host, hand.Done(nil))
	if s.act.attached != "" {
		t.Errorf("after the attach the tab still has %q attached", s.act.attached)
	}
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	after := opened()
	sessionsActDrain(t, host)
	if len(before) == 0 {
		t.Skip("the preview is Task 11's stub: it opens no stream, so its closing and reopening are not seen until Task 11 is merged")
	}
	if len(after) != len(before)+1 || after[len(after)-1].Hi.ID != "t-refactor" {
		t.Errorf("after the attach the preview opened %d streams, not one of t-refactor; watches %q",
			len(after)-len(before), f.calls())
	}
}

func TestAConversationOnASpentAccountIsNotMovedByItself(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, nil)
	s := host.tab()
	for _, c := range []struct {
		name string
		set  func(i int)
		want string
	}{
		{"over its limit", func(i int) {
			host.e.list.Accounts[i].Metered, host.e.list.Accounts[i].Percent, host.e.list.Accounts[i].Threshold = true, 91, 80
		}, "#13 home@example.com cannot take it now (over its 80%); m moves it to another account"},
		{"dead", func(i int) { host.e.list.Accounts[i].Status = rota.StatusReauth },
			"#13 home@example.com cannot take it now (dead); m moves it to another account"},
		{"limited", func(i int) { host.e.list.Accounts[i].Status = rota.StatusLimited },
			"#13 home@example.com cannot take it now (limited); m moves it to another account"},
		{"login ended", func(i int) { host.e.list.Accounts[i].LoginUntil = p4FakesNow.Add(-time.Hour).Format(time.RFC3339) },
			"#13 home@example.com cannot take it now (login ended); m moves it to another account"},
	} {
		host.e.list = sessionsListing()
		c.set(2)
		sessionsSelect(t, s, "docs pass")
		for _, k := range []string{"r", "enter"} {
			_, seen := run(t, host, press(k)...)
			if got := sessionsActToasts(seen); !slices.Equal(got, []string{c.want}) {
				t.Errorf("%s: %s said %q, not %q", c.name, k, got, c.want)
			}
		}
	}
	for _, call := range f.calls() {
		if strings.HasPrefix(call, "Create(") || strings.HasPrefix(call, "Move(") {
			t.Errorf("a conversation on a spent account was started elsewhere: %s", call)
		}
	}
}

func TestWatchAttachesWatching(t *testing.T) {
	host, f := sessionsActOn(t, "watch", Options{}, sessionsActAttaches(""))
	sessionsSelect(t, host.tab(), "refactor")
	run(t, host, press("enter")...)
	run(t, host, attachedMsg{ID: "t-refactor"})
	sessionsSelect(t, host.tab(), "audit")
	run(t, host, press("w")...)
	var attaches []string
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "Attach(") {
			attaches = append(attaches, c)
		}
	}
	if want := []string{"Attach(t-refactor,watch)", "Attach(t-audit,watch)"}; !slices.Equal(attaches, want) {
		t.Errorf("a watch principal's ⏎ and w asked %q, not %q", attaches, want)
	}
	// Control's w watches too.
	host, f = sessionsActOn(t, "control", Options{}, sessionsActAttaches(""))
	sessionsSelect(t, host.tab(), "refactor")
	run(t, host, press("w")...)
	if !slices.Contains(f.calls(), "Attach(t-refactor,watch)") {
		t.Errorf("control's w asked %q", f.calls())
	}
}

func TestResumeStartsAtThisSizeAndAttaches(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.ResumeFn = func(context.Context, string, int, int) (client.Session, error) { return sessionsActLive(), nil }
	})
	run(t, host, size(100, 30))
	sessionsSelect(t, host.tab(), "fix-tests")
	_, seen := run(t, host, press("r")...)
	var changes []string
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "Resume(") || strings.HasPrefix(c, "Attach(") {
			changes = append(changes, c)
		}
	}
	if want := []string{"Resume(t-fix,100x30)", "Attach(t-fix)"}; !slices.Equal(changes, want) {
		t.Errorf("r called %q, not %q", changes, want)
	}
	if got := sessionsActToasts(seen); !slices.Equal(got, []string{"resuming fix-tests…", "resumed fix-tests"}) {
		t.Errorf("r said %q", got)
	}
	sessionsActHand(t, seen)
	if r, _ := host.tab().current(); r.S == nil || r.S.ID != "t-fix" {
		t.Errorf("after the resume %+v is selected", r)
	}
}

func TestOwnResumeHoldsItsSession(t *testing.T) {
	release := make(chan struct{})
	host, f := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.ResumeFn = func(ctx context.Context, _ string, _, _ int) (client.Session, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return sessionsActLive(), nil
		}
	})
	s := host.tab()
	sessionsSelect(t, s, "fix-tests")
	run(t, host, press("r")...)
	// A second r while the first is out sends nothing more.
	run(t, host, press("r")...)
	if n := sessionsActCount(f.calls(), "Resume(t-fix,80x24)"); n != 1 {
		t.Errorf("two r sent %d resumes", n)
	}
	without := slices.DeleteFunc(sessionsFixture(), func(x client.Session) bool { return x.ID == "t-fix" })
	resuming := sessionsFixture()
	resuming[2].State, resuming[2].Resumable = "resuming", false
	for i, list := range [][]client.Session{without, without, resuming, without, without, without} {
		run(t, host, sessionsMsg{List: list})
		if r, ok := s.current(); !ok || r.S == nil || r.S.ID != "t-fix" {
			t.Fatalf("poll %d without it: %v selected among %q", i, r, sessionsNames(s))
		}
	}
	// The server said resuming: the row says so, x is not offered, and the
	// details say it is resuming.
	if !strings.Contains(sessionsPlain(s.View(80, 24)), "resuming") {
		t.Errorf("a resuming session is not drawn as resuming:\n%s", sessionsPlain(s.View(80, 24)))
	}
	close(release)
	await(t, host)
	if r, _ := s.current(); r.S == nil || r.S.ID != "t-fix" {
		t.Errorf("after the resume answered %+v is selected", r)
	}
	if s.act.holding != "" || len(s.act.out) != 0 {
		t.Errorf("the resume is still held: %q %v", s.act.holding, s.act.out)
	}
}

func TestAResumingSessionIsDrawnAndKeptAsResuming(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, nil)
	s := host.tab()
	list := sessionsFixture()
	list[2].State, list[2].Resumable = "resuming", false
	run(t, host, sessionsMsg{List: list})
	sessionsSelect(t, s, "fix-tests")
	r, _ := s.current()
	words, _ := sessionsWords(s.e.th, r)
	if !slices.Equal(words, []string{"resuming"}) {
		t.Errorf("a resuming session's status reads %q", words)
	}
	d := ansi.Strip(strings.Join(s.details(r, 200), "\n"))
	if !strings.Contains(d, "resuming") || strings.Contains(d, "ended") || strings.Contains(d, "interrupted") ||
		strings.Contains(d, sessionsWhyNot(*r.S)) {
		t.Errorf("a resuming session's details:\n%s", d)
	}
	// On its way back it offers no action: no ⏎, r, m, s or x.
	for _, k := range s.Keys() {
		if h := k.Help().Key; h == "x" || h == "⏎" || h == "m" || h == "r" || h == "s" {
			t.Errorf("a resuming session offers %s", h)
		}
	}
	got := sessionsCalls(s)
	_, seen := run(t, host, press("enter", "m", "r", "s")...)
	if g := got(); len(g) != 0 || len(sessionsActToasts(seen)) != 0 {
		t.Errorf("keys on a resuming session reached %q and said %q", g, sessionsActToasts(seen))
	}
	s.do = newSessions(s.e).(*sessionsTab).do
	if o := s.forget(*r.S); !o.Closed() {
		t.Errorf("forget opened a confirm on a resuming session")
	}
	run(t, host, press("x")...)
	if len(host.opened) != 0 || slices.Contains(f.calls(), "Forget(t-fix)") {
		t.Errorf("x on a resuming session opened %v, called %q", host.opened, f.calls())
	}
}

func TestResumingAConversationCreatesOnItsAccount(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.CreateFn = func(_ context.Context, n NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-new-" + n.Resume[:4], Name: "", Provider: "claude", Account: n.Account,
				State: "live", Status: "running", Cwd: n.Cwd, Conversation: n.Resume, Started: p4FakesNow}, false, nil
		}
	})
	s := host.tab()
	creates := func() []string {
		var out []string
		for _, c := range f.calls() {
			if strings.HasPrefix(c, "Create(") {
				out = append(out, c)
			}
		}
		return out
	}
	sessionsSelect(t, s, "docs pass")
	_, seen := run(t, host, press("enter")...)
	if got := sessionsActToasts(seen); !slices.Equal(got, []string{"resuming docs pass…", "resumed docs pass"}) {
		t.Errorf("resuming a conversation said %q", got)
	}
	sessionsActHand(t, seen)
	run(t, host, attachedMsg{ID: "t-new-d0c5"})
	// The shared home's goes to the first claude account, in listing
	// order, that keeps its conversations there.
	sessionsSelect(t, s, "notes")
	run(t, host, press("r")...)
	run(t, host, attachedMsg{ID: "t-new-5a4e"})
	host.e.list.Accounts[0].Sessions = "own"
	sessionsSelect(t, s, "notes")
	run(t, host, press("r")...)
	run(t, host, attachedMsg{ID: "t-new-5a4e"})
	want := []string{
		"Create(#13,80x24,cwd=/home/me/docs,resume=d0c5a55e-1111-4222-8333-444455556666)",
		"Create(#12,80x24,cwd=/home/me/notes,resume=5a4ed000-1111-4222-8333-444455556666)",
		"Create(#13,80x24,cwd=/home/me/notes,resume=5a4ed000-1111-4222-8333-444455556666)",
	}
	if got := creates(); !slices.Equal(got, want) {
		t.Errorf("resuming conversations created\n%q\nnot\n%q", got, want)
	}
	// With no claude account keeping the shared home, nothing is started.
	for i := range host.e.list.Accounts {
		host.e.list.Accounts[i].Sessions = "own"
	}
	sessionsSelect(t, s, "notes")
	_, seen = run(t, host, press("r")...)
	if got := sessionsActToasts(seen); len(got) != 1 || !strings.Contains(got[0], "m moves notes") {
		t.Errorf("a shared conversation with no account for it said %q", got)
	}
	if n := len(creates()); n != 3 {
		t.Errorf("%d creates, not 3", n)
	}
}

func TestStartingTheDaemonIsSaid(t *testing.T) {
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.Def = Defaults{Store: "/home/me/.rota"}
		f.CreateFn = func(_ context.Context, n NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-new", Name: "docs", State: "live", Started: p4FakesNow}, true, nil
		}
	})
	sessionsSelect(t, host.tab(), "docs pass")
	_, seen := run(t, host, press("r")...)
	want := "started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)"
	if got := sessionsActToasts(seen); !slices.Contains(got, want) {
		t.Errorf("a create that started the daemon said %q", got)
	}
}

func TestStopAndForgetAskFirst(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		f.StopFn = func(context.Context, string) error { return nil }
		f.ForgetFn = func(context.Context, string) error { return nil }
	})
	s := host.tab()
	for _, c := range []struct {
		row, key, call, title, body, said string
	}{
		{"refactor", "s", "Stop(t-refactor)", "Stop refactor?",
			"Its CLI is sent a hangup. A worktree it used is left as it is.", "stopped refactor"},
		{"fix-tests", "x", "Forget(t-fix)", "Forget fix-tests?",
			"Its record goes; the conversation stays in the account's home, and rota run 12 --resume f1e7e575-aaaa-4bbb-8ccc-dddddddddddd still resumes it.",
			"forgot fix-tests"},
	} {
		ask := func() overlay {
			t.Helper()
			sessionsSelect(t, s, c.row)
			host.opened = nil
			run(t, host, press(c.key)...)
			if len(host.opened) != 1 {
				t.Fatalf("%s opened %d overlays", c.key, len(host.opened))
			}
			return host.opened[0]
		}
		for _, no := range []string{"n", "esc"} {
			o := ask()
			if v := ansi.Strip(o.View(200, 10)); !strings.Contains(v, c.title) || !strings.Contains(v, c.body) {
				t.Errorf("%s asks:\n%s", c.key, v)
			}
			o, cmd := o.Update(press(no)[0])
			if !o.Closed() || cmd != nil {
				t.Errorf("%s then %s: closed %v, cmd %v", c.key, no, o.Closed(), cmd != nil)
			}
		}
		if n := sessionsActCount(f.calls(), c.call); n != 0 {
			t.Errorf("n and esc sent %s %d times", c.call, n)
		}
		o := ask()
		_, cmd := o.Update(press("y")[0])
		if n := sessionsActCount(f.calls(), c.call); n != 0 {
			t.Errorf("y sent %s before its command ran", c.call)
		}
		_, seen := run(t, host, tea.BatchMsg{cmd})
		if n := sessionsActCount(f.calls(), c.call); n != 1 {
			t.Errorf("y sent %s %d times, not once", c.call, n)
		}
		if got := sessionsActToasts(seen); !slices.Equal(got, []string{c.said}) {
			t.Errorf("%s said %q", c.call, got)
		}
	}
	// A forget the daemon refuses as the session on its way back (409
	// moving) says it is being resumed; any other refusal is said in the
	// daemon's words.
	for _, c := range []struct {
		no   *client.Refusal
		want string
	}{
		{&client.Refusal{Status: 409, Reason: "moving", Message: "session fix-tests is being resumed"},
			"fix-tests is being resumed; it was not forgotten"},
		{&client.Refusal{Status: 409, Reason: "foreign", Message: "session fix-tests's record cannot be read, so this rota can neither resume nor forget it"},
			"fix-tests was not forgotten: session fix-tests's record cannot be read, so this rota can neither resume nor forget it"},
		{&client.Refusal{Status: 409, Reason: "running", Message: "session fix-tests is live; s stops it"},
			"fix-tests was not forgotten: session fix-tests is live; s stops it"},
	} {
		f.ForgetFn = func(context.Context, string) error { return c.no }
		sessionsSelect(t, s, "fix-tests")
		host.opened = nil
		run(t, host, press("x")...)
		_, cmd := host.opened[0].Update(press("y")[0])
		_, seen := run(t, host, tea.BatchMsg{cmd})
		if got := sessionsActToasts(seen); !slices.Equal(got, []string{c.want}) {
			t.Errorf("a forget refused 409 %s said %q, not %q", c.no.Reason, got, c.want)
		}
	}
}

func TestCopyGivesTheWorktree(t *testing.T) {
	host, _ := sessionsActOn(t, "watch", Options{}, nil)
	for _, c := range []struct{ row, path string }{
		{"refactor", "/home/me/api/.claude/worktrees/refactor"},
		{"audit", "/home/me/infra"},
	} {
		sessionsSelect(t, host.tab(), c.row)
		_, seen := run(t, host, press("c")...)
		var copied []string
		for _, m := range seen {
			if cm, ok := m.(clipboardMsg); ok {
				copied = append(copied, cm.Text)
			}
		}
		if !slices.Equal(copied, []string{c.path}) {
			t.Errorf("c on %s copied %q, not %q", c.row, copied, c.path)
		}
		if got := sessionsActToasts(seen); !slices.Equal(got, []string{"copied " + c.path}) {
			t.Errorf("c on %s said %q", c.row, got)
		}
	}
	// What a folder may be named with is copied as it is, and said
	// cleaned: an emoji, a ZWJ sequence, other scripts. A path that is not
	// UTF-8, or holds a control character (C0 or C1) or a bidirectional
	// control, is not copied at all.
	refused := "the folder's path holds characters a terminal acts on; it was not copied"
	cases := []struct {
		name, path string
		ok         bool
	}{
		{"emoji", "/home/me/🚀 launch", true},
		{"zwj", "/home/me/👨‍👩‍👧 notes", true},
		{"scripts", "/home/me/日本語/हिन्दी/عربي", true},
		{"newline", "/home/me/x\nrm -rf ~", false},
		{"escape", "/home/me/\x1b]52;c;aGk=\x07y", false},
		{"c1", "/home/me/x\u0085y", false},
		{"del", "/home/me/x\x7fy", false},
		{"not utf-8", "/home/me/x\xffy", false},
	}
	for _, r := range []rune{0x061c, 0x200e, 0x200f, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069} {
		cases = append(cases, struct {
			name, path string
			ok         bool
		}{fmt.Sprintf("bidi %U", r), "/home/me/txt." + string(r) + "exe.sh", false})
	}
	var list []client.Session
	for i, c := range cases {
		list = append(list, client.Session{ID: fmt.Sprintf("t-path-%d", i), Name: c.name, State: "live", Cwd: "/home/me",
			ConversationCwd: c.path, Started: sessionsAgo(time.Duration(i+1) * time.Minute)})
	}
	run(t, host, sessionsMsg{List: list})
	for _, c := range cases {
		sessionsSelect(t, host.tab(), c.name)
		_, seen := run(t, host, press("c")...)
		var copied []string
		for _, m := range seen {
			if cm, ok := m.(clipboardMsg); ok {
				copied = append(copied, cm.Text)
			}
		}
		said := refused
		if c.ok {
			said = "copied " + clean(c.path)
			if !slices.Equal(copied, []string{c.path}) {
				t.Errorf("c on %s copied %q, not %q", c.name, copied, c.path)
			}
		} else if len(copied) != 0 {
			t.Errorf("c on %s copied %q", c.name, copied)
		}
		if got := sessionsActToasts(seen); !slices.Equal(got, []string{said}) {
			t.Errorf("c on %s said %q, not %q", c.name, got, said)
		}
	}
	if zwj := cases[1].path; clean(zwj) == zwj {
		t.Fatalf("the ZWJ folder is the same cleaned; the test proves nothing about the toast")
	}
}

func TestARefusalIsAToast(t *testing.T) {
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		f.ResumeFn = func(context.Context, string, int, int) (client.Session, error) {
			return client.Session{}, &client.Refusal{Status: 409, Reason: "conversation",
				Message: "session x\x1b[2J is on conversation f1e7e575; attach to it, or m moves it"}
		}
		f.StopFn = func(context.Context, string) error { return errors.New("the daemon\x07 went away") }
		f.CreateFn = func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{}, false, &client.Refusal{Status: 400, Message: "the folder /home/me/docs is gone"}
		}
	})
	s := host.tab()
	sessionsSelect(t, s, "fix-tests")
	_, seen := run(t, host, press("r")...)
	sessionsSelect(t, s, "docs pass")
	_, more := run(t, host, press("r")...)
	seen = append(seen, more...)
	sessionsSelect(t, s, "refactor")
	host.opened = nil
	run(t, host, press("s")...)
	_, cmd := host.opened[0].Update(press("y")[0])
	_, more = run(t, host, tea.BatchMsg{cmd})
	seen = append(seen, more...)
	want := []string{
		"resuming fix-tests…",
		"fix-tests was not resumed: session x is on conversation f1e7e575; attach to it, or m moves it",
		"resuming docs pass…",
		"docs pass was not resumed: the folder /home/me/docs is gone",
		"refactor was not stopped: the daemon went away",
	}
	if got := sessionsActToasts(seen); !slices.Equal(got, want) {
		t.Errorf("refusals said\n%q\nnot\n%q", got, want)
	}
	if len(s.act.out) != 0 || s.act.holding != "" {
		t.Errorf("a refused resume is still out: %v %q", s.act.out, s.act.holding)
	}
	// A refused resume can be asked again.
	sessionsSelect(t, s, "fix-tests")
	_, seen = run(t, host, press("r")...)
	if len(sessionsActToasts(seen)) != 2 {
		t.Errorf("a second r after a refusal said %q", sessionsActToasts(seen))
	}
}

func TestASessionThatEndsAtOnceIsSaid(t *testing.T) {
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.ResumeFn = func(context.Context, string, int, int) (client.Session, error) { return sessionsActLive(), nil }
	})
	s := host.tab()
	ended := func(after time.Duration, exit *int) []client.Session {
		list := sessionsFixture()
		list[2] = sessionsActLive()
		list[2].State, list[2].Ended, list[2].Exit = "ended", sessionsTime(p4FakesNow.Add(after)), exit
		return list
	}
	say := "fix-tests ended right after it started (exit 1); its conversation may not be in this account's home"
	for _, c := range []struct {
		name string
		list []client.Session
		want []string
	}{
		{"ended at once", ended(2*time.Second, sessionsInt(1)), []string{say}},
		{"ended with no code", ended(3*time.Second, nil),
			[]string{"fix-tests ended right after it started (no exit code); its conversation may not be in this account's home"}},
		{"ended later", ended(30*time.Second, sessionsInt(1)), nil},
		{"the record from before", sessionsFixture(), nil},
	} {
		run(t, host, sessionsMsg{List: sessionsFixture()})
		sessionsSelect(t, s, "fix-tests")
		_, seen := run(t, host, press("r")...)
		run(t, host, attachedMsg{ID: "t-fix"})
		_, seen = run(t, host, sessionsMsg{List: c.list})
		if got := sessionsActToasts(seen); !slices.Equal(got, c.want) {
			t.Errorf("%s: said %q, not %q", c.name, got, c.want)
		}
		// Said once.
		_, seen = run(t, host, sessionsMsg{List: c.list})
		if got := sessionsActToasts(seen); len(got) != 0 {
			t.Errorf("%s: the next poll said %q", c.name, got)
		}
		s.act.started = nil
	}
}

func TestSessionsActUpdateDoesNoIO(t *testing.T) {
	f := &fakeSessions{
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil },
		ResumeFn:        func(context.Context, string, int, int) (client.Session, error) { return sessionsActLive(), nil },
		StopFn:          func(context.Context, string) error { return nil },
		ForgetFn:        func(context.Context, string) error { return nil },
		AttachFn:        func(string, bool) (Attachment, error) { return &fakeAttachment{}, nil },
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-new", State: "live"}, true, nil
		},
	}
	e := newP4Env(t, Options{Sessions: f}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	s := host.tab()
	var cmds []tea.Cmd
	update := func(msg tea.Msg) {
		_, cmd := host.Update(msg)
		cmds = append(cmds, cmd)
	}
	update(sessionsMsg{List: sessionsFixture()})
	update(conversationsMsg{List: sessionsConvs()})
	for _, row := range []string{"refactor", "fix-tests", "docs pass", "notes", "audit"} {
		for _, k := range []string{"enter", "w", "r", "s", "x", "c"} {
			sessionsSelect(t, s, row)
			update(press(k)[0])
			s.act.attached = ""
		}
	}
	for _, o := range host.opened {
		_, cmd := o.Update(press("y")[0])
		cmds = append(cmds, cmd)
	}
	for _, msg := range []tea.Msg{attachedMsg{ID: "t-refactor", Said: "x"}, sessionsActAnswer{key: "s:t-fix", poll: true},
		sessionChangedMsg{Session: sessionsActLive(), Attach: true}, sessionsMsg{List: sessionsFixture()}} {
		update(msg)
	}
	if got := f.calls(); len(got) != 0 {
		t.Errorf("the backend was called while Update ran: %q", got)
	}
	run(t, host, tea.BatchMsg(cmds))
	got := f.calls()
	for _, want := range []string{"Resume(t-fix,80x24)", "Stop(t-refactor)", "Forget(t-fix)", "Attach(t-refactor)"} {
		if !slices.Contains(got, want) {
			t.Errorf("the commands did not call %s: %q", want, got)
		}
	}
}

// sessionsActDrain leaves the tab, which closes its preview, and waits for
// every command still running, a preview's stream among them, to return.
func sessionsActDrain(t *testing.T, host *sessionsHost) {
	t.Helper()
	host.tab().Leave(context.Background())
	for len(harnessDriverOf(t).leftover()) > 0 {
		await(t, host)
	}
}

func TestResumeThenAttachOpensNoPreview(t *testing.T) {
	ticks := &fakeTicks{clock: p4FakesNow}
	var mu sync.Mutex
	var watched []string
	var resumed bool
	host, _ := sessionsActOn(t, "control", Options{Tick: ticks.tick}, func(f *fakeSessions) {
		sessionsActAttaches("left")(f)
		f.ResumeFn = func(context.Context, string, int, int) (client.Session, error) {
			mu.Lock()
			resumed = true
			mu.Unlock()
			return sessionsActLive(), nil
		}
		f.SessionsFn = func(context.Context) ([]client.Session, error) {
			list := sessionsFixture()
			mu.Lock()
			defer mu.Unlock()
			if resumed {
				list[2] = sessionsActLive()
			}
			return list, nil
		}
		f.WatchFn = func(_ context.Context, id string) (termStream, error) {
			mu.Lock()
			watched = append(watched, id)
			mu.Unlock()
			return &fakeStream{T: t, Hi: client.Hello{ID: id, Cols: 120, Rows: 40}}, nil
		}
	})
	watches := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(watched)
	}
	s := host.tab()
	// A live row rests first, which shows whether the preview opens
	// streams at all.
	sessionsSelect(t, s, "refactor")
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	opens := len(watches()) > 0
	// r resumes fix-tests and attaches at once (R15). While the attach
	// holds the terminal, no preview of it may open (M19), however long
	// the rest takes, though the session is live and selected.
	sessionsSelect(t, s, "fix-tests")
	_, seen := run(t, host, press("r")...)
	hand := sessionsActHand(t, seen)
	if s.following != "t-fix" {
		t.Errorf("while attached the tab follows %q, not t-fix", s.following)
	}
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	during := watches()
	run(t, host, hand.Done(nil))
	run(t, host, ticks.advance(1500*time.Millisecond)...)
	after := watches()
	sessionsActDrain(t, host)
	if !opens {
		t.Skip("the preview is Task 11's stub: it opens no stream, so a preview opened while attached is not seen until Task 11 is merged")
	}
	if slices.Contains(during, "t-fix") {
		t.Errorf("a preview of t-fix opened while attached to it: %q", during)
	}
	if !slices.Contains(after, "t-fix") {
		t.Errorf("no preview of t-fix opened once the attach ended: %q", after)
	}
}

func TestTheSessionThisTUIRunsInIsNeverAttached(t *testing.T) {
	for _, role := range []string{"control", "watch"} {
		host, f := sessionsActOn(t, role, Options{}, func(f *fakeSessions) {
			sessionsActAttaches("")(f)
			f.Def = Defaults{Inside: "t-refactor"}
		})
		sessionsSelect(t, host.tab(), "refactor")
		for _, k := range []string{"enter", "w"} {
			_, seen := run(t, host, press(k)...)
			want := []string{"you are inside refactor; attaching to it would feed it its own output"}
			if got := sessionsActToasts(seen); !slices.Equal(got, want) {
				t.Errorf("%s: %s on the session it runs in said %q", role, k, got)
			}
		}
		// A change's answer naming it does not attach either.
		run(t, host, sessionChangedMsg{Session: sessionsFixture()[0], Attach: true})
		for _, c := range f.calls() {
			if strings.HasPrefix(c, "Attach(") {
				t.Errorf("%s: the session the TUI runs in was attached to: %s", role, c)
			}
		}
		if host.tab().act.attached != "" {
			t.Errorf("%s: the tab thinks %q is attached", role, host.tab().act.attached)
		}
		// Another session still attaches.
		sessionsSelect(t, host.tab(), "audit")
		run(t, host, press("w")...)
		if !slices.Contains(f.calls(), "Attach(t-audit,watch)") {
			t.Errorf("%s: another session was not attached: %q", role, f.calls())
		}
	}
}

func TestOneAttachAtATime(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, sessionsActAttaches(""))
	sessionsSelect(t, host.tab(), "refactor")
	run(t, host, press("enter")...)
	run(t, host, press("enter")...)
	sessionsSelect(t, host.tab(), "audit")
	run(t, host, press("w")...)
	n := 0
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "Attach(") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("three attaches asked while one was under way made %d: %q", n, f.calls())
	}
	// An end for another session is not this attach's: it stays under way.
	_, seen := run(t, host, attachedMsg{ID: "t-audit", Said: "left audit"})
	if got := sessionsActToasts(seen); len(got) != 0 || host.tab().act.attached != "t-refactor" {
		t.Errorf("a stale end said %q, attached %q", got, host.tab().act.attached)
	}
	run(t, host, attachedMsg{ID: "t-refactor"})
	run(t, host, press("w")...)
	if !slices.Contains(f.calls(), "Attach(t-audit,watch)") {
		t.Errorf("after the attach ended, w did not attach: %q", f.calls())
	}
}

func TestTheAttachSaysHowItsRunEnded(t *testing.T) {
	failed := errors.New("the link was lost")
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		f.AttachFn = func(string, bool) (Attachment, error) {
			return &fakeAttachment{RunFn: func() error { return failed }, Line: "the link was lost"}, nil
		}
	})
	sessionsSelect(t, host.tab(), "refactor")
	_, seen := run(t, host, press("enter")...)
	x := sessionsActHand(t, seen).Cmd.(Attached)
	if err := x.Run(); !errors.Is(err, failed) {
		t.Fatalf("Run returned %v", err)
	}
	if end := x.Ended(); !errors.Is(end.Err, failed) || end.Session != "refactor" {
		t.Errorf("Ended is %+v", end)
	}
}

func TestEndedAtOnceGoesByTheServersClock(t *testing.T) {
	// The server's clock is an hour behind this TUI's: the session started
	// and ended by it, 3 s apart, is said.
	behind := sessionsActLive()
	behind.Started = p4FakesNow.Add(-time.Hour)
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		sessionsActAttaches("")(f)
		f.ResumeFn = func(context.Context, string, int, int) (client.Session, error) { return behind, nil }
	})
	sessionsSelect(t, host.tab(), "fix-tests")
	run(t, host, press("r")...)
	run(t, host, attachedMsg{ID: "t-fix"})
	list := sessionsFixture()
	list[2] = behind
	list[2].State, list[2].Ended, list[2].Exit = "ended", sessionsTime(behind.Started.Add(3*time.Second)), sessionsInt(1)
	_, seen := run(t, host, sessionsMsg{List: list})
	want := []string{"fix-tests ended right after it started (exit 1); its conversation may not be in this account's home"}
	if got := sessionsActToasts(seen); !slices.Equal(got, want) {
		t.Errorf("by the server's clock it said %q", got)
	}
}

func TestADaemonStartedForAFailedResumeIsSaid(t *testing.T) {
	host, _ := sessionsActOn(t, "control", Options{}, func(f *fakeSessions) {
		f.Def = Defaults{Store: "/home/me/.rota"}
		f.CreateFn = func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{}, true, errors.New("the daemon could not be reached")
		}
	})
	sessionsSelect(t, host.tab(), "docs pass")
	_, seen := run(t, host, press("r")...)
	want := []string{
		"resuming docs pass…",
		"docs pass was not resumed: the daemon could not be reached",
		"started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)",
	}
	if got := sessionsActToasts(seen); !slices.Equal(got, want) {
		t.Errorf("a create that started the daemon and failed said\n%q\nnot\n%q", got, want)
	}
}

func TestAConversationBeforeTheAccountsAreReadWaits(t *testing.T) {
	host, f := sessionsActOn(t, "control", Options{}, nil)
	host.e.list = Listing{}
	sessionsSelect(t, host.tab(), "notes")
	_, seen := run(t, host, press("r")...)
	want := []string{"the accounts are not read yet; r resumes notes once they are"}
	if got := sessionsActToasts(seen); !slices.Equal(got, want) {
		t.Errorf("r before the listing said %q", got)
	}
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "Create(") {
			t.Errorf("r before the listing created %s", c)
		}
	}
}
