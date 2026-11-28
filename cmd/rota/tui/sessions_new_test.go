package tui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// sessionsNewListing is the Sessions tests' accounts, 12 claude with its
// own folder, 3 codex and 13 claude, the rotation spending 12 next.
func sessionsNewListing() Listing {
	l := sessionsListing()
	l.Accounts[0].Cwd = "/home/me/api"
	l.Default = 12
	return l
}

// sessionsNewHost holds n's form alone, as the shell would: a resize and a
// listing reach env before the form hears them.
type sessionsNewHost struct {
	e *env
	o overlay
}

func (h *sessionsNewHost) Init() tea.Cmd { return nil }

func (h *sessionsNewHost) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		h.e.width, h.e.height = msg.Width, msg.Height
	case listingMsg:
		if msg.Err == nil {
			h.e.list = msg.Listing
		}
	}
	var cmd tea.Cmd
	h.o, cmd = h.o.Update(msg)
	return h, cmd
}

func (h *sessionsNewHost) View() tea.View { return tea.NewView(h.o.View(h.e.width, h.e.height)) }

func (h *sessionsNewHost) form() *sessionsNewForm { return h.o.(*sessionsNewForm) }

// plain is the form at 200×60, where no line wraps, as text.
func (h *sessionsNewHost) plain() string { return ansi.Strip(h.o.View(200, 60)) }

// sessionsNewOpen is n's form over f, for a control principal, with list
// as the listing and live as the sessions the tab lists.
func sessionsNewOpen(t *testing.T, f *fakeSessions, list Listing, live []client.Session) *sessionsNewHost {
	t.Helper()
	e := newP4Env(t, Options{Sessions: f}, "control", list)
	o := newSessionForm(e, live)
	if o.Closed() {
		t.Fatal("n's form is closed as it opens")
	}
	return &sessionsNewHost{e: e, o: o}
}

// sessionsNewTo moves focus with tab to field fd.
func sessionsNewTo(t *testing.T, h *sessionsNewHost, fd sessionsNewField) {
	t.Helper()
	for range sessionsNewFields {
		if h.form().at == fd {
			return
		}
		run(t, h, press("tab")...)
	}
	t.Fatalf("tab never reaches field %d (at %d)", fd, h.form().at)
}

// sessionsNewLine is the first line of the form at 200 columns holding s.
func sessionsNewLine(h *sessionsNewHost, s string) string {
	for _, l := range strings.Split(h.o.View(200, 60), "\n") {
		if strings.Contains(ansi.Strip(l), s) {
			return l
		}
	}
	return ""
}

// sessionsNewStartLine is Start's line of the form at 200 columns.
func sessionsNewStartLine(h *sessionsNewHost) string {
	for _, l := range strings.Split(h.o.View(200, 60), "\n") {
		if strings.HasPrefix(strings.TrimLeft(ansi.Strip(l), " >"), "start ") {
			return l
		}
	}
	return ""
}

func sessionsNewCreated(f *fakeSessions) []NewSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Created)
}

func TestNewSendsWhatWasChosen(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me", Host: "devbox", RemoteControl: true},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-api", Name: "api", Provider: "claude", Account: 12}, false, nil
		}}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	if got := h.form().folder.Value(); got != "/home/me/api" {
		t.Errorf("for the rotation's choice the folder reads %q, not the folder of #12, which it spends next", got)
	}
	run(t, h, press("right")...)
	sessionsNewTo(t, h, sessionsNewName)
	run(t, h, press("a", "p", "i", "tab", "space", "tab", "space", "tab")...)
	if h.form().at != sessionsNewStart {
		t.Fatalf("focus is on field %d, not Start", h.form().at)
	}
	_, seen := run(t, h, press("enter")...)
	want := []NewSession{{Account: 12, Cwd: "/home/me/api", Label: "api", Worktree: true, RemoteControl: true, Cols: 80, Rows: 24}}
	if got := sessionsNewCreated(f); !slices.Equal(got, want) {
		t.Errorf("created %+v, want %+v", got, want)
	}
	var changed []sessionChangedMsg
	for _, m := range seen {
		if c, ok := m.(sessionChangedMsg); ok {
			changed = append(changed, c)
		}
	}
	if len(changed) != 1 || changed[0].Session.ID != "t-api" || !changed[0].Attach || changed[0].Said != "" {
		t.Errorf("the answer is %+v, want one sessionChangedMsg attaching to t-api", changed)
	}
	if !h.o.Closed() {
		t.Error("the form is still open after the session started")
	}
}

