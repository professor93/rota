package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// How often the Sessions tab reads the daemon's sessions (R14): while it
// is shown, while Services is (whose viewers come from this poll, M12),
// and otherwise; and how often it reads the conversations. Each call has
// its deadline (R27).
const (
	sessionsEveryShown    = 2 * time.Second
	sessionsEveryServices = 5 * time.Second
	sessionsEveryHidden   = 15 * time.Second
	sessionsEveryConvs    = 60 * time.Second
	sessionsListWait      = 10 * time.Second
	sessionsConvsWait     = 30 * time.Second
	// sessionsWantPolls is how many polls that leave out a session a change
	// answered with, or the selected one, it is still kept listed through:
	// a poll already under way when the answer came may not list it yet,
	// and a session being resumed is briefly not listed. The next poll
	// that leaves it out lets it go.
	sessionsWantPolls = 1
)

// sessRow is one row of the list: a session, or a conversation no listed
// session is on.
type sessRow struct {
	S *client.Session
	C *Conversation
}

// conversationsMsg is what the conversations read said.
type conversationsMsg struct {
	List []Conversation
	Err  error
}

// sessionChangedMsg says a start, a resume or a move was answered with
// Session. The tab selects it, says Said, and attaches when Attach is set.
type sessionChangedMsg struct {
	Session client.Session
	Attach  bool
	Said    string
}

// sessionsPollMsg is the poll's timer, of generation gen: one of an
// older generation was set for another place, and is let go.
type sessionsPollMsg struct{ gen int }

// sessionsConvsMsg is the conversations' 60 s timer.
type sessionsConvsMsg struct{}

// sessionsDoing is what each key reaches. The actions live in later
// tasks' files (sessions_act.go, sessions_new.go, sessions_move.go), which
// replace their stubs; a test puts recorders in a tab's own instead.
type sessionsDoing struct {
	attach   func(t *sessionsTab, s client.Session, watch bool) tea.Cmd
	resume   func(t *sessionsTab, r sessRow) tea.Cmd
	stop     func(t *sessionsTab, s client.Session) overlay
	forget   func(t *sessionsTab, s client.Session) overlay
	copyPath func(t *sessionsTab, s client.Session) tea.Cmd
	create   func(e *env, live []client.Session) overlay
	move     func(e *env, r sessRow) overlay
	offer    func(t *sessionsTab, before, after Listing) tea.Cmd
}

// sessionsTab is the Sessions tab: every session the daemon holds, live
// and stopped, and the conversations that could be resumed, in an order
// that never jumps (R18), with the selected one's preview and details.
type sessionsTab struct {
	e      *env
	keys   sessionsKeys
	fkeys  sessionsFilterBindings
	do     sessionsDoing
	pv     *preview
	filter textinput.Model

	// list is the daemon's sessions, and convs the conversations, as last
	// read. seen says a poll has answered; noDaemon that it said no daemon
	// runs, and failed what the last failure said, so it is said once.
	list     []client.Session
	convs    []Conversation
	seen     bool
	noDaemon bool
	failed   string
	convFail string

	// sel is the selected row's key (sessionsKey). want is a session a
	// change answered with, kept listed until a poll lists it, for
	// wantPolls more polls at most.
	sel       string
	want      string
	wantPolls int
	// over marks the accounts over their limit (R31), which offerMoves
	// keeps.
	over map[int]bool
	// listing is the last listing heard, and listed says one was.
	listing Listing
	listed  bool

	// place is the tab shown now, every the poll's interval there, and gen
	// the poll timer's generation. asking and convAsking say a read is in
	// flight; parked and convParked count the reads answered for and still
	// running (env.callOr). convShown says the conversations were read on
	// a first show, convStale that their timer fired while hidden.
	place      int
	every      time.Duration
	gen        int
	asking     bool
	convAsking bool
	parked     atomic.Int32
	convParked atomic.Int32
	convShown  bool
	convStale  bool
	// following is the session the preview was last told to follow.
	following string

	// top is the first list line drawn, listWidth the list's width, and
	// drawn each drawn line's row key ("" for a line that is no row), all
	// as the last View drew them, which a click is read against.
	top       int
	listWidth int
	drawn     []string
	// act is what the actions keep between messages (sessions_act.go).
	act sessionsAct
}

func newSessions(e *env) tab {
	f := newInput(e.th)
	f.Prompt = "/ "
	f.Placeholder = "name, account or folder"
	return &sessionsTab{e: e, keys: sessionsTabKeys(), fkeys: sessionsFilterKeys(), pv: newPreview(e), filter: f,
		over: map[int]bool{}, do: sessionsDoing{
			attach:   (*sessionsTab).attach,
			resume:   (*sessionsTab).resume,
			stop:     (*sessionsTab).stop,
			forget:   (*sessionsTab).forget,
			copyPath: (*sessionsTab).copyPath,
			create:   newSessionForm,
			move:     newMovePicker,
			offer:    (*sessionsTab).offerMoves,
		}}
}

