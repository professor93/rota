package tui

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// moveAccount is a metered claude account with its 5h and 7d readings,
// read just now, against a threshold of 80.
func moveAccount(id, order int, email string, h5, d7 float64) wire.Account {
	return wire.Account{ID: id, Provider: "claude", Email: email, Status: rota.StatusOK, Order: order, Credential: "oauth",
		Metered: true, Threshold: 80, Percent: max(h5, d7), CheckedAt: p4FakesNow.Format(time.RFC3339),
		Windows: []wire.Window{
			{Name: "5h", Percent: h5, ResetsAt: p4FakesNow.Add(2 * time.Hour).Format(time.RFC3339)},
			{Name: "7d", Percent: d7, ResetsAt: p4FakesNow.Add(72 * time.Hour).Format(time.RFC3339)},
		}}
}

// moveListing is the accounts: 12 (refactor's, its 5h at h12), 13 and 14
// claude, 14 dead, and 3 codex.
func moveListing(h12 float64) Listing {
	dead := moveAccount(14, 4, "old@example.com", 30, 10)
	dead.Status = rota.StatusReauth
	return Listing{Accounts: []wire.Account{
		moveAccount(12, 1, "work@example.com", h12, 20),
		{ID: 3, Provider: "codex", Email: "cdx@example.com", Status: rota.StatusOK, Order: 2},
		moveAccount(13, 3, "home@example.com", 40, 12),
		dead,
	}}
}

// moveHost is the Sessions tab under the shell's stack of overlays, as the
// shell keeps them: a key goes to the top overlay, else to the tab; any
// other message to the tab and every overlay; what a view opens is put on
// top and started (Init); a closed overlay is dropped. Every toast is kept.
type moveHost struct {
	e      *env
	t      tab
	stack  []overlay
	toasts []string
}

func (h *moveHost) Init() tea.Cmd { return nil }

func (h *moveHost) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case openMsg:
		cmds = append(cmds, h.push(msg.O))
	case tea.KeyPressMsg:
		if n := len(h.stack); n > 0 {
			o, cmd := h.stack[n-1].Update(msg)
			h.stack[n-1] = o
			cmds = append(cmds, cmd)
			break
		}
		t, cmd := h.t.Update(msg)
		h.t = t
		cmds = append(cmds, cmd)
	default:
		if m, ok := msg.(toastMsg); ok {
			h.toasts = append(h.toasts, m.Text)
		}
		if m, ok := msg.(listingMsg); ok && m.Err == nil {
			h.e.list = m.Listing
		}
		t, cmd := h.t.Update(msg)
		h.t = t
		cmds = append(cmds, cmd)
		for i, o := range h.stack {
			no, cmd := o.Update(msg)
			h.stack[i] = no
			cmds = append(cmds, cmd)
		}
	}
	for _, o := range h.e.opening {
		cmds = append(cmds, h.push(o))
	}
	h.e.opening = nil
	h.stack = slices.DeleteFunc(h.stack, func(o overlay) bool { return o.Closed() })
	return h, tea.Batch(cmds...)
}

func (h *moveHost) push(o overlay) tea.Cmd {
	if o == nil || o.Closed() {
		return nil
	}
	h.stack = append(h.stack, o)
	if s, ok := o.(modelStarter); ok {
		return s.Init()
	}
	return nil
}

func (h *moveHost) View() tea.View {
	if n := len(h.stack); n > 0 {
		return tea.NewView(h.stack[n-1].View(h.e.width, h.e.height))
	}
	return tea.NewView(h.t.View(h.e.width, h.e.height))
}

func (h *moveHost) tab() *sessionsTab { return h.t.(*sessionsTab) }

// top is the move picker on top of the stack, or nil.
func (h *moveHost) top() *sessionsMove {
	if n := len(h.stack); n > 0 {
		o, _ := h.stack[n-1].(*sessionsMove)
		return o
	}
	return nil
}

// moveOn is the Sessions tab over f, with the fixture's sessions and
// conversations, under list, shown and polled once, for a control
// principal.
func moveOn(t *testing.T, f *fakeSessions, list Listing) *moveHost {
	t.Helper()
	if f.SessionsFn == nil {
		f.SessionsFn = func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil }
	}
	if f.ConversationsFn == nil {
		f.ConversationsFn = func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil }
	}
	e := newP4Env(t, Options{Sessions: f}, "control", list)
	h := &moveHost{e: e, t: newSessions(e)}
	run(t, h, shownMsg{Place: tabsSessions}, listingMsg{Listing: list})
	return h
}

