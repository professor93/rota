package tui

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/wire"
)

// sessionsAgo is the tests' clock moved back by d.
func sessionsAgo(d time.Duration) time.Time { return p4FakesNow.Add(-d) }

func sessionsInt(n int) *int { return &n }

func sessionsTime(t time.Time) *time.Time { return &t }

// The conversation refactor is on, which the list must not show again.
const sessionsRefactorConv = "c0ffee11-2222-4333-8444-555566667777"

// sessionsFixture is the daemon's sessions: live refactor, needing you on
// account 12 in a worktree; live audit, a codex session on account 3,
// running; stopped fix-tests, interrupted and resumable; and old, a codex
// session that ended with exit 0.
func sessionsFixture() []client.Session {
	return []client.Session{
		{ID: "t-refactor", Name: "refactor", Title: "Refactoring the parser", Kind: "account", State: "live",
			Status: "needs_you", Provider: "claude", Account: 12, AccountLabel: "work@example.com",
			Cwd: "/home/me/api", Conversation: sessionsRefactorConv, ConversationCwd: "/home/me/api/.claude/worktrees/refactor",
			Attachable: true, Reachable: true, Started: sessionsAgo(time.Hour + 3*time.Minute), WaitingFor: "permission",
			Holder: "local", Viewers: []client.SessionViewer{{Name: "local", Role: "control"}, {Name: "w", Role: "watch"}},
			Cols: 120, Rows: 40},
		{ID: "t-audit", Name: "audit", Kind: "account", State: "live", Status: "running", Provider: "codex", Account: 3,
			AccountLabel: "cdx@example.com", Cwd: "/home/me/infra", Attachable: true, Reachable: true,
			Started: sessionsAgo(3 * time.Hour), Cols: 100, Rows: 30},
		{ID: "t-fix", Name: "fix-tests", Kind: "account", State: "interrupted", Status: "stopped", Provider: "claude",
			Account: 12, AccountLabel: "work@example.com", Cwd: "/home/me/api", Conversation: "f1e7e575-aaaa-4bbb-8ccc-dddddddddddd",
			Attachable: true, Resumable: true, Started: sessionsAgo(5 * time.Hour), Ended: sessionsTime(sessionsAgo(2 * time.Hour)),
			Exit: sessionsInt(-1), Cols: 120, Rows: 40},
		{ID: "t-old", Name: "old", Kind: "account", State: "ended", Status: "stopped", Provider: "codex", Account: 3,
			AccountLabel: "cdx@example.com", Cwd: "/home/me/infra", Attachable: true, Started: sessionsAgo(30 * time.Hour),
			Ended: sessionsTime(sessionsAgo(26 * time.Hour)), Exit: sessionsInt(0)},
	}
}

// sessionsConvs are three conversations: refactor's, docs pass on
// account 13, and notes in the shared home (no account), where claude
// keeps its conversations by default.
func sessionsConvs() []Conversation {
	return []Conversation{
		{Account: 12, Label: "work@example.com", Provider: "claude", ID: sessionsRefactorConv, Name: "refactor",
			Dir: "/home/me/api", At: sessionsAgo(time.Minute)},
		{Account: 13, Label: "home@example.com", Provider: "claude", ID: "d0c5a55e-1111-4222-8333-444455556666",
			Name: "docs pass", Dir: "/home/me/docs", At: sessionsAgo(3 * time.Hour)},
		{Provider: "claude", ID: "5a4ed000-1111-4222-8333-444455556666", Name: "notes", Dir: "/home/me/notes",
			At: sessionsAgo(5 * time.Hour), Shared: true},
	}
}

// sessionsListing is the accounts: 12 and 13 claude, 3 codex.
func sessionsListing() Listing {
	return Listing{Accounts: []wire.Account{
		{ID: 12, Provider: "claude", Email: "work@example.com", Status: "ok", Order: 1, Credential: "oauth"},
		{ID: 3, Provider: "codex", Email: "cdx@example.com", Status: "ok", Order: 2},
		{ID: 13, Provider: "claude", Email: "home@example.com", Status: "ok", Order: 3, Credential: "oauth"},
	}}
}

// sessionsHost holds the Sessions tab alone, as the shell would: every
// message to it, and each overlay it opens kept in opened.
type sessionsHost struct {
	e      *env
	t      tab
	opened []overlay
}

func (h *sessionsHost) Init() tea.Cmd { return nil }

func (h *sessionsHost) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if sz, ok := msg.(tea.WindowSizeMsg); ok {
		h.e.width, h.e.height = sz.Width, sz.Height
	}
	nt, cmd := h.t.Update(msg)
	h.t = nt
	h.opened = append(h.opened, h.e.opening...)
	h.e.opening = nil
	return h, cmd
}

func (h *sessionsHost) View() tea.View { return tea.NewView(h.t.View(h.e.width, h.e.height)) }

func (h *sessionsHost) tab() *sessionsTab { return h.t.(*sessionsTab) }

// sessionsOn is the tab over a fake backend holding the fixture, made with
// o's other options, for role, shown and with its first poll read.
func sessionsOn(t *testing.T, role string, o Options) (*sessionsHost, *fakeSessions) {
	t.Helper()
	f := &fakeSessions{
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil },
	}
	if o.Sessions == nil {
		o.Sessions = f
	}
	e := newP4Env(t, o, role, sessionsListing())
	h := &sessionsHost{e: e, t: newSessions(e)}
	run(t, h, shownMsg{Place: tabsSessions}, listingMsg{Listing: e.list})
	return h, f
}