func (t *sessionsTab) Title() string { return "Sessions" }
func (t *sessionsTab) Typing() bool  { return t.filter.Focused() }

// Busy is nothing: sessions run on when the TUI ends.
func (t *sessionsTab) Busy() string { return "" }

// Leave closes the preview.
func (t *sessionsTab) Leave(ctx context.Context) { t.pv.close() }

func (t *sessionsTab) Update(msg tea.Msg) (tab, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseMsg, tea.PasteMsg, tea.PasteStartMsg, tea.PasteEndMsg:
	default:
		cmds = append(cmds, t.pv.Update(msg))
	}
	switch msg := msg.(type) {
	case shownMsg:
		cmds = append(cmds, t.showing(msg.Place))
	case sessionsPollMsg:
		if msg.gen == t.gen {
			cmds = append(cmds, t.poll(), t.pollIn())
		}
	case sessionsConvsMsg:
		cmds = append(cmds, t.convsIn())
		if t.place == tabsSessions {
			cmds = append(cmds, t.askConvs())
		} else {
			t.convStale = true
		}
	case sessionsMsg:
		cmds = append(cmds, t.polled(msg))
	case conversationsMsg:
		cmds = append(cmds, t.convsRead(msg))
	case listingMsg:
		if msg.Err == nil {
			before, first := t.listing, !t.listed
			t.listing, t.listed = msg.Listing, true
			if !first {
				cmds = append(cmds, t.do.offer(t, before, msg.Listing))
			}
			sessionsMoveMark(t, msg.Listing)
		}
	case sessionChangedMsg:
		cmds = append(cmds, t.changed(msg))
	case tea.KeyPressMsg:
		cmds = append(cmds, t.key(msg))
	case tea.PasteMsg:
		if t.filter.Focused() {
			cmds = append(cmds, t.typed(msg))
		}
	case tea.MouseClickMsg:
		if m := msg.Mouse(); m.Button == tea.MouseLeft {
			t.click(m.X, m.Y)
		}
	case tea.MouseWheelMsg:
		switch msg.Mouse().Button {
		case tea.MouseWheelUp:
			t.step(-1)
		case tea.MouseWheelDown:
			t.step(1)
		}
	}
	cmds = append(cmds, t.acted(msg), t.follow())
	return t, tea.Batch(cmds...)
}

// showing is a tab shown at place: the poll's interval follows it, and the
// preview is closed away from Sessions. Sessions' first show reads the
// conversations and starts their timer, and a show after their timer
// fired hidden reads them again.
func (t *sessionsTab) showing(place int) tea.Cmd {
	t.place = place
	var cmds []tea.Cmd
	if place != tabsSessions {
		t.pv.close()
		t.following = ""
	} else if !t.convShown || t.convStale {
		if !t.convShown {
			cmds = append(cmds, t.convsIn())
		}
		t.convShown, t.convStale = true, false
		cmds = append(cmds, t.askConvs())
	}
	every := sessionsEveryHidden
	switch place {
	case tabsSessions:
		every = sessionsEveryShown
	case tabsServices:
		every = sessionsEveryServices
	}
	if every != t.every {
		t.every = every
		t.gen++
		cmds = append(cmds, t.poll(), t.pollIn())
	}
	return tea.Batch(cmds...)
}

func (t *sessionsTab) pollIn() tea.Cmd {
	if t.e.o.Sessions == nil {
		return nil
	}
	gen := t.gen
	return t.e.tick(t.every, func(time.Time) tea.Msg { return sessionsPollMsg{gen: gen} })
}

func (t *sessionsTab) convsIn() tea.Cmd {
	if t.e.o.Sessions == nil {
		return nil
	}
	return t.e.tick(sessionsEveryConvs, func(time.Time) tea.Msg { return sessionsConvsMsg{} })
}

// poll reads the sessions, unless a read is out or still running after it
// was answered for.
func (t *sessionsTab) poll() tea.Cmd {
	b := t.e.o.Sessions
	if b == nil || t.asking || t.parked.Load() > 0 {
		return nil
	}
	t.asking = true
	return t.e.callOr(sessionsListWait, func(ctx context.Context) tea.Msg {
		l, err := b.Sessions(ctx)
		return sessionsMsg{List: l, Err: err}
	}, func(err error) tea.Msg { return sessionsMsg{Err: err} }, &t.parked)
}

func (t *sessionsTab) askConvs() tea.Cmd {
	b := t.e.o.Sessions
	if b == nil || t.convAsking || t.convParked.Load() > 0 {
		return nil
	}
	t.convAsking = true
	return t.e.callOr(sessionsConvsWait, func(ctx context.Context) tea.Msg {
		l, err := b.Conversations(ctx)
		return conversationsMsg{List: l, Err: err}
	}, func(err error) tea.Msg { return conversationsMsg{Err: err} }, &t.convParked)
}