// movePick selects the row named name and presses m.
func movePick(t *testing.T, h *moveHost, name string) *sessionsMove {
	t.Helper()
	sessionsSelect(t, h.tab(), name)
	run(t, h, press("m")...)
	o := h.top()
	if o == nil {
		t.Fatalf("m on %s opened no picker", name)
	}
	return o
}

// moveMoves are the backend's calls that change something.
func moveMoves(f *fakeSessions) []string {
	return slices.DeleteFunc(f.calls(), func(c string) bool { return c == "Sessions()" || c == "Conversations()" })
}

// moveChanged is every sessionChangedMsg among msgs.
func moveChanged(msgs []tea.Msg) []sessionChangedMsg {
	var out []sessionChangedMsg
	for _, m := range msgs {
		if c, ok := m.(sessionChangedMsg); ok {
			out = append(out, c)
		}
	}
	return out
}

// moveText is a view as plain text on one line, so a sentence wrapped
// over several is found whole.
func moveText(view string) string {
	return strings.Join(strings.Fields(ansi.Strip(view)), " ")
}

func TestThePickerOffersOnlyAccountsOfTheSameKind(t *testing.T) {
	f := &fakeSessions{}
	h := moveOn(t, f, moveListing(40))
	o := movePick(t, h, "refactor")
	view := ansi.Strip(o.View(80, 24))
	for _, want := range []string{"Move refactor to another account", "#13 home@example.com", "#14 old@example.com", "needs a login"} {
		if !strings.Contains(view, want) {
			t.Errorf("the picker does not say %q:\n%s", want, view)
		}
	}
	for _, not := range []string{"#12", "#3 ", "cdx@"} {
		if strings.Contains(view, not) {
			t.Errorf("the picker offers %q, its own account or another kind's:\n%s", not, view)
		}
	}
	for _, w := range []int{60, 70, 100, 120} {
		if view := ansi.Strip(o.View(w, 24)); !strings.Contains(view, "needs a login") || !strings.Contains(view, "#13 home@") {
			t.Errorf("at %d columns the picker cuts a state or an account:\n%s", w, view)
		}
	}
	// The dead account cannot be chosen: down stays on 13, and enter
	// moves there.
	if o.sel != 13 {
		t.Errorf("the choice is #%d, want #13", o.sel)
	}
	run(t, h, press("down", "down")...)
	if o.sel != 13 {
		t.Errorf("down chose #%d, an account that needs a login", o.sel)
	}

	// Drawn in colour, the dead account's state is Faint.
	h.e.th = NewTheme(colorprofile.TrueColor, true)
	if faint := h.e.th.Faint.Render("needs a login"); !strings.Contains(o.View(80, 24), faint) {
		t.Errorf("the dead account's state is not Faint")
	}
	h.e.th = NewTheme(colorprofile.Ascii, true)

	// A row that is not claude's says so instead of opening.
	run(t, h, press("esc")...)
	sessionsSelect(t, h.tab(), "audit")
	audit, _ := h.tab().current()
	run(t, h, openMsg{O: newMovePicker(h.e, audit)})
	if len(h.stack) != 0 {
		t.Errorf("a codex session's picker opened")
	}
	if !slices.Contains(h.toasts, "only Claude Code sessions move in this version") {
		t.Errorf("the toasts %q do not say only Claude Code sessions move", h.toasts)
	}

	// A shared conversation has no account of its own: every claude one
	// is offered.
	notes := movePick(t, h, "notes")
	view = ansi.Strip(notes.View(80, 24))
	for _, want := range []string{"#12 work@", "#13 home@", "#14 old@"} {
		if !strings.Contains(view, want) {
			t.Errorf("the shared conversation's picker does not offer %q:\n%s", want, view)
		}
	}
	if got := moveMoves(f); len(got) != 0 {
		t.Errorf("opening pickers called %q", got)
	}
}