// sessionsNames are the rows' names, in order.
func sessionsNames(s *sessionsTab) []string {
	var out []string
	for _, r := range s.rows() {
		out = append(out, sessionsRowName(r))
	}
	return out
}

// sessionsPlain is a view as text with trailing spaces gone, as a golden
// keeps it.
func sessionsPlain(view string) string {
	lines := strings.Split(ansi.Strip(view), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n") + "\n"
}

// sessionsCalls records which action each key reached, in the tab's own
// doing, and returns what was recorded so far.
func sessionsCalls(s *sessionsTab) func() []string {
	var got []string
	name := func(r sessRow) string { return sessionsRowName(r) }
	s.do = sessionsDoing{
		attach: func(_ *sessionsTab, x client.Session, watch bool) tea.Cmd {
			got = append(got, fmt.Sprintf("attach %s %v", x.Name, watch))
			return nil
		},
		resume:   func(_ *sessionsTab, r sessRow) tea.Cmd { got = append(got, "resume "+name(r)); return nil },
		stop:     func(_ *sessionsTab, x client.Session) overlay { got = append(got, "stop "+x.Name); return nil },
		forget:   func(_ *sessionsTab, x client.Session) overlay { got = append(got, "forget "+x.Name); return nil },
		copyPath: func(_ *sessionsTab, x client.Session) tea.Cmd { got = append(got, "copy "+x.Name); return nil },
		create: func(_ *env, live []client.Session) overlay {
			got = append(got, fmt.Sprintf("new %d live", len(live)))
			return nil
		},
		move:  func(_ *env, r sessRow) overlay { got = append(got, "move "+name(r)); return nil },
		offer: func(*sessionsTab, Listing, Listing) tea.Cmd { got = append(got, "offer"); return nil },
	}
	return func() []string { return slices.Clone(got) }
}

// sessionsSelect selects the row named name.
func sessionsSelect(t *testing.T, s *sessionsTab, name string) {
	t.Helper()
	for _, r := range s.rows() {
		if sessionsRowName(r) == name {
			s.sel = sessionsKey(r)
			return
		}
	}
	t.Fatalf("no row %q in %q", name, sessionsNames(s))
}

func TestTheListAtThreeSizes(t *testing.T) {
	for _, sz := range [][2]int{{60, 20}, {80, 24}, {120, 40}} {
		w, h := sz[0], sz[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			host, _ := sessionsOn(t, "control", Options{})
			run(t, host, size(w, h))
			view := host.tab().View(w, h)
			lines := strings.Split(view, "\n")
			if len(lines) > h {
				t.Errorf("the view has %d lines in %d rows", len(lines), h)
			}
			for _, l := range lines {
				if n := textWidth(ansi.Strip(l)); n > w {
					t.Errorf("%q is %d columns in %d", ansi.Strip(l), n, w)
				}
			}
			fits(t, view, w, h)
			goldenNarrow(t, fmt.Sprintf("sessions-%dx%d", w, h), sessionsPlain(view))
			for rows := 1; rows <= h; rows++ {
				if n := strings.Count(host.tab().View(w, rows), "\n") + 1; n > rows {
					t.Errorf("the view has %d lines in %d rows", n, rows)
				}
			}
		})
	}
}