// The folder follows the account chosen until something else is typed
// there, and a daemon started for the session is said.
func TestTheFolderFollowsTheChoiceUntilTyped(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me", Store: "/home/me/.rota"},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-1"}, true, nil
		}}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("right", "right")...)
	if got := h.form().folder.Value(); got != "/home/me" {
		t.Errorf("#3 has no folder of its own, so the folder should be the daemon's default, not %q", got)
	}
	run(t, h, press("left")...)
	if got := h.form().folder.Value(); got != "/home/me/api" {
		t.Errorf("back on #12 the folder reads %q", got)
	}
	run(t, h, press("tab", "/", "x", "shift+tab", "right")...)
	if got := h.form().folder.Value(); got != "/home/me/api/x" {
		t.Errorf("a folder typed over was replaced by the choice's: %q", got)
	}
	sessionsNewTo(t, h, sessionsNewStart)
	_, seen := run(t, h, press("enter")...)
	var said string
	for _, m := range seen {
		if c, ok := m.(sessionChangedMsg); ok {
			said = c.Said
		}
	}
	if said != "started the rota daemon for /home/me/.rota (control socket only; rota serve stop ends it)" {
		t.Errorf("the started daemon is said as %q", said)
	}
}

func TestTheWorktreeIsClaudesByID(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-1"}, false, nil
		}}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	// The rotation's choice: the worktree is not offered, and tab passes it.
	if !strings.Contains(ansi.Strip(sessionsNewLine(h, "worktree")), sessionsNewNoWorktree) {
		t.Errorf("for auto the worktree does not say why it is not offered:\n%s", h.plain())
	}
	run(t, h, press("tab", "tab", "tab")...)
	if h.form().at != sessionsNewStart {
		t.Errorf("tab stopped on field %d, not passing the worktree to Start", h.form().at)
	}
	// #12, a claude account chosen by id: offered, with its note.
	run(t, h, press("shift+tab", "shift+tab", "shift+tab", "right")...)
	if h.form().account != 12 {
		t.Fatalf("→ chose %d", h.form().account)
	}
	sessionsNewTo(t, h, sessionsNewWorktree)
	run(t, h, press("space")...)
	if p := h.plain(); !strings.Contains(p, "[x] on") || !strings.Contains(p, sessionsNewWorktreeNote) || strings.Contains(p, sessionsNewNoWorktree) {
		t.Errorf("on #12 the worktree is not offered, switched on, with its note:\n%s", p)
	}
	// #3, codex: not offered, and not sent though its switch was set.
	for h.form().at != sessionsNewAccount {
		run(t, h, press("shift+tab")...)
	}
	run(t, h, press("right")...)
	if h.form().account != 3 || !strings.Contains(h.plain(), sessionsNewNoWorktree) {
		t.Errorf("on #3 (codex) the worktree is offered:\n%s", h.plain())
	}
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, press("enter")...)
	if got := sessionsNewCreated(f); len(got) != 1 || got[0].Worktree || got[0].Account != 3 {
		t.Errorf("a codex session was sent with a worktree: %+v", got)
	}
}

func TestTheFormSaysWhoseEnvironment(t *testing.T) {
	for _, c := range []struct {
		def       Defaults
		want, not string
	}{
		{Defaults{Cwd: "/home/me", OwnEnv: true, Host: "devbox"}, "It starts with this terminal's environment.", "rota daemon"},
		{Defaults{Cwd: "/home/me", Host: "devbox"}, "It starts with the environment of the rota daemon on devbox, not your shell's.", "this terminal's"},
	} {
		h := sessionsNewOpen(t, &fakeSessions{Def: c.def}, sessionsNewListing(), nil)
		lines := strings.Split(h.plain(), "\n")
		at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "folder") })
		if at < 0 || at+1 >= len(lines) || strings.TrimSpace(lines[at+1]) != c.want || strings.Contains(h.plain(), c.not) {
			t.Errorf("with %+v, under the folder: want %q\n%s", c.def, c.want, h.plain())
		}
		// At 80 columns the line wraps, and says the same.
		if got := strings.Join(strings.Fields(ansi.Strip(h.o.View(80, 40))), " "); !strings.Contains(got, c.want) {
			t.Errorf("at 80 columns %q is not said:\n%s", c.want, h.o.View(80, 40))
		}
	}
}