// polled takes a poll's answer. No daemon empties the list and says so;
// any other failure keeps the list, and is said once until a read works.
// Either way a held session (want) stays listed.
func (t *sessionsTab) polled(msg sessionsMsg) tea.Cmd {
	t.asking = false
	at := t.index()
	var list []client.Session
	switch {
	case errors.Is(msg.Err, client.ErrNoDaemon):
		t.noDaemon = true
	case msg.Err != nil:
		say := msg.Err.Error()
		if say == t.failed {
			return nil
		}
		t.failed = say
		return toast(levelErr, "the sessions could not be read: %s", say)
	default:
		list, t.noDaemon = slices.Clone(msg.List), false
		if id, ok := strings.CutPrefix(t.sel, "s:"); ok && t.want == "" &&
			slices.ContainsFunc(t.list, func(s client.Session) bool { return s.ID == id }) &&
			!slices.ContainsFunc(list, func(s client.Session) bool { return s.ID == id }) {
			// The selected session missing from one poll is held for that
			// poll: a session being resumed is not listed for a moment
			// (pending), and the selection must not jump off it.
			t.want, t.wantPolls = id, sessionsWantPolls
		}
	}
	if t.want != "" {
		// A poll that was under way when the change was answered may not
		// list its session yet: it is kept until one does, or until a
		// poll past wantPolls leaves it out.
		is := func(s client.Session) bool { return s.ID == t.want }
		t.wantPolls--
		if i := slices.IndexFunc(t.list, is); i >= 0 && t.wantPolls >= 0 && !slices.ContainsFunc(list, is) {
			list = append(list, t.list[i])
		} else {
			t.want = ""
		}
	}
	t.list, t.seen, t.failed = list, true, ""
	t.settle(at)
	return nil
}

func (t *sessionsTab) convsRead(msg conversationsMsg) tea.Cmd {
	t.convAsking = false
	if msg.Err != nil {
		say := msg.Err.Error()
		if say == t.convFail {
			return nil
		}
		t.convFail = say
		return toast(levelErr, "the conversations could not be read: %s", say)
	}
	at := t.index()
	t.convs, t.convFail = slices.Clone(msg.List), ""
	t.settle(at)
	return nil
}

// changed takes a start, resume or move's answer: the session is listed
// and selected at once, a poll and a conversations read are asked for, and
// it is attached to when the change asked for that.
func (t *sessionsTab) changed(msg sessionChangedMsg) tea.Cmd {
	s := msg.Session
	cmds := []tea.Cmd{t.poll(), t.askConvs()}
	if s.ID != "" {
		if i := slices.IndexFunc(t.list, func(l client.Session) bool { return l.ID == s.ID }); i >= 0 {
			t.list[i] = s
		} else {
			t.list = append(t.list, s)
		}
		t.seen, t.noDaemon = true, false
		t.sel, t.want, t.wantPolls = "s:"+s.ID, s.ID, sessionsWantPolls
	}
	if msg.Said != "" {
		cmds = append(cmds, toast(levelInfo, "%s", msg.Said))
	}
	if msg.Attach && s.ID != "" {
		cmds = append(cmds, t.do.attach(t, s, false))
	}
	return tea.Batch(cmds...)
}

// follow tells the preview which session to show: the selected one while
// it is live and Sessions is shown, else none. The session this TUI runs
// in (Defaults().Inside) is never previewed: it would be shown its own
// output, without end.
func (t *sessionsTab) follow() tea.Cmd {
	want := ""
	r, ok := t.current()
	live := ok && r.S != nil && sessionsLive(*r.S)
	if live && t.place == tabsSessions && (t.e.o.Sessions == nil || t.e.o.Sessions.Defaults().Inside != r.S.ID) {
		want = r.S.ID
	}
	if want == t.following {
		return nil
	}
	t.following = want
	if want == "" {
		return t.pv.follow(nil)
	}
	s := *r.S
	return t.pv.follow(&s)
}

// settle keeps the selection on a listed row: the one selected while it
// is listed, else the one now where it was (at, its row before), else the
// first.
func (t *sessionsTab) settle(at int) {
	rows := t.rows()
	switch {
	case t.has(t.sel):
	case len(rows) == 0:
		t.sel = ""
	case at < 0:
		t.sel = sessionsKey(rows[0])
	default:
		t.sel = sessionsKey(rows[min(at, len(rows)-1)])
	}
}

// step moves the selection by d rows, staying in the list.
func (t *sessionsTab) step(d int) {
	rows := t.rows()
	if len(rows) == 0 {
		return
	}
	i := min(max(t.index()+d, 0), len(rows)-1)
	t.sel = sessionsKey(rows[i])
}

// click selects the row drawn at x, y.
func (t *sessionsTab) click(x, y int) {
	if x < 0 || x >= t.listWidth || y < 0 || y >= len(t.drawn) {
		return
	}
	if k := t.drawn[y]; k != "" {
		t.sel = k
	}
}

// sessionsStarted says a daemon was started for store, as n, r and m do
// when none ran: it serves its control socket alone, and rota serve stop
// ends it.
func sessionsStarted(store string) string {
	if store = clean(store); store != "" {
		store = " for " + store
	}
	return "started the rota daemon" + store + " (control socket only; rota serve stop ends it)"
}
