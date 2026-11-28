package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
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
	// sessionsWantPolls is how many polls a session a change answered
	// with, or the selected one a poll left out, is kept listed for until
	// one lists it: a poll already under way when the answer came may not
	// list it yet, and a session being resumed is briefly not listed.
	sessionsWantPolls = 2
)

// sessionsKeys are the Sessions tab's keys. Up, Down, Attach, Watch, Copy
// and Filter are anyone's; New, Resume, Move, Stop and Forget change a
// session and are gated, so a watch principal is offered none of them.
type sessionsKeys struct {
	Up, Down, Attach, Watch, New, Resume, Move, Stop, Forget, Copy, Filter key.Binding
}

func sessionsTabKeys() sessionsKeys {
	return sessionsKeys{
		Up:     key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		Down:   key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		Attach: key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "attach")),
		Watch:  key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "watch")),
		New:    key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new")),
		Resume: key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "resume")),
		Move:   key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "move")),
		Stop:   key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stop")),
		Forget: key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "forget")),
		Copy:   key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy folder")),
		Filter: key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
	}
}

// sessionsFilterBindings are the keys while the filter has focus: esc
// clears it and leaves it, enter keeps it and leaves it.
type sessionsFilterBindings struct{ Clear, Keep key.Binding }

func sessionsFilterKeys() sessionsFilterBindings {
	return sessionsFilterBindings{
		Clear: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear filter")),
		Keep:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "keep filter")),
	}
}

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
	cmds = append(cmds, t.follow())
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
func (t *sessionsTab) polled(msg sessionsMsg) tea.Cmd {
	t.asking = false
	at := t.index()
	switch {
	case errors.Is(msg.Err, client.ErrNoDaemon):
		t.list, t.seen, t.noDaemon, t.failed = nil, true, true, ""
	case msg.Err != nil:
		say := msg.Err.Error()
		if say == t.failed {
			return nil
		}
		t.failed = say
		return toast(levelErr, "the sessions could not be read: %s", say)
	default:
		list := slices.Clone(msg.List)
		if id, ok := strings.CutPrefix(t.sel, "s:"); ok && t.want == "" &&
			slices.ContainsFunc(t.list, func(s client.Session) bool { return s.ID == id }) &&
			!slices.ContainsFunc(list, func(s client.Session) bool { return s.ID == id }) {
			// The selected session missing from one poll is held for that
			// poll: a session being resumed is not listed for a moment
			// (pending), and the selection must not jump off it.
			t.want, t.wantPolls = id, sessionsWantPolls
		}
		if t.want != "" {
			// A poll that was under way when the change was answered may
			// not list its session yet: it is kept until one does.
			is := func(s client.Session) bool { return s.ID == t.want }
			t.wantPolls--
			if i := slices.IndexFunc(t.list, is); i >= 0 && t.wantPolls > 0 && !slices.ContainsFunc(list, is) {
				list = append(list, t.list[i])
			} else {
				t.want = ""
			}
		}
		t.list, t.seen, t.noDaemon, t.failed = list, true, false, ""
	}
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
// it is live and Sessions is shown, else none.
func (t *sessionsTab) follow() tea.Cmd {
	want := ""
	r, ok := t.current()
	live := ok && r.S != nil && sessionsLive(*r.S)
	if live && t.place == tabsSessions {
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

// arm sets each key's state for the selected row and the principal: the
// changes gated, and each applied only where it means something (r on a
// stopped session or a claude conversation, s on a live one, x on a
// stopped one, m on a claude one).
func (t *sessionsTab) arm() {
	k := &t.keys
	t.e.gate(&k.New, &k.Resume, &k.Move, &k.Stop, &k.Forget)
	ctl := t.e.control()
	r, ok := t.current()
	var live, stopped, conv, claude bool
	switch {
	case ok && r.S != nil:
		live, stopped, claude = sessionsLive(*r.S), !sessionsLive(*r.S), r.S.Provider == "claude"
	case ok:
		conv, claude = true, r.C.Provider == "claude"
	}
	k.Attach.SetEnabled(live || ctl && (stopped || conv && claude))
	k.Watch.SetEnabled(live)
	k.Resume.SetEnabled(ctl && (stopped || conv && claude))
	k.Stop.SetEnabled(ctl && live)
	k.Forget.SetEnabled(ctl && stopped)
	k.Move.SetEnabled(ctl && claude)
	k.Copy.SetEnabled(ok && r.S != nil && sessionsFolder(*r.S) != "")
}

// Keys are the keys the tab takes now: the filter's while it has focus,
// else the actions first.
func (t *sessionsTab) Keys() []key.Binding {
	if t.filter.Focused() {
		return []key.Binding{t.fkeys.Clear, t.fkeys.Keep}
	}
	t.arm()
	k := t.keys
	var out []key.Binding
	for _, b := range []key.Binding{k.Attach, k.Watch, k.New, k.Resume, k.Move, k.Stop, k.Forget, k.Copy, k.Filter, k.Up, k.Down} {
		if b.Enabled() {
			out = append(out, b)
		}
	}
	return out
}

// key is what a key press does. An action that opens an overlay has the
// shell open it as this Update returns (env.open).
func (t *sessionsTab) key(msg tea.KeyPressMsg) tea.Cmd {
	if t.filter.Focused() {
		switch {
		case key.Matches(msg, t.fkeys.Clear):
			t.filter.SetValue("")
			t.filter.Blur()
			t.settle(-1)
			return nil
		case key.Matches(msg, t.fkeys.Keep):
			t.filter.Blur()
			return nil
		}
		return t.typed(msg)
	}
	t.arm()
	k := &t.keys
	switch {
	case key.Matches(msg, k.Up):
		t.step(-1)
		return nil
	case key.Matches(msg, k.Down):
		t.step(1)
		return nil
	case key.Matches(msg, k.Filter):
		return t.filter.Focus()
	case key.Matches(msg, k.New):
		var live []client.Session
		for _, s := range t.list {
			if sessionsLive(s) {
				live = append(live, s)
			}
		}
		return t.e.open(t.do.create(t.e, live))
	}
	r, ok := t.current()
	if !ok {
		return nil
	}
	switch {
	case key.Matches(msg, k.Attach):
		if r.S != nil && sessionsLive(*r.S) {
			return t.do.attach(t, *r.S, !t.e.control())
		}
		return t.resumeOrSay(r)
	case key.Matches(msg, k.Resume):
		return t.resumeOrSay(r)
	case key.Matches(msg, k.Watch):
		return t.do.attach(t, *r.S, true)
	case key.Matches(msg, k.Stop):
		return t.e.open(t.do.stop(t, *r.S))
	case key.Matches(msg, k.Forget):
		return t.e.open(t.do.forget(t, *r.S))
	case key.Matches(msg, k.Move):
		return t.e.open(t.do.move(t.e, r))
	case key.Matches(msg, k.Copy):
		return t.do.copyPath(t, *r.S)
	}
	return nil
}

// resumeOrSay resumes a stopped session that can be, or a claude
// conversation; for a stopped session that cannot be, it says why.
func (t *sessionsTab) resumeOrSay(r sessRow) tea.Cmd {
	switch {
	case r.C != nil && r.C.Provider == "claude", r.S != nil && r.S.Resumable:
		return t.do.resume(t, r)
	case r.S != nil:
		return toast(levelWarn, "%s cannot be resumed: %s", sessionsName(*r.S), sessionsWhyNot(*r.S))
	}
	return nil
}

// typed hands a key or a paste to the filter. A row the filter now hides
// gives the selection to the first it shows.
func (t *sessionsTab) typed(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.settle(-1)
	return cmd
}