func TestABusyAccountIsGreyedWithItsSession(t *testing.T) {
	list := sessionsNewListing()
	list.Accounts = append(list.Accounts, wire.Account{ID: 14, Provider: "claude", Email: "old@example.com", Status: rota.StatusReauth, Order: 4})
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-1"}, false, nil
		}}
	h := sessionsNewOpen(t, f, list, sessionsFixture())
	busy := sessionsNewLine(h, "#3 cdx@example.com · codex · busy: held by session audit")
	if busy == "" || !strings.Contains(busy, "\x1b[2m") {
		t.Errorf("#3 is not greyed as held by audit: %q\n%s", busy, h.plain())
	}
	if dead := sessionsNewLine(h, "#14 old@example.com · claude · dead"); dead == "" || !strings.Contains(dead, "\x1b[2m") {
		t.Errorf("#14 is not greyed as dead: %q", dead)
	}
	// No daemon runs no session: #3 is free until a poll lists audit again.
	run(t, h, sessionsMsg{Err: client.ErrNoDaemon})
	if l := ansi.Strip(sessionsNewLine(h, "#3 cdx@example.com")); strings.Contains(l, "busy") {
		t.Errorf("with no daemon #3 is still busy: %q", l)
	}
	run(t, h, sessionsMsg{List: sessionsFixture()})
	if l := ansi.Strip(sessionsNewLine(h, "#3 cdx@example.com")); !strings.Contains(l, "busy: held by session audit") {
		t.Errorf("audit listed again leaves #3 free: %q", l)
	}
	// A claude account shares: refactor runs on #12, which is no reason.
	if l := ansi.Strip(sessionsNewLine(h, "#12 work@example.com")); strings.Contains(l, "busy") || strings.Contains(l, "\x1b[2m") {
		t.Errorf("#12 is greyed: %q", l)
	}
	var picked []int
	for _, k := range []string{"right", "right", "right", "left", "left", "left"} {
		run(t, h, press(k)...)
		picked = append(picked, h.form().account)
	}
	if want := []int{12, 13, 13, 12, 0, 0}; !slices.Equal(picked, want) {
		t.Errorf("← and → chose %v, want %v: neither #3 nor #14 can be chosen", picked, want)
	}
	// Once audit has ended, #3 can be chosen.
	run(t, h, sessionsMsg{List: sessionsFixture()[2:]})
	if l := sessionsNewLine(h, "#3 cdx@example.com · codex"); strings.Contains(l, "busy") {
		t.Errorf("#3 is still busy after audit ended: %q", ansi.Strip(l))
	}
	run(t, h, press("right", "right")...)
	if h.form().account != 3 {
		t.Errorf("#3 cannot be chosen after audit ended (chose %d)", h.form().account)
	}
	// It becomes busy again under a chosen #3: start refuses beside Start
	// and sends nothing.
	run(t, h, sessionsMsg{List: sessionsFixture()})
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, press("enter")...)
	if len(f.calls()) != 0 {
		t.Errorf("a busy account was sent: %v", f.calls())
	}
	if l := ansi.Strip(sessionsNewStartLine(h)); !strings.Contains(l, "#3 cdx@example.com is busy: held by session audit; choose another account") {
		t.Errorf("beside Start: %q", l)
	}
}

