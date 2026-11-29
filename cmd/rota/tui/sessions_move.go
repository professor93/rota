package tui

// m in the Sessions tab (Task 14): the picker that moves a chat to another
// account of its kind, and the confirm it asks in the server's words (R6).
// The offer of m when an account crosses its limit is in
// sessions_move_offer.go.

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// The calls' deadlines (R27): a move, and a conversation started on
// another account.
const (
	sessionsMoveWait   = 100 * time.Second
	sessionsMoveCreate = 60 * time.Second
)

// sessionsMoveBindings are the picker's keys: Up and Down choose, Move
// moves to the chosen account, Close leaves, and Done closes the picker
// once its session is gone.
type sessionsMoveBindings struct{ Up, Down, Move, Close, Done key.Binding }

func sessionsMoveKeys() sessionsMoveBindings {
	return sessionsMoveBindings{
		Up:    key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		Down:  key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		Move:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "move here")),
		Close: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		Done:  key.NewBinding(key.WithKeys("enter", "esc"), key.WithHelp("⏎", "close")),
	}
}

// sessionsMoveMsg is a move's answer for the picker o that sent it. ask is
// the server's confirm, which the picker then asks; with none, the command
// has said the rest itself (sessionChangedMsg or a toast), and the picker
// closes.
type sessionsMoveMsg struct {
	o   *sessionsMove
	ask *client.Refusal
}

// sessionsMove is m's picker: every account of the row's provider but its
// own, the chosen one's cost for a conversation, then the server's confirm
// for a session while one is asked, and what is being moved while a move
// is out.
type sessionsMove struct {
	e    *env
	keys sessionsMoveBindings
	// row is the row the picker was opened on, copied.
	row            sessRow
	name, provider string
	own            int
	// sel is the account chosen in the list, and to the one a move was
	// sent to: the confirm's y moves there, whatever the list does since.
	sel int
	to  wire.Account
	// ask is newConfirm's, while the server's confirm is asked. moving says
	// what is being moved where while a move is out.
	ask    overlay
	moving string
	// leg is where a session's first, unconfirmed Move, or a
	// conversation's Create, stands, which esc and that call's command
	// settle between them (sessionsMoveOut…).
	leg atomic.Int32
	// noted is the account whose cost note the last View drew whole: a
	// conversation moves only there (R12). top is the first account row
	// the list drew.
	noted, top int
	// refused is a row that is not claude's: opening it says so and
	// closes it. gone is its session no longer listed, missed how many
	// polls in a row have left it out.
	refused, gone, closed bool
	missed                int
}

// Where a session's unconfirmed Move, or a conversation's Create, stands:
// none out; out; given up on by esc, so a confirm the Move is answered
// with is said in a toast, and the session the Create starts is not
// attached to (the person left; N5); or answered, with a confirm the
// picker is about to ask or a session the tab is about to attach to,
// which esc then waits for.
const (
	sessionsMoveNone int32 = iota
	sessionsMoveOut
	sessionsMoveLeft
	sessionsMoveAsked
)

// newMovePicker is m's picker for r: the account to move r's chat to. On
// a row that is not claude's it says only Claude Code sessions move, and
// closes as it opens (Init).
func newMovePicker(e *env, r sessRow) overlay {
	o := &sessionsMove{e: e, keys: sessionsMoveKeys(), name: sessionsRowName(r)}
	if r.S != nil {
		s := *r.S
		o.row.S, o.provider, o.own = &s, s.Provider, s.Account
	} else {
		c := *r.C
		o.row.C, o.provider, o.own = &c, c.Provider, c.Account
	}
	o.refused = o.provider != "claude"
	o.settle()
	return o
}

func (o *sessionsMove) Init() tea.Cmd {
	if !o.refused {
		return nil
	}
	o.closed = true
	return toast(levelWarn, "%s", "only Claude Code sessions move in this version")
}

func (o *sessionsMove) About() (string, int) { return "move " + sessionsKey(o.row), 0 }
func (o *sessionsMove) Closed() bool         { return o.closed }
func (o *sessionsMove) Typing() bool         { return false }