func TestAMoveThatCostsSomethingAsksWithTheServersWords(t *testing.T) {
	const says = "refactor is running: what it is doing now is lost, and #13 home@example.com may be in another organization"
	moved := sessionsFixture()[0]
	moved.Account, moved.AccountLabel = 13, "home@example.com"
	newFake := func() *fakeSessions {
		return &fakeSessions{MoveFn: func(_ context.Context, id string, account int, confirm bool, _, _ int) (client.Session, error) {
			if !confirm {
				return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: says}
			}
			return moved, nil
		}}
	}

	t.Run("yes", func(t *testing.T) {
		f := newFake()
		h := moveOn(t, f, moveListing(40))
		following := h.tab().following
		o := movePick(t, h, "refactor")
		run(t, h, press("enter")...)
		ask, ok := o.ask.(*editAsk)
		if !ok || h.top() != o {
			t.Fatalf("the refusal asked nothing: %T", o.ask)
		}
		if ask.title != "Move refactor?" || ask.body != says {
			t.Errorf("the confirm asks %q, %q; want %q and the server's words %q", ask.title, ask.body, "Move refactor?", says)
		}
		if view := moveText(o.View(80, 24)); !strings.Contains(view, says) {
			t.Errorf("the confirm does not show the server's words:\n%s", view)
		}
		_, msgs := run(t, h, press("y")...)
		want := []string{"Move(t-refactor,13,80x24)", "Move(t-refactor,13,confirm,80x24)"}
		if got := moveMoves(f); !slices.Equal(got, want) {
			t.Errorf("the calls are %q, want %q", got, want)
		}
		if len(h.stack) != 0 {
			t.Errorf("the picker is still open after the move")
		}
		if !slices.Contains(h.toasts, "moved refactor to #13 home@example.com") {
			t.Errorf("the toasts %q do not say the move", h.toasts)
		}
		changed := moveChanged(msgs)
		if len(changed) != 1 || changed[0].Attach || changed[0].Session.Account != 13 {
			t.Errorf("the move said %+v, want one change on #13 that does not attach", changed)
		}
		// The preview follows the same session: its stream stays.
		if h.tab().following != following || following != "t-refactor" {
			t.Errorf("the preview follows %q, then %q; want t-refactor throughout", following, h.tab().following)
		}
	})

	t.Run("no", func(t *testing.T) {
		f := newFake()
		h := moveOn(t, f, moveListing(40))
		movePick(t, h, "refactor")
		run(t, h, press("enter")...)
		run(t, h, press("n")...)
		if got := moveMoves(f); !slices.Equal(got, []string{"Move(t-refactor,13,80x24)"}) {
			t.Errorf("n sent %q", got)
		}
		if len(h.stack) != 0 {
			t.Errorf("n left the picker open")
		}
	})
}

func TestAMoveThatCostsNothingGoesAtOnce(t *testing.T) {
	moved := sessionsFixture()[2]
	moved.Account, moved.AccountLabel = 13, "home@example.com"
	f := &fakeSessions{MoveFn: func(context.Context, string, int, bool, int, int) (client.Session, error) { return moved, nil }}
	h := moveOn(t, f, moveListing(40))
	movePick(t, h, "fix-tests")
	if keys := bindingKeys(h.top().Keys()); !slices.Contains(keys, "enter") || !slices.Contains(keys, "esc") {
		t.Errorf("the picker's keys are %q", keys)
	}
	_, msgs := run(t, h, press("enter")...)
	if got := moveMoves(f); !slices.Equal(got, []string{"Move(t-fix,13,80x24)"}) {
		t.Errorf("the calls are %q, want one Move without a confirm", got)
	}
	if len(h.stack) != 0 {
		t.Errorf("the picker is still open")
	}
	if !slices.Contains(h.toasts, "moved fix-tests to #13 home@example.com") {
		t.Errorf("the toasts %q do not say the move", h.toasts)
	}
	if c := moveChanged(msgs); len(c) != 1 || c[0].Attach || c[0].Session.ID != "t-fix" {
		t.Errorf("the move said %+v", c)
	}
	if s := h.tab(); s.sel != "s:t-fix" {
		t.Errorf("the selection is %q, want the moved session", s.sel)
	}

	// A refusal that is not a confirm is said, and nothing is asked.
	f.MoveFn = func(context.Context, string, int, bool, int, int) (client.Session, error) {
		return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "moving", Message: "session fix-tests is moving"}
	}
	movePick(t, h, "fix-tests")
	run(t, h, press("enter")...)
	if len(h.stack) != 0 {
		t.Errorf("a refusal left the picker open")
	}
	if !slices.Contains(h.toasts, "fix-tests was not moved: session fix-tests is moving") {
		t.Errorf("the toasts %q do not say the refusal", h.toasts)
	}
}