func TestRemoteControlIsOfferedOnlyWhereItIsTaken(t *testing.T) {
	create := func(context.Context, NewSession) (client.Session, bool, error) {
		return client.Session{ID: "t-1"}, false, nil
	}
	// Not over the control socket: never shown, never reached, never sent.
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me"}, CreateFn: create}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("right")...)
	if strings.Contains(h.plain(), "remote control") {
		t.Errorf("Remote Control is offered where it is not taken:\n%s", h.plain())
	}
	for range sessionsNewFields * 2 {
		if run(t, h, press("tab")...); h.form().at == sessionsNewRemote {
			t.Fatal("tab reached Remote Control, which is not shown")
		}
	}
	// Where it is taken: for auto and a claude account, not for codex.
	f = &fakeSessions{Def: Defaults{Cwd: "/home/me", RemoteControl: true}, CreateFn: create}
	h = sessionsNewOpen(t, f, sessionsNewListing(), nil)
	for _, c := range []struct {
		key     string
		account int
		shown   bool
	}{{"", 0, true}, {"right", 12, true}, {"right", 3, false}, {"right", 13, true}} {
		if c.key != "" {
			run(t, h, press(c.key)...)
		}
		if h.form().account != c.account || strings.Contains(h.plain(), "remote control") != c.shown {
			t.Errorf("on %d (want %d) Remote Control is shown %v, want %v:\n%s", h.form().account, c.account, !c.shown, c.shown, h.plain())
		}
	}
	// Switched on for #13, then #3 chosen: it is not sent.
	sessionsNewTo(t, h, sessionsNewRemote)
	run(t, h, press("space")...)
	for h.form().at != sessionsNewAccount {
		run(t, h, press("shift+tab")...)
	}
	run(t, h, press("left")...)
	sessionsNewTo(t, h, sessionsNewStart)
	run(t, h, press("enter")...)
	if got := sessionsNewCreated(f); len(got) != 1 || got[0].Account != 3 || got[0].RemoteControl {
		t.Errorf("a codex session was sent with Remote Control: %+v", got)
	}
}

func TestARefusalKeepsTheForm(t *testing.T) {
	refusal := &client.Refusal{Status: http.StatusConflict, Reason: "busy", Message: "the folder \x1b[2J/nope is gone"}
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me", Store: "/s"},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{}, true, refusal
		}}
	h := sessionsNewOpen(t, f, sessionsNewListing(), nil)
	run(t, h, press("right", "tab", "ctrl+a", "ctrl+k", "/", "n", "o", "p", "e", "tab", "a", "p", "i", "tab", "space", "tab")...)
	_, seen := run(t, h, press("enter")...)
	if h.o.Closed() {
		t.Fatal("a refusal closed the form")
	}
	fm := h.form()
	if fm.account != 12 || fm.folder.Value() != "/nope" || fm.name.Value() != "api" || !fm.worktree || fm.at != sessionsNewStart {
		t.Errorf("a refusal lost a field: account %d folder %q name %q worktree %v at %d",
			fm.account, fm.folder.Value(), fm.name.Value(), fm.worktree, fm.at)
	}
	start := sessionsNewStartLine(h)
	if l := ansi.Strip(start); !strings.Contains(l, "start") || !strings.Contains(l, "the folder /nope is gone") || strings.Contains(start, "\x1b[2J") {
		t.Errorf("the refusal is not beside Start, cleaned: %q", start)
	}
	var toasts []string
	for _, m := range seen {
		switch m := m.(type) {
		case toastMsg:
			toasts = append(toasts, m.Text)
		case sessionChangedMsg:
			t.Errorf("a refusal answered %+v", m)
		}
	}
	if !slices.Contains(toasts, sessionsNewStarted("/s")) {
		t.Errorf("the daemon started for a refused session is not said: %q", toasts)
	}
	// Enter again asks again, with what the form still holds.
	run(t, h, press("enter")...)
	if got := sessionsNewCreated(f); len(got) != 2 || got[1] != got[0] {
		t.Errorf("the second ask differs from the first: %+v", got)
	}
	// A call that never answered is said there too.
	f.CreateFn = func(context.Context, NewSession) (client.Session, bool, error) { panic("cut") }
	run(t, h, press("enter")...)
	if l := ansi.Strip(sessionsNewStartLine(h)); h.o.Closed() || !strings.Contains(l, "the call failed: cut") {
		t.Errorf("a failed call: %q", l)
	}
}

// sessionsNewShell is the whole TUI with the Sessions tab alone, the
// listing and the fixture's sessions served, and n pressed.
func sessionsNewShell(t *testing.T, def Defaults) (*Model, *fakeSessions) {
	t.Helper()
	shellRegistry(t)
	register(tabsSessions, newSessions)
	f := &fakeSessions{Def: def,
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil }}
	b := &fakeBackend{AccountsFn: func(context.Context, Refresh) (Listing, error) { return sessionsNewListing(), nil }}
	m := shellModel(t, b, &fakeTicks{clock: p4FakesNow}, func(o *Options) { o.Sessions = f })
	shellStart(t, m)
	run(t, m, press("n")...)
	if len(m.stack) != 1 {
		t.Fatalf("n opened %d overlays:\n%s", len(m.stack), plain(m))
	}
	return m, f
}