// choices are the accounts the chat can go to, in the listing's order:
// every one of its provider's but its own.
func (o *sessionsMove) choices() []wire.Account {
	var out []wire.Account
	for _, a := range o.e.list.Accounts {
		if a.Provider == o.provider && a.ID != o.own {
			out = append(out, a)
		}
	}
	return out
}

// sessionsMoveDead is an account that needs a login, which nothing can be
// moved to.
func sessionsMoveDead(a wire.Account) bool { return a.Status == rota.StatusReauth }

// settle keeps the choice on an account that can be chosen: the one chosen
// while it can be, else the first that can, else none.
func (o *sessionsMove) settle() {
	choices := o.choices()
	if slices.ContainsFunc(choices, func(a wire.Account) bool { return a.ID == o.sel && !sessionsMoveDead(a) }) {
		return
	}
	o.sel = 0
	if i := slices.IndexFunc(choices, func(a wire.Account) bool { return !sessionsMoveDead(a) }); i >= 0 {
		o.sel = choices[i].ID
	}
}

// step moves the choice by d accounts that can be chosen, staying in the
// list.
func (o *sessionsMove) step(d int) {
	var ids []int
	for _, a := range o.choices() {
		if !sessionsMoveDead(a) {
			ids = append(ids, a.ID)
		}
	}
	if i := slices.Index(ids, o.sel); i >= 0 {
		o.sel = ids[min(max(i+d, 0), len(ids)-1)]
	}
}

func (o *sessionsMove) picking() bool { return !o.gone && o.ask == nil && o.moving == "" }

func (o *sessionsMove) arm() {
	k, picking := &o.keys, o.picking()
	k.Up.SetEnabled(picking)
	k.Down.SetEnabled(picking)
	// A conversation moves only once its cost has been drawn whole for
	// the account chosen.
	k.Move.SetEnabled(picking && o.sel != 0 && (o.row.C == nil || o.noted == o.sel))
	k.Close.SetEnabled(!o.gone)
	k.Done.SetEnabled(o.gone)
	if o.moving != "" {
		k.Close.SetHelp("esc", "close; the move goes on")
	} else {
		k.Close.SetHelp("esc", "cancel")
	}
}

func (o *sessionsMove) Keys() []key.Binding {
	if o.ask != nil && !o.gone {
		return o.ask.Keys()
	}
	o.arm()
	return editOn(o.keys.Move, o.keys.Up, o.keys.Down, o.keys.Close, o.keys.Done)
}

func (o *sessionsMove) Update(msg tea.Msg) (overlay, tea.Cmd) {
	switch msg := msg.(type) {
	case sessionsMoveMsg:
		if msg.o != o {
			return o, nil
		}
		o.moving = ""
		o.leg.Store(sessionsMoveNone)
		if msg.ask == nil || o.gone {
			o.closed = true
			return o, nil
		}
		// The server's words, and none of the TUI's (R6).
		o.ask = newConfirm(o.e, "Move "+o.name+"?", msg.ask.Message, func() tea.Cmd { return o.send(true) })
	case sessionsMsg:
		return o, o.polled(msg)
	case listingMsg:
		if o.picking() {
			o.settle()
		}
	case tea.KeyPressMsg:
		return o, o.key(msg)
	}
	return o, nil
}