func TestAConversationMoveSaysTheThinkingCostItself(t *testing.T) {
	made := client.Session{ID: "t-docs", Name: "docs pass", Provider: "claude", Account: 12, Kind: "account",
		Started: p4FakesNow, Conversation: "d0c5a55e-1111-4222-8333-444455556666"}
	f := &fakeSessions{CreateFn: func(context.Context, NewSession) (client.Session, bool, error) { return made, true, nil },
		Def: Defaults{Store: "/home/me/.rota"}}
	h := moveOn(t, f, moveListing(40))
	o := movePick(t, h, "docs pass")
	want := "rota cannot tell whether #12 is in the same organization: " + holdwire.MoveThinking
	if view := moveText(o.View(80, 24)); !strings.Contains(view, want) {
		t.Errorf("the picker does not say %q:\n%s", want, view)
	}
	run(t, h, press("down")...)
	if view := moveText(o.View(80, 24)); o.sel != 12 || !strings.Contains(view, "#12 is in") {
		t.Errorf("down left the dead #14 chosen or the note on another: #%d\n%s", o.sel, view)
	}
	_, msgs := run(t, h, press("enter")...)
	if got := moveMoves(f); !slices.Equal(got, []string{"Create(#12,80x24,cwd=/home/me/docs,resume=d0c5a55e-1111-4222-8333-444455556666)"}) {
		t.Errorf("the calls are %q, want one Create resuming it on #12", got)
	}
	if c := moveChanged(msgs); len(c) != 1 || !c[0].Attach || c[0].Session.ID != "t-docs" {
		t.Errorf("the move said %+v, want a change that attaches", c)
	}
	for _, say := range []string{"moved docs pass to #12 work@example.com",
		"started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)"} {
		if !slices.Contains(h.toasts, say) {
			t.Errorf("the toasts %q do not say %q", h.toasts, say)
		}
	}

	// A session's picker says no cost of its own: the server's confirm
	// does.
	o = movePick(t, h, "refactor")
	if view := moveText(o.View(80, 24)); strings.Contains(view, "organization") {
		t.Errorf("a session's picker says the cost itself:\n%s", view)
	}
}

func TestThePickerSaysWhenItsSessionIsGone(t *testing.T) {
	without := func(id string) []client.Session {
		return slices.DeleteFunc(sessionsFixture(), func(s client.Session) bool { return s.ID == id })
	}
	const gone = "session refactor is gone (forgotten, or moved elsewhere)"
	confirm := func(context.Context, string, int, bool, int, int) (client.Session, error) {
		return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "it is running"}
	}
	for _, c := range []struct {
		name string
		ask  bool
		poll sessionsMsg
	}{
		{"picker", false, sessionsMsg{List: without("t-refactor")}},
		{"confirm", true, sessionsMsg{List: without("t-refactor")}},
		{"no daemon", true, sessionsMsg{Err: client.ErrNoDaemon}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeSessions{MoveFn: confirm}
			h := moveOn(t, f, moveListing(40))
			o := movePick(t, h, "refactor")
			if c.ask {
				run(t, h, press("enter")...)
				if o.ask == nil {
					t.Fatal("no confirm was asked")
				}
			}
			// A poll that fails otherwise, or lists it, changes nothing.
			run(t, h, sessionsMsg{Err: errors.New("slow")}, sessionsMsg{List: sessionsFixture()})
			if o.gone {
				t.Fatal("the session is gone while it is listed")
			}
			run(t, h, c.poll)
			if view := moveText(o.View(80, 24)); !strings.Contains(view, gone) {
				t.Errorf("the overlay does not say %q:\n%s", gone, view)
			}
			if keys := bindingKeys(o.Keys()); !slices.Equal(keys, []string{"enter", "esc"}) {
				t.Errorf("the keys are %q, want only enter and esc to close", keys)
			}
			run(t, h, press("y", "down")...)
			run(t, h, press("enter")...)
			if len(h.stack) != 0 {
				t.Errorf("enter did not close it")
			}
			want := []string(nil)
			if c.ask {
				want = []string{"Move(t-refactor,13,80x24)"}
			}
			if got := moveMoves(f); !slices.Equal(got, want) {
				t.Errorf("the calls are %q, want %q", got, want)
			}
		})
	}
}