func TestAResizeKeepsTheForm(t *testing.T) {
	m, _ := sessionsNewShell(t, Defaults{Cwd: "/home/me", Host: "devbox", RemoteControl: true})
	run(t, m, press("right", "tab", "tab", "a", "p", "i", "tab", "space", "tab", "space")...)
	before := plain(m)
	run(t, m, size(50, 10))
	if !strings.Contains(plain(m), "rota needs a terminal") {
		t.Errorf("at 50×10:\n%s", plain(m))
	}
	run(t, m, size(80, 24))
	f, ok := m.stack[len(m.stack)-1].(*sessionsNewForm)
	if !ok || f.account != 12 || f.name.Value() != "api" || f.folder.Value() != "/home/me/api" || !f.worktree || !f.remote || f.at != sessionsNewRemote {
		t.Fatalf("the form after 50×10: %+v", f)
	}
	if after := plain(m); after != before {
		t.Errorf("the screen differs after 50×10\n--- before\n%s\n--- after\n%s", before, after)
	}
}

func TestTheFormAt80x24(t *testing.T) {
	m, _ := sessionsNewShell(t, Defaults{Cwd: "/home/me", Host: "devbox", RemoteControl: true})
	run(t, m, press("right")...)
	for i, l := range strings.Split(m.View().Content, "\n") {
		if n := textWidth(ansi.Strip(l)); n > 80 {
			t.Errorf("line %d is %d wide: %q", i, n, ansi.Strip(l))
		}
	}
	for h := 1; h <= 24; h++ {
		f := m.stack[0]
		if n := strings.Count(f.View(80, h), "\n") + 1; n > h {
			t.Errorf("the form is %d lines in %d rows", n, h)
		}
		if h >= 3 && !strings.Contains(ansi.Strip(f.View(80, h)), "(*) #12") {
			t.Errorf("in %d rows the account with focus is not shown:\n%s", h, ansi.Strip(f.View(80, h)))
		}
	}
	if !textEastAsian() {
		golden(t, "new-80x24", accountsPlain(m.View().Content))
	}
}

func TestNewUpdateDoesNoIO(t *testing.T) {
	f := &fakeSessions{Def: Defaults{Cwd: "/home/me", RemoteControl: true},
		CreateFn: func(context.Context, NewSession) (client.Session, bool, error) {
			return client.Session{ID: "t-1"}, false, nil
		}}
	e := newP4Env(t, Options{Sessions: f}, "control", sessionsNewListing())
	var o overlay = newSessionForm(e, sessionsFixture())
	var cmd tea.Cmd
	msgs := []tea.Msg{listingMsg{Listing: sessionsNewListing()}, sessionsMsg{List: sessionsFixture()},
		sessionsMsg{Err: client.ErrNoDaemon}, tea.WindowSizeMsg{Width: 100, Height: 30}, tea.PasteMsg{Content: "x"}}
	msgs = append(msgs, press("right", "tab", "tab", "a", "tab", "space", "tab", "space", "tab", "shift+tab", "tab", "enter")...)
	for _, msg := range msgs {
		o, cmd = o.Update(msg)
		_ = o.View(80, 24)
		_ = o.Keys()
	}
	if got := f.calls(); len(got) != 0 {
		t.Fatalf("Update called the backend: %v", got)
	}
	if cmd == nil {
		t.Fatal("enter on Start gave no command")
	}
	cmd()
	if got := f.calls(); len(got) != 1 || got[0] != "Create(#12,80x24,cwd=/home/me/api,label=a,worktree,remote-control)" {
		t.Errorf("the command called %v", got)
	}
	// A watch principal, and a TUI with no held sessions, get no form.
	if o := newSessionForm(newP4Env(t, Options{Sessions: f}, "watch", sessionsNewListing()), nil); !o.Closed() {
		t.Error("a watch principal got n's form")
	}
	if o := newSessionForm(newP4Env(t, Options{}, "control", sessionsNewListing()), nil); !o.Closed() {
		t.Error("a TUI with no held sessions got n's form")
	}
}