// polled hears a poll. A session left out of more polls in a row than the
// tab keeps it through (sessionsWantPolls), or a daemon no longer running
// as long, is gone, and the picker or the confirm says so. Gone stays gone
// even if the session is listed again: the person closes it and presses
// m again. A session listed on another account or in another state
// (moved, resumed or ended elsewhere) closes a confirm asked about it as
// it was, and the picker otherwise follows it. While a move is out the
// session may be briefly unlisted, so it is not judged then.
func (o *sessionsMove) polled(msg sessionsMsg) tea.Cmd {
	if o.row.S == nil || o.moving != "" || o.gone {
		return nil
	}
	var listed *client.Session
	switch {
	case errors.Is(msg.Err, client.ErrNoDaemon):
	case msg.Err != nil:
		return nil
	default:
		if i := slices.IndexFunc(msg.List, func(s client.Session) bool { return s.ID == o.row.S.ID }); i >= 0 {
			s := msg.List[i]
			listed = &s
		}
	}
	if listed == nil {
		if o.missed++; o.missed > sessionsWantPolls {
			o.gone, o.ask = true, nil
		}
		return nil
	}
	o.missed = 0
	was := *o.row.S
	if listed.Account == was.Account && listed.State == was.State && sessionsLive(*listed) == sessionsLive(was) {
		return nil
	}
	if o.ask != nil {
		o.ask, o.closed = nil, true
		return toast(levelWarn, "%s changed; m asks again", o.name)
	}
	o.row.S, o.own = listed, listed.Account
	o.settle()
	return nil
}

func (o *sessionsMove) key(msg tea.KeyPressMsg) tea.Cmd {
	if o.ask != nil && !o.gone {
		var cmd tea.Cmd
		o.ask, cmd = o.ask.Update(msg)
		if o.ask.Closed() {
			// y sent the move (moving is set); n or esc ends it all.
			o.ask = nil
			o.closed = o.moving == ""
		}
		return cmd
	}
	o.arm()
	k := &o.keys
	switch {
	case key.Matches(msg, k.Done):
		o.closed = true
	case key.Matches(msg, k.Close):
		// An unconfirmed Move already answered with a confirm is about to
		// be asked here, and a Create already answered is about to be
		// attached to, so esc waits for it; one still out is given up on,
		// and its command says how it ended.
		switch o.leg.Load() {
		case sessionsMoveAsked:
		case sessionsMoveOut:
			o.closed = o.leg.CompareAndSwap(sessionsMoveOut, sessionsMoveLeft)
		default:
			o.closed = true
		}
	case key.Matches(msg, k.Up):
		o.step(-1)
	case key.Matches(msg, k.Down):
		o.step(1)
	case key.Matches(msg, k.Move):
		i := slices.IndexFunc(o.choices(), func(a wire.Account) bool { return a.ID == o.sel })
		if i < 0 {
			return nil
		}
		o.to = o.choices()[i]
		return o.send(false)
	}
	return nil
}