func TestOrderNeverJumps(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	want := []string{"refactor", "audit", "fix-tests", "old", "docs pass", "notes"}
	if got := sessionsNames(s); !slices.Equal(got, want) {
		t.Fatalf("the order is %q, not %q", got, want)
	}
	view := sessionsPlain(s.View(80, 24))
	for _, g := range []string{"Live · 2 · 1 need you", "Stopped · 2", "Conversations · 2"} {
		if !strings.Contains(view, g) {
			t.Errorf("no group line %q:\n%s", g, view)
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for i, status := range []string{"running", "quiet", "needs_you"} {
		list := sessionsFixture()
		list[0].Status = status
		if status != "needs_you" {
			list[0].WaitingFor = ""
		}
		rng.Shuffle(len(list), func(a, b int) { list[a], list[b] = list[b], list[a] })
		convs := sessionsConvs()
		rng.Shuffle(len(convs), func(a, b int) { convs[a], convs[b] = convs[b], convs[a] })
		run(t, host, sessionsMsg{List: list}, conversationsMsg{List: convs})
		if got := sessionsNames(s); !slices.Equal(got, want) {
			t.Errorf("poll %d (%s): the order is %q, not %q", i+1, status, got, want)
		}
	}
}

func TestSelectionFollowsTheSession(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	if s.sel != "s:t-refactor" {
		t.Fatalf("the first poll selects %q, not the first row", s.sel)
	}
	run(t, host, press("down")...)
	if s.sel != "s:t-audit" {
		t.Fatalf("down selects %q", s.sel)
	}
	// A new live session comes first: the selection stays on audit.
	list := sessionsFixture()
	list = append(list, client.Session{ID: "t-new", Name: "new", State: "live", Status: "running", Started: sessionsAgo(time.Minute)})
	run(t, host, sessionsMsg{List: list})
	if s.sel != "s:t-audit" {
		t.Errorf("a session listed above it moved the selection to %q", s.sel)
	}
	// audit missing from one poll is held there, as a session being
	// resumed is for a moment (pending), and the selection stays.
	without := slices.DeleteFunc(slices.Clone(list), func(x client.Session) bool { return x.ID == "t-audit" })
	run(t, host, sessionsMsg{List: without})
	if s.sel != "s:t-audit" || !slices.Contains(sessionsNames(s), "audit") {
		t.Errorf("one poll without audit moved the selection to %q: %q", s.sel, sessionsNames(s))
	}
	run(t, host, sessionsMsg{List: list})
	if s.sel != "s:t-audit" {
		t.Errorf("audit listed again after a gap is not selected: %q", s.sel)
	}
	// audit goes: the row now where it was is selected.
	run(t, host, sessionsMsg{List: without}, sessionsMsg{List: without})
	if s.sel != "s:t-fix" {
		t.Errorf("with audit gone the selection is %q, not its neighbour fix-tests", s.sel)
	}
	// It comes back, and the selection stays where it went.
	run(t, host, sessionsMsg{List: list})
	if s.sel != "s:t-fix" {
		t.Errorf("audit coming back took the selection to %q", s.sel)
	}
	// A conversation is followed by its id too.
	sessionsSelect(t, s, "docs pass")
	run(t, host, sessionsMsg{List: sessionsFixture()[:1]})
	if s.sel != "c:13:d0c5a55e-1111-4222-8333-444455556666" {
		t.Errorf("the conversation lost the selection to %q", s.sel)
	}
	// A terminal the server runs itself has no name: its label, its
	// folder, then the start of its id name it.
	for _, c := range []struct {
		s    client.Session
		want string
	}{
		{client.Session{ID: "a", Label: "lbl", Cwd: "/x/dir"}, "lbl"},
		{client.Session{ID: "a", Cwd: "/x/dir"}, "dir"},
		{client.Session{ID: "0123456789abcdef"}, "01234567"},
	} {
		if got := sessionsName(c.s); got != c.want {
			t.Errorf("%+v is named %q, not %q", c.s, got, c.want)
		}
	}
	// A change's answer selects its session, before any poll lists it.
	fresh := client.Session{ID: "t-fresh", Name: "fresh", State: "live", Status: "running", Started: sessionsAgo(0)}
	run(t, host, sessionChangedMsg{Session: fresh})
	if s.sel != "s:t-fresh" {
		t.Errorf("a started session is not selected: %q", s.sel)
	}
}

func TestTheDaemonStoppingSaysSo(t *testing.T) {
	for _, role := range []string{"control", "watch"} {
		t.Run(role, func(t *testing.T) {
			host, _ := sessionsOn(t, role, Options{})
			s := host.tab()
			run(t, host, size(60, 20), sessionsMsg{Err: fmt.Errorf("dial: %w", client.ErrNoDaemon)})
			text := strings.Join(strings.Fields(ansi.Strip(s.View(60, 20))), " ")
			say := sessionsViewNoDaemon
			if role == "watch" {
				say = sessionsViewNoDaemonWatch
			}
			if !strings.Contains(text, say) {
				t.Errorf("no %q in:\n%s", say, text)
			}
			if role == "watch" && strings.Contains(text, "n starts") {
				t.Errorf("watch is told n starts a session:\n%s", text)
			}
			if names := sessionsNames(s); !slices.Equal(names, []string{"refactor", "docs pass", "notes"}) {
				t.Errorf("with no daemon the rows are %q: the conversations stay", names)
			}
			// Nothing panics: every key on what is left, and on nothing.
			for _, k := range []string{"enter", "w", "r", "m", "s", "x", "c", "n", "up", "down"} {
				run(t, host, press(k)...)
				s.View(60, 20)
				s.View(120, 40)
			}
			run(t, host, conversationsMsg{})
			s.sel = ""
			for _, k := range []string{"enter", "w", "r", "m", "s", "x", "c", "up", "down"} {
				run(t, host, press(k)...)
				s.View(60, 20)
			}
			run(t, host, sessionsMsg{List: sessionsFixture()})
			text = ansi.Strip(s.View(60, 20))
			if strings.Contains(text, "No rota daemon") || !strings.Contains(text, "refactor") {
				t.Errorf("the next poll did not bring the list back:\n%s", text)
			}
		})
	}
}

func TestANameNeverEscapesItsCell(t *testing.T) {
	names := []string{"\x1b[2Jevil", "日本語のセッション", "👨\u200d👩\u200d👧 x", "\u009b31m" + strings.Repeat("a name far too long ", 4)}
	list := sessionsFixture()
	for i := range list {
		list[i].Name = names[i]
		list[i].Title = "\x1b]0;title\x07" + names[i]
		list[i].AccountLabel = "\x1b[31m" + names[(i+1)%len(names)]
	}
	for _, sz := range [][2]int{{60, 20}, {80, 24}, {120, 40}} {
		w, h := sz[0], sz[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			host, _ := sessionsOn(t, "control", Options{})
			s := host.tab()
			run(t, host, size(w, h), sessionsMsg{List: list})
			_, _, cols := sessionsLayout(w)
			for range s.rows() {
				styled := s.View(w, h)
				for _, bad := range []string{"\x1b[2J", "\x1b]", "\x1b[31m", "\u009b", "\a"} {
					if strings.Contains(styled, bad) {
						t.Errorf("%q reached the screen", bad)
					}
				}
				lines := strings.Split(ansi.Strip(styled), "\n")
				for i, l := range lines {
					if strings.ContainsRune(l, '\x1b') {
						t.Errorf("an ESC is left in %q", l)
					}
					if wc, gr := accountsWidths(l); wc > w || gr > w {
						t.Errorf("%q is %d columns rune by rune and %d by graphemes, in %d", l, wc, gr, w)
					}
					if i >= len(s.drawn) || s.drawn[i] == "" {
						continue
					}
					// Each column of a row starts where the ladder says.
					at := 0
					for _, c := range cols {
						if !c.Shown {
							continue
						}
						head, _, ok := accountsCut(l, at)
						if !ok {
							t.Fatalf("a character straddles column %s at %d: %q", c.Key, at, l)
						}
						if wc, gr := accountsWidths(head); wc != at || gr != at {
							t.Errorf("column %s starts at %d and %d, not %d: %q", c.Key, wc, gr, at, l)
						}
						if at > 0 && !strings.HasSuffix(head, " ") {
							t.Errorf("no gap before column %s: %q", c.Key, l)
						}
						at += c.W + sessionsLayoutGap
					}
				}
				run(t, host, press("down")...)
			}
		})
	}
}

func TestTheFilterNarrowsAndEscClears(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	all := sessionsNames(s)
	run(t, host, press("/")...)
	if !s.Typing() {
		t.Fatal("/ does not focus the filter")
	}
	run(t, host, press("F", "i", "X")...)
	if got := sessionsNames(s); !slices.Equal(got, []string{"fix-tests"}) {
		t.Errorf("FiX shows %q", got)
	}
	if s.sel != "s:t-fix" {
		t.Errorf("the one row shown is not selected: %q", s.sel)
	}
	// Keys go to the field while it has focus.
	run(t, host, press("x", "esc")...)
	if s.Typing() || s.filter.Value() != "" {
		t.Errorf("esc left the filter focused (%v) or holding %q", s.Typing(), s.filter.Value())
	}
	if got := sessionsNames(s); !slices.Equal(got, all) {
		t.Errorf("after esc the rows are %q", got)
	}
	// The account's label, the folder and the conversation's name match.
	for q, want := range map[string][]string{
		"cdx@":  {"audit", "old"},
		"/DOCS": {"docs pass"},
		"pass":  {"docs pass"},
		"infra": {"audit", "old"},
	} {
		run(t, host, press("/")...)
		run(t, host, tea.PasteMsg{Content: q})
		run(t, host, press("enter")...)
		if s.Typing() {
			t.Errorf("enter left the filter focused")
		}
		if got := sessionsNames(s); !slices.Equal(got, want) {
			t.Errorf("%q shows %q, not %q", q, got, want)
		}
		if !strings.Contains(ansi.Strip(s.View(80, 24)), "/ "+q) {
			t.Errorf("the filter %q is not shown:\n%s", q, ansi.Strip(s.View(80, 24)))
		}
		run(t, host, press("/", "esc")...)
	}
}

func TestDetailsSayAccountCredentialAndWorktree(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	details := func(name string) string {
		sessionsSelect(t, s, name)
		r, _ := s.current()
		return ansi.Strip(strings.Join(s.details(r, 200), "\n"))
	}
	want := strings.Join([]string{
		"refactor",
		"needs you: waiting for permission",
		"Refactoring the parser",
		"#12 work@example.com · claude · login",
		"folder /home/me/api",
		"worktree /home/me/api/.claude/worktrees/refactor · c copies it",
		"conversation c0ffee11",
		"started 19:14 (1h 3m)",
		"keyboard local · 1 watching",
		"size 120×40",
	}, "\n")
	if got := details("refactor"); got != want {
		t.Errorf("refactor's details:\n%s\nnot:\n%s", got, want)
	}
	if got := details("fix-tests"); !strings.Contains(got, "stopped 2h 0m ago") ||
		!strings.Contains(got, "interrupted: its holder went away · r resumes it") || strings.Contains(got, "worktree") {
		t.Errorf("fix-tests' details:\n%s", got)
	}
	if got := details("old"); !strings.Contains(got, "ended, exit 0 · codex resumes with its own CLI's arguments") {
		t.Errorf("old's details:\n%s", got)
	}
	if got := details("notes"); !strings.Contains(got, "shared home · claude") || strings.Contains(got, "#0") {
		t.Errorf("a shared conversation's details:\n%s", got)
	}
	list := sessionsListing()
	list.Accounts[0].Credential = "apikey"
	host.e.list = list
	if got := details("refactor"); !strings.Contains(got, "#12 work@example.com · claude · API key") {
		t.Errorf("an API key reads:\n%s", got)
	}
	list = sessionsListing()
	list.Accounts[0].LongUntil = p4FakesNow.Add(200 * 24 * time.Hour).Format(time.RFC3339)
	host.e.list = list
	if got := details("refactor"); !strings.Contains(got, "#12 work@example.com · claude · long token") {
		t.Errorf("a long token reads:\n%s", got)
	}
	list.Accounts[0].LongUntil = p4FakesNow.Add(-time.Hour).Format(time.RFC3339)
	if got := details("refactor"); !strings.Contains(got, "· claude · login") {
		t.Errorf("a long token past its end reads:\n%s", got)
	}
	// A foreign session says who made it.
	foreign := sessionsFixture()
	foreign[1].MadeBy, foreign[1].Reachable = "1.3.0", false
	run(t, host, sessionsMsg{List: foreign})
	if got := details("audit"); !strings.Contains(got, "made by rota 1.3.0; s stops it") || !strings.Contains(got, "made by 1.3.0") {
		t.Errorf("a foreign session's details:\n%s", got)
	}
}

func TestAnAccountOverItsLimitIsMarked(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	s.over[12] = true
	for _, w := range []int{60, 80, 120} {
		lines := strings.Split(ansi.Strip(s.View(w, 24)), "\n")
		for i, l := range lines {
			if i < len(s.drawn) && s.drawn[i] == "s:t-refactor" && !strings.Contains(l, " over") {
				t.Errorf("at %d refactor's row has no over mark: %q", w, l)
			}
			if i < len(s.drawn) && s.drawn[i] == "s:t-audit" && strings.Contains(l, " over") {
				t.Errorf("at %d audit's row is marked over: %q", w, l)
			}
		}
	}
}

func TestSessionsWatchSeesNoChangeKeys(t *testing.T) {
	host, _ := sessionsOn(t, "watch", Options{})
	s := host.tab()
	got := sessionsCalls(s)
	help := func() []string {
		var out []string
		for _, k := range s.Keys() {
			out = append(out, k.Help().Key)
		}
		slices.Sort(out)
		return out
	}
	if h := help(); !slices.Equal(h, []string{"/", "c", "w", "↑/k", "↓/j", "⏎"}) {
		t.Errorf("watch is offered %q", h)
	}
	for _, name := range []string{"refactor", "fix-tests", "docs pass"} {
		sessionsSelect(t, s, name)
		run(t, host, press("r", "s", "x", "m", "n")...)
	}
	// ⏎ on a stopped session or a conversation would resume: not for watch.
	for _, name := range []string{"fix-tests", "docs pass"} {
		sessionsSelect(t, s, name)
		run(t, host, press("enter")...)
	}
	if g := got(); len(g) != 0 {
		t.Errorf("watch reached %q", g)
	}
	sessionsSelect(t, s, "fix-tests")
	if h := help(); !slices.Equal(h, []string{"/", "c", "↑/k", "↓/j"}) {
		t.Errorf("watch on a stopped session is offered %q", h)
	}
	// Watch has no m, so it is not told why m does not move a session.
	run(t, host, sessionsMsg{List: sessionsMore()})
	sessionsSelect(t, s, "bare")
	if r, _ := s.current(); strings.Contains(ansi.Strip(strings.Join(s.details(r, 200), "\n")), "m cannot move") {
		t.Errorf("watch is told why m does not move bare")
	}
	sessionsSelect(t, s, "refactor")
	run(t, host, press("enter")...)
	if g := got(); !slices.Equal(g, []string{"attach refactor true"}) {
		t.Errorf("watch's enter on a live session reached %q, not a watching attach", g)
	}
	// Control is offered the changes that mean something on the row.
	host, _ = sessionsOn(t, "control", Options{})
	s = host.tab()
	if h := help(); !slices.Equal(h, []string{"/", "c", "m", "n", "s", "w", "↑/k", "↓/j", "⏎"}) {
		t.Errorf("control on a live claude session is offered %q", h)
	}
	sessionsSelect(t, s, "fix-tests")
	if h := help(); !slices.Equal(h, []string{"/", "c", "m", "n", "r", "x", "↑/k", "↓/j", "⏎"}) {
		t.Errorf("control on a stopped claude session is offered %q", h)
	}
}

// sessionsMore are three claude sessions beside the fixture's: done, ended
// with exit 0 and resumable; bare, live with no known conversation; and
// lost, interrupted with no known conversation.
func sessionsMore() []client.Session {
	return append(sessionsFixture(),
		client.Session{ID: "t-done", Name: "done", Kind: "account", State: "ended", Status: "stopped", Provider: "claude",
			Account: 12, Cwd: "/home/me/api", Conversation: "d09e0000-1111-4222-8333-444455556666", Resumable: true,
			Started: sessionsAgo(9 * time.Hour), Ended: sessionsTime(sessionsAgo(8 * time.Hour)), Exit: sessionsInt(0)},
		client.Session{ID: "t-bare", Name: "bare", Kind: "account", State: "live", Status: "running", Provider: "claude",
			Account: 12, Cwd: "/home/me/api", Reachable: true, Started: sessionsAgo(4 * time.Hour)},
		client.Session{ID: "t-lost", Name: "lost", Kind: "account", State: "interrupted", Status: "stopped", Provider: "claude",
			Account: 12, Cwd: "/home/me/api", Started: sessionsAgo(9 * time.Hour), Ended: sessionsTime(sessionsAgo(7 * time.Hour)),
			Exit: sessionsInt(-1)})
}

func TestEnterDoesWhatTheRowAllows(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	got := sessionsCalls(s)
	run(t, host, sessionsMsg{List: sessionsMore()})
	enterSays := func(name string) string {
		sessionsSelect(t, s, name)
		for _, k := range s.Keys() {
			if k.Help().Key == "⏎" {
				return k.Help().Desc
			}
		}
		return ""
	}
	for name, want := range map[string]string{"refactor": "attach", "fix-tests": "resume", "docs pass": "resume",
		"done": "r resumes", "old": "why not"} {
		if got := enterSays(name); got != want {
			t.Errorf("⏎ on %s says %q, not %q", name, got, want)
		}
	}
	var toasts []string
	for _, step := range []struct{ row, key string }{
		{"done", "enter"}, {"done", "r"}, {"bare", "m"}, {"lost", "m"}, {"lost", "r"}, {"lost", "enter"},
		{"refactor", "enter"}, {"fix-tests", "enter"}, {"old", "enter"}, {"docs pass", "enter"},
		{"refactor", "w"}, {"audit", "w"}, {"fix-tests", "w"},
		{"fix-tests", "r"}, {"docs pass", "r"}, {"refactor", "r"},
		{"refactor", "s"}, {"fix-tests", "s"},
		{"fix-tests", "x"}, {"refactor", "x"},
		{"refactor", "m"}, {"fix-tests", "m"}, {"docs pass", "m"}, {"audit", "m"},
		{"refactor", "c"}, {"docs pass", "c"},
		{"audit", "n"},
	} {
		sessionsSelect(t, s, step.row)
		_, seen := run(t, host, press(step.key)...)
		for _, m := range seen {
			if ts, ok := m.(toastMsg); ok {
				toasts = append(toasts, step.row+": "+ts.Text)
			}
		}
	}
	want := []string{
		"resume done",
		"attach refactor false", "resume fix-tests", "resume docs pass",
		"attach refactor true", "attach audit true",
		"resume fix-tests", "resume docs pass",
		"stop refactor", "forget fix-tests",
		"move refactor", "move fix-tests", "move docs pass",
		"copy refactor", "new 3 live",
	}
	if g := got(); !slices.Equal(g, want) {
		t.Errorf("the keys reached\n%q\nnot\n%q", g, want)
	}
	wantToasts := []string{
		"done: r resumes done",
		"lost: lost cannot be resumed: its conversation is not known",
		"old: old cannot be resumed: codex resumes with its own CLI's arguments",
	}
	if !slices.Equal(toasts, wantToasts) {
		t.Errorf("enter on sessions it does not resume said\n%q\nnot\n%q", toasts, wantToasts)
	}
	// A session with no known conversation says why m does not move it.
	for name, why := range map[string]string{"bare": "m cannot move it: its conversation is not known",
		"lost": "its conversation is not known"} {
		sessionsSelect(t, s, name)
		r, _ := s.current()
		if d := ansi.Strip(strings.Join(s.details(r, 200), "\n")); !strings.Contains(d, why) {
			t.Errorf("%s's details do not say %q:\n%s", name, why, d)
		}
		for _, k := range s.Keys() {
			if h := k.Help().Key; h == "m" || h == "r" {
				t.Errorf("%s offers %s", name, h)
			}
		}
	}
	// A change's answer that asks for it attaches, with the keyboard.
	run(t, host, sessionChangedMsg{Session: sessionsFixture()[2], Attach: true, Said: "resumed fix-tests"})
	if g := got(); g[len(g)-1] != "attach fix-tests false" {
		t.Errorf("a resume's answer reached %q", g[len(g)-1])
	}
}

func TestOnlyAClaudeConversationOffersResume(t *testing.T) {
	codex := Conversation{Account: 3, Label: "cdx@example.com", Provider: "codex", ID: "019a5e-codex-conv",
		Name: "infra notes", Dir: "/home/me/infra", At: sessionsAgo(time.Hour)}
	o := Options{Sessions: &fakeSessions{
		SessionsFn: func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) {
			return append(sessionsConvs(), codex), nil
		},
	}}
	host, _ := sessionsOn(t, "control", o)
	s := host.tab()
	got := sessionsCalls(s)
	sessionsSelect(t, s, "infra notes")
	run(t, host, press("r", "enter", "m")...)
	if g := got(); len(g) != 0 {
		t.Errorf("a codex conversation reached %q", g)
	}
	r, _ := s.current()
	if d := ansi.Strip(strings.Join(s.details(r, 200), "\n")); !strings.Contains(d,
		"codex resumes with its own CLI's arguments: rota run 3 -- resume 019a5e-codex-conv") {
		t.Errorf("the details do not say how codex resumes:\n%s", d)
	}
	for _, k := range s.Keys() {
		if h := k.Help().Key; h == "r" || h == "m" || h == "⏎" {
			t.Errorf("a codex conversation offers %s", h)
		}
	}
}