func TestAnAccountOverItsLimitOffersMOnce(t *testing.T) {
	f := &fakeSessions{}
	h := moveOn(t, f, moveListing(70))
	const offer = "#12 work@example.com is over its 80%: m moves refactor to another account"
	var counts []int
	var marks []bool
	for _, pct := range []float64{85, 90, 70, 85} {
		run(t, h, listingMsg{Listing: moveListing(pct)})
		n := 0
		for _, s := range h.toasts {
			if s == offer {
				n++
			}
		}
		counts = append(counts, n)
		marks = append(marks, h.tab().over[12])
	}
	if want := []int{1, 1, 1, 2}; !slices.Equal(counts, want) {
		t.Errorf("after each listing the offers number %v, want %v (toasts %q)", counts, want, h.toasts)
	}
	if want := []bool{true, true, false, true}; !slices.Equal(marks, want) {
		t.Errorf("after each listing #12 is marked %v, want %v", marks, want)
	}
	// No other account was offered: 13 never crossed, and nothing runs on
	// 3, a codex account the offer leaves alone.
	for _, s := range h.toasts {
		if strings.Contains(s, "is over its") && s != offer {
			t.Errorf("another offer: %q", s)
		}
	}
	if got := moveMoves(f); len(got) != 0 {
		t.Errorf("the offers called %q", got)
	}
}

func TestTheMovePickerAt80x24(t *testing.T) {
	h := moveOn(t, &fakeSessions{}, moveListing(40))
	var screens []string
	for _, name := range []string{"refactor", "docs pass"} {
		o := movePick(t, h, name)
		view := o.View(80, 24)
		lines := strings.Split(view, "\n")
		if len(lines) > 24 {
			t.Errorf("%s's picker has %d lines in 24", name, len(lines))
		}
		for _, l := range lines {
			if n := textWidth(ansi.Strip(l)); n > 80 {
				t.Errorf("%q is %d columns in 80", ansi.Strip(l), n)
			}
		}
		screens = append(screens, sessionsPlain(view))
		for rows := 1; rows <= 24; rows++ {
			if n := strings.Count(o.View(80, rows), "\n") + 1; n > rows {
				t.Errorf("%s's picker has %d lines in %d rows", name, n, rows)
			}
		}
		run(t, h, press("esc")...)
	}
	golden(t, "move-80x24", strings.Join(screens, "----\n"))
}

func TestMoveUpdateDoesNoIO(t *testing.T) {
	moved := sessionsFixture()[0]
	f := &fakeSessions{
		MoveFn: func(_ context.Context, _ string, _ int, confirm bool, _, _ int) (client.Session, error) {
			if !confirm {
				return client.Session{}, &client.Refusal{Status: http.StatusConflict, Reason: "confirm", Message: "sure?"}
			}
			return moved, nil
		},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) { return moved, false, nil },
	}
	e := newP4Env(t, Options{Sessions: f}, "control", moveListing(40))
	fix, convs := sessionsFixture(), sessionsConvs()
	session := newMovePicker(e, sessRow{S: &fix[0]})
	conv := newMovePicker(e, sessRow{C: &convs[1]})
	s := newSessions(e).(*sessionsTab)
	var cmds []tea.Cmd
	feed := func(o overlay, msgs ...tea.Msg) {
		for _, msg := range msgs {
			var cmd tea.Cmd
			o, cmd = o.Update(msg)
			cmds = append(cmds, cmd)
			o.View(80, 24)
			o.View(60, 14)
			o.Keys()
		}
	}
	keys := func(names ...string) []tea.Msg {
		var out []tea.Msg
		for _, n := range names {
			out = append(out, press(n)[0])
		}
		return out
	}
	feed(session, slices.Concat([]tea.Msg{size(80, 24), sessionsMsg{List: fix}, listingMsg{Listing: moveListing(90)},
		conversationsMsg{List: convs}}, keys("up", "down", "k", "j", "enter"))...)
	feed(session, sessionsMoveMsg{o: session.(*sessionsMove), ask: &client.Refusal{Reason: "confirm", Message: "sure?"}})
	feed(session, keys("x", "y")...)
	feed(conv, keys("down", "up", "enter", "esc")...)
	cmds = append(cmds, s.offerMoves(moveListing(40), moveListing(90)))
	if got := f.calls(); len(got) != 0 {
		t.Errorf("the backend was called while Update ran: %q", got)
	}
	run(t, &moveHost{e: e, t: s}, tea.BatchMsg(cmds))
	want := []string{"Move(t-refactor,13,80x24)", "Move(t-refactor,13,confirm,80x24)",
		"Create(#12,80x24,cwd=/home/me/docs,resume=d0c5a55e-1111-4222-8333-444455556666)"}
	for _, w := range want {
		if !slices.Contains(f.calls(), w) {
			t.Errorf("the commands made no %s: %q", w, f.calls())
		}
	}
}

// bindingKeys are the keys of each binding, in order.
func bindingKeys(bs []key.Binding) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Keys()...)
	}
	return out
}