// send moves the chat to o.to, the server's confirm given when confirm is
// set: a session by Move, at this terminal's size, and a conversation by
// a new session resuming it there, attached to at once (R12, R15). Its
// answer is a sessionsMoveMsg for o, with what the move says beside it.
func (o *sessionsMove) send(confirm bool) tea.Cmd {
	b := o.e.o.Sessions
	if b == nil || o.to.ID == 0 {
		o.closed = true
		return nil
	}
	to := "#" + strconv.Itoa(o.to.ID) + " " + accountsLabel(o.to)
	o.moving = "moving " + o.name + " to " + to + "…"
	id, name, cols, rows := o.to.ID, o.name, o.e.width, o.e.height
	said := "moved " + name + " to " + to
	// failedWith is a move that failed, said with more beside it.
	failedWith := func(err error, more ...tea.Msg) tea.Msg {
		say := toastMsg{Text: name + " was not moved: " + err.Error(), Level: levelErr}
		if errors.Is(err, context.DeadlineExceeded) {
			// The server finishes a move it has begun (R27).
			say = toastMsg{Text: "the move of " + name +
				" is still running on the server; it shows in the list when done", Level: levelWarn}
		}
		return sessionsMoveSaid(o, append([]tea.Msg{say}, more...)...)
	}
	failed := func(err error) tea.Msg { return failedWith(err) }
	if c := o.row.C; c != nil {
		n := NewSession{Account: id, Resume: c.ID, Cwd: c.Dir, Cols: cols, Rows: rows}
		store := b.Defaults().Store
		o.leg.Store(sessionsMoveOut)
		return o.e.callOr(sessionsMoveCreate, func(ctx context.Context) tea.Msg {
			s, started, err := b.Create(ctx, n)
			var daemon []tea.Msg
			if started {
				// A daemon started for it is said even when the session
				// then did not start: it runs on.
				daemon = append(daemon, toastMsg{Text: sessionsStarted(store), Level: levelInfo})
			}
			if err != nil {
				return failedWith(err, daemon...)
			}
			// Esc gave the picker up while the Create was out: the person
			// left, so the session runs on unattached, and is said once,
			// in words that hold on whichever tab is shown.
			change := sessionChangedMsg{Session: s, Attach: true, Said: said}
			if !o.leg.CompareAndSwap(sessionsMoveOut, sessionsMoveAsked) {
				change.Attach, change.Said = false, said+"; it runs there, and ⏎ in Sessions attaches to it"
			}
			return sessionsMoveSaid(o, append([]tea.Msg{change}, daemon...)...)
		}, failed, nil)
	}
	sid := o.row.S.ID
	if !confirm {
		o.leg.Store(sessionsMoveOut)
	}
	return o.e.callOr(sessionsMoveWait, func(ctx context.Context) tea.Msg {
		s, err := b.Move(ctx, sid, id, confirm, cols, rows)
		var no *client.Refusal
		switch {
		case !confirm && errors.As(err, &no) && no.Reason == "confirm":
			if o.leg.CompareAndSwap(sessionsMoveOut, sessionsMoveAsked) {
				return sessionsMoveMsg{o: o, ask: no}
			}
			// Esc gave the picker up first: nothing was moved, and
			// nothing is sent until m asks again.
			return sessionsMoveSaid(o, toastMsg{Text: name + " was not moved: " + no.Message + "; m asks again", Level: levelWarn})
		case err != nil:
			return failed(err)
		}
		return sessionsMoveSaid(o, sessionChangedMsg{Session: s, Said: said})
	}, failed, nil)
}

// sessionsMoveSaid is a move's end for the picker o, and msgs: what it
// says, which reaches the tab whether or not o is still open.
func sessionsMoveSaid(o *sessionsMove, msgs ...tea.Msg) tea.Msg {
	out := tea.BatchMsg{func() tea.Msg { return sessionsMoveMsg{o: o} }}
	for _, m := range msgs {
		out = append(out, func() tea.Msg { return m })
	}
	return out
}

func (o *sessionsMove) View(w, h int) string {
	th := o.e.th
	switch {
	case o.gone:
		return editCut(editWrap(th.Over, "session "+o.name+" is gone (forgotten, or moved elsewhere)", w-1), h, 0, 0)
	case o.ask != nil:
		return o.ask.View(w, h)
	}
	o.noted = 0
	top := append(editWrap(th.Title, "Move "+o.name+" to another account", w-1), "")
	if o.row.C != nil && o.sel != 0 && o.moving == "" {
		// The TUI cannot tell organizations apart, so it says the thinking
		// cost itself before a conversation moves (R12). It is drawn above
		// the list, which alone scrolls, and ⏎ waits until it is drawn
		// whole.
		say := "rota cannot tell whether #" + strconv.Itoa(o.sel) + " is in the same organization: " + holdwire.MoveThinking
		top = append(top, editWrap(th.Warn, say, w-1)...)
		if len(top) <= h {
			o.noted = o.sel
		}
		top = append(top, "")
	}
	var tail []string
	if o.moving != "" {
		tail = []string{"", th.Muted.Render(sessionsViewFit(o.moving, w))}
	}
	lines := slices.Concat(top, o.list(w, h-len(top)-len(tail)), tail)
	return editCut(lines, h, 0, 0)
}