func TestPollingFollowsWhatIsShown(t *testing.T) {
	ticks := &fakeTicks{clock: p4FakesNow}
	f := &fakeSessions{}
	e := newP4Env(t, Options{Sessions: f, Tick: ticks.tick}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	count := func(call string) int {
		n := 0
		for _, c := range f.calls() {
			if c == call {
				n++
			}
		}
		return n
	}
	step := func(d time.Duration, wantPolls, wantConvs int, when string) {
		t.Helper()
		run(t, host, ticks.advance(d)...)
		if n := count("Sessions()"); n != wantPolls {
			t.Errorf("%s: %d polls, not %d", when, n, wantPolls)
		}
		if n := count("Conversations()"); n != wantConvs {
			t.Errorf("%s: %d conversation reads, not %d", when, n, wantConvs)
		}
	}
	run(t, host, shownMsg{Place: tabsSessions})
	step(0, 1, 1, "shown")
	step(1900*time.Millisecond, 1, 1, "1.9 s on")
	step(100*time.Millisecond, 2, 1, "2 s on")
	step(2*time.Second, 3, 1, "4 s on")
	run(t, host, shownMsg{Place: tabsServices})
	step(0, 4, 1, "Services shown")
	step(4900*time.Millisecond, 4, 1, "4.9 s into Services")
	step(100*time.Millisecond, 5, 1, "5 s into Services")
	run(t, host, shownMsg{Place: tabsAccounts})
	step(0, 6, 1, "Accounts shown")
	step(14*time.Second, 6, 1, "14 s into Accounts")
	step(time.Second, 7, 1, "15 s into Accounts")
	// The conversations' minute comes while Sessions is hidden: nothing is
	// read then, and Sessions shown again reads them at once.
	step(36*time.Second, 8, 1, "a minute after the first show")
	// Shown again at 70 s, out of step with the minute's chain (due at
	// 120 s), so a second chain started by the show would read at 130 s.
	step(10*time.Second, 8, 1, "70 s after the first show")
	run(t, host, shownMsg{Place: tabsSessions})
	step(0, 9, 2, "Sessions again")
	step(2*time.Second, 10, 2, "2 s into Sessions again")
	step(48*time.Second, 11, 3, "two minutes after the first show")
	step(10*time.Second, 12, 3, "a minute after Sessions was shown again")
	run(t, host, sessionChangedMsg{Session: client.Session{ID: "t-x", Name: "x", State: "live"}})
	if n := count("Conversations()"); n != 4 {
		t.Errorf("a change's answer read the conversations %d times in all, not 4", n)
	}
}

func TestAPollNeverStacks(t *testing.T) {
	ticks := &fakeTicks{clock: p4FakesNow}
	release := make(chan struct{})
	f := &fakeSessions{SessionsFn: func(ctx context.Context) ([]client.Session, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return sessionsFixture(), nil
	}}
	e := newP4Env(t, Options{Sessions: f, Tick: ticks.tick}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	run(t, host, shownMsg{Place: tabsSessions})
	run(t, host, ticks.advance(2*time.Second)...)
	run(t, host, ticks.advance(2*time.Second)...)
	n := 0
	for _, c := range f.calls() {
		if c == "Sessions()" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a poll still out was asked again: %d calls", n)
	}
	close(release)
	await(t, host)
	if names := sessionsNames(host.tab()); len(names) == 0 {
		t.Error("the answer of the poll that was out was not taken")
	}
}

func TestOffersComeOnlyAfterTheFirstListing(t *testing.T) {
	e := newP4Env(t, Options{Sessions: &fakeSessions{}}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	got := sessionsCalls(host.tab())
	run(t, host, listingMsg{Listing: sessionsListing()})
	if g := got(); len(g) != 0 {
		t.Errorf("the first listing reached %q", g)
	}
	run(t, host, listingMsg{Err: errors.New("x")}, listingMsg{Listing: sessionsListing()})
	if g := got(); !slices.Equal(g, []string{"offer"}) {
		t.Errorf("a second listing reached %q, not one offer", g)
	}
}

func TestOneConversationInTwoHomesIsTwoRows(t *testing.T) {
	conv := sessionsConvs()[1]
	on12 := conv
	on12.Account, on12.Label, on12.At = 12, "work@example.com", sessionsAgo(4*time.Hour)
	between := Conversation{Account: 12, Label: "work@example.com", Provider: "claude", ID: "be70ee00-1111-4222-8333-444455556666",
		Name: "between", Dir: "/home/me/x", At: sessionsAgo(3*time.Hour + 30*time.Minute)}
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	got := sessionsCalls(s)
	run(t, host, sessionsMsg{}, sessionsMsg{}, conversationsMsg{List: []Conversation{conv, between, on12}})
	s.sel = sessionsKey(s.rows()[0])
	if names := sessionsNames(s); !slices.Equal(names, []string{"docs pass", "between", "docs pass"}) {
		t.Fatalf("the rows are %q", names)
	}
	var seen []string
	for range 4 {
		seen = append(seen, s.sel)
		marked := 0
		for _, l := range strings.Split(ansi.Strip(s.View(80, 24)), "\n") {
			if strings.HasPrefix(l, ">") {
				marked++
			}
		}
		if marked != 1 {
			t.Errorf("%d rows are drawn selected with %q selected", marked, s.sel)
		}
		run(t, host, press("down")...)
	}
	want := []string{"c:13:" + conv.ID, "c:12:" + between.ID, "c:12:" + conv.ID, "c:12:" + conv.ID}
	if !slices.Equal(seen, want) {
		t.Errorf("↓ visits %q, not %q", seen, want)
	}
	run(t, host, press("r")...)
	if r, _ := s.current(); r.C == nil || r.C.Account != 12 {
		t.Errorf("the selected row is %+v, not the copy on 12", r)
	}
	if g := got(); !slices.Equal(g, []string{"resume docs pass"}) {
		t.Errorf("r reached %q", g)
	}
	// Two copies written at the same moment are ordered by their key,
	// whatever order the listing gave them in.
	tie13 := Conversation{Account: 13, Provider: "claude", ID: "71e00000-1111-4222-8333-444455556666", Name: "tie",
		At: sessionsAgo(time.Hour)}
	tie12 := tie13
	tie12.Account = 12
	for _, list := range [][]Conversation{{tie13, tie12}, {tie12, tie13}} {
		run(t, host, conversationsMsg{List: list})
		var keys []string
		for _, r := range s.rows() {
			keys = append(keys, sessionsKey(r))
		}
		if want := []string{"c:12:" + tie12.ID, "c:13:" + tie13.ID}; !slices.Equal(keys, want) {
			t.Errorf("tied copies are ordered %q, not %q", keys, want)
		}
	}
}

// A poll that says no daemon, answered after n started one and its
// session, keeps that session listed and selected.
func TestANoDaemonPollKeepsASessionJustStarted(t *testing.T) {
	f := &fakeSessions{SessionsFn: func(context.Context) ([]client.Session, error) { return nil, client.ErrNoDaemon }}
	host, _ := sessionsOn(t, "control", Options{Sessions: f})
	s := host.tab()
	fresh := client.Session{ID: "t-fresh", Name: "fresh", State: "live", Status: "running", Started: sessionsAgo(0)}
	run(t, host, sessionChangedMsg{Session: fresh})
	if s.sel != "s:t-fresh" || !slices.Contains(sessionsNames(s), "fresh") {
		t.Errorf("a no-daemon poll dropped the session just started: %q, rows %q", s.sel, sessionsNames(s))
	}
	if v := ansi.Strip(s.View(60, 20)); strings.Contains(v, "No rota daemon") {
		t.Errorf("the no-daemon line is drawn above the session it holds:\n%s", v)
	}
}

func TestNothingIsOfferedWithNoSessionBackend(t *testing.T) {
	e := newP4Env(t, Options{}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	s := host.tab()
	got := sessionsCalls(s)
	for _, k := range s.Keys() {
		if h := k.Help().Key; h != "↑/k" && h != "↓/j" {
			t.Errorf("with no session backend %s is offered", h)
		}
	}
	run(t, host, press("n", "/", "enter")...)
	if g := got(); len(g) != 0 || s.Typing() {
		t.Errorf("with no session backend the keys reached %q (filter focused: %v)", g, s.Typing())
	}
}

func TestSessionsSaysWhatFailsOnce(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	toasts := func(msgs ...tea.Msg) (n int) {
		_, seen := run(t, host, msgs...)
		for _, m := range seen {
			if _, ok := m.(toastMsg); ok {
				n++
			}
		}
		return n
	}
	boom := errors.New("boom")
	if n := toasts(sessionsMsg{Err: boom}, sessionsMsg{Err: boom}); n != 1 {
		t.Errorf("a failure said twice gave %d toasts", n)
	}
	if names := sessionsNames(s); len(names) != 6 {
		t.Errorf("a failure emptied the list: %q", names)
	}
	if n := toasts(sessionsMsg{List: sessionsFixture()}, sessionsMsg{Err: boom}); n != 1 {
		t.Errorf("a failure after a read worked gave %d toasts", n)
	}
	if n := toasts(conversationsMsg{Err: boom}, conversationsMsg{Err: boom}); n != 1 {
		t.Errorf("a conversations failure said twice gave %d toasts", n)
	}
	// Nothing to reach the daemon with says so.
	e := newP4Env(t, Options{}, "control", Listing{})
	if v := ansi.Strip(newSessions(e).View(80, 24)); !strings.Contains(v, sessionsViewUnreachable) && !strings.Contains(v, sessionsViewNoHeld) {
		t.Errorf("with no backend the tab says %q", v)
	}
}

func TestSessionsClickAndWheel(t *testing.T) {
	host, _ := sessionsOn(t, "control", Options{})
	s := host.tab()
	s.View(80, 24)
	at := slices.Index(s.drawn, "s:t-fix")
	if at < 0 {
		t.Fatalf("fix-tests is not drawn: %q", s.drawn)
	}
	run(t, host, tea.MouseClickMsg{X: 5, Y: at, Button: tea.MouseLeft})
	if s.sel != "s:t-fix" {
		t.Errorf("a click on fix-tests selects %q", s.sel)
	}
	run(t, host, tea.MouseClickMsg{X: 5, Y: 0, Button: tea.MouseLeft}, tea.MouseClickMsg{X: 60, Y: at - 1, Button: tea.MouseLeft},
		tea.MouseClickMsg{X: 5, Y: at - 1, Button: tea.MouseRight}, tea.MouseClickMsg{X: 60, Y: at + 1, Button: tea.MouseLeft})
	if s.sel != "s:t-fix" {
		t.Errorf("a click on a group line, the details or with the right button moved the selection to %q", s.sel)
	}
	run(t, host, tea.MouseWheelMsg{X: 5, Y: 1, Button: tea.MouseWheelDown})
	if s.sel != "s:t-old" {
		t.Errorf("the wheel down selects %q", s.sel)
	}
	run(t, host, tea.MouseWheelMsg{X: 5, Y: 1, Button: tea.MouseWheelUp}, tea.MouseWheelMsg{X: 5, Y: 1, Button: tea.MouseWheelUp})
	if s.sel != "s:t-audit" {
		t.Errorf("the wheel up twice selects %q", s.sel)
	}
	// c copies a folder: a session with none has nothing to copy.
	got := sessionsCalls(s)
	run(t, host, sessionsMsg{List: []client.Session{{ID: "t-nf", Name: "nofolder", State: "live", Status: "running",
		Started: sessionsAgo(time.Minute)}}})
	sessionsSelect(t, s, "nofolder")
	run(t, host, press("c")...)
	if g := got(); len(g) != 0 {
		t.Errorf("c on a session with no folder reached %q", g)
	}
}

func TestSessionsUpdateDoesNoIO(t *testing.T) {
	f := &fakeSessions{
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil },
	}
	e := newP4Env(t, Options{Sessions: f}, "control", sessionsListing())
	host := &sessionsHost{e: e, t: newSessions(e)}
	s := host.tab()
	msgs := []tea.Msg{shownMsg{Place: tabsSessions}, size(80, 24), sessionsMsg{List: sessionsFixture()},
		conversationsMsg{List: sessionsConvs()}, listingMsg{Listing: sessionsListing()}, listingMsg{Listing: sessionsListing()},
		sessionsPollMsg{gen: 1}, sessionsConvsMsg{}, shownMsg{Place: tabsServices}, shownMsg{Place: tabsSessions},
		sessionChangedMsg{Session: sessionsFixture()[2], Attach: true, Said: "resumed"},
		tea.MouseClickMsg{X: 1, Y: 2, Button: tea.MouseLeft}, tea.MouseWheelMsg{X: 1, Y: 2, Button: tea.MouseWheelDown},
		sessionsMsg{Err: client.ErrNoDaemon}, sessionsMsg{List: sessionsFixture()}, tea.PasteMsg{Content: "p"}}
	for _, k := range []string{"up", "down", "k", "j", "enter", "w", "n", "r", "m", "s", "x", "c", "/", "f", "esc", "up", "enter"} {
		msgs = append(msgs, press(k)[0])
	}
	var cmds []tea.Cmd
	for _, msg := range msgs {
		_, cmd := host.Update(msg)
		cmds = append(cmds, cmd)
		s.View(80, 24)
		s.View(120, 40)
		s.View(60, 20)
		s.Keys()
	}
	if got := f.calls(); len(got) != 0 {
		t.Errorf("the backend was called while Update ran: %q", got)
	}
	run(t, host, tea.BatchMsg(cmds))
	if got := f.calls(); !slices.Contains(got, "Sessions()") || !slices.Contains(got, "Conversations()") {
		t.Errorf("the commands made no reads: %q", got)
	}
}