// list is the accounts under their header in at most room lines, scrolled
// so the chosen one is drawn.
func (o *sessionsMove) list(w, room int) []string {
	th := o.e.th
	choices := o.choices()
	switch {
	case room <= 0:
		return nil
	case len(choices) == 0:
		return []string{th.Muted.Render(sessionsViewFit("no other "+clean(o.provider)+" account", w))}
	}
	cols := sessionsMoveLayout(w)
	out := []string{th.Muted.Render(sessionsMoveHeader(cols))}
	n := min(room-1, len(choices))
	if n <= 0 {
		return out
	}
	i := max(slices.IndexFunc(choices, func(a wire.Account) bool { return a.ID == o.sel }), 0)
	if i < o.top {
		o.top = i
	}
	if i >= o.top+n {
		o.top = i - n + 1
	}
	o.top = min(max(o.top, 0), len(choices)-n)
	now := o.e.now()
	for _, a := range choices[o.top : o.top+n] {
		out = append(out, o.line(cols, a, a.ID == o.sel, now))
	}
	return out
}

// line is one account's row in the picker, every cell its column's width:
// the mark, "#N label", the 5h and 7d bars, and its state. An account
// that needs a login is Faint and says so.
func (o *sessionsMove) line(cols []col, a wire.Account, selected bool, now time.Time) string {
	th := o.e.th
	dead := sessionsMoveDead(a)
	nums := th
	if dead || stale(a, now) {
		nums = accountsViewFaint(th)
	}
	var lead, rest []string
	for _, c := range cols {
		if !c.Shown {
			continue
		}
		switch c.Key {
		case "mark":
			m := ""
			if selected {
				m = ">"
			}
			lead = append(lead, fit(m, c.W))
		case "account":
			lead = append(lead, fit("#"+strconv.Itoa(a.ID)+" "+accountsLabel(a), c.W))
		case "5h", "7d":
			rest = append(rest, accountsViewUsage(nums, a, c.Key, c.W))
		case "state":
			words, style := accountsViewState(th, a, now, false)
			if dead {
				words, style = []string{sessionsMoveDeadSays}, th.Faint
			}
			rest = append(rest, accountsViewCell(style, accountsViewWord(words, c.W), c.W))
		}
	}
	gap := strings.Repeat(" ", ladderGap)
	head := strings.Join(lead, gap)
	switch {
	case selected:
		head = th.Selected.Render(head)
	case dead:
		head = th.Faint.Render(head)
	}
	return strings.TrimRight(strings.Join(append([]string{head}, rest...), gap), " ")
}

// sessionsMoveDeadSays is what an account that needs a login says in the
// picker, which its state column always has room for.
const sessionsMoveDeadSays = "needs a login"

// sessionsMoveLayout is the picker's columns at width, from the Accounts
// table's ladder (accountsLayout, M20), so its bars are the Accounts tab's
// at that width. The rotation place's column holds the mark. The picker
// has no id, provider or reset column, so the account's takes their room
// (its cell starts with the id, and every account listed is of one
// provider), less what the state needs to say sessionsMoveDeadSays whole.
func sessionsMoveLayout(width int) []col {
	mark, acct, state := col{"mark", 0, true}, col{"account", 0, true}, col{"state", 0, true}
	var bars []col
	for _, c := range accountsLayout(width) {
		switch {
		case c.Key == "place":
			mark.W = c.W
		case c.Key == "account":
			acct.W += c.W
		case c.Key == "state":
			state.W = c.W
		case !c.Shown:
		case c.Key == "5h", c.Key == "7d":
			bars = append(bars, c)
		default: // id, provider and reset
			acct.W += c.W + ladderGap
		}
	}
	if short := textWidth(sessionsMoveDeadSays) - state.W; short > 0 {
		give := min(short, max(acct.W-10, 0))
		acct.W, state.W = acct.W-give, state.W+give
	}
	return slices.Concat([]col{mark, acct}, bars, []col{state})
}

// sessionsMoveHeader is the titles over the picker's columns.
func sessionsMoveHeader(cols []col) string {
	var cells []string
	for _, c := range cols {
		if c.Shown {
			title := c.Key
			if c.Key == "mark" {
				title = ""
			}
			cells = append(cells, fit(title, c.W))
		}
	}
	return strings.TrimRight(strings.Join(cells, strings.Repeat(" ", ladderGap)), " ")
}
