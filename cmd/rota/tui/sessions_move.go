package tui

// m in the Sessions tab (Task 14): the picker that moves a chat to another
// account of its kind, the confirm it asks in the server's words (R6),
// and the offer of m when a live session's account crosses its limit
// (R31).

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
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
	// refused is a row that is not claude's: opening it says so and
	// closes it. gone is its session no longer listed.
	refused, gone, closed bool
}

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
	k.Move.SetEnabled(picking && o.sel != 0)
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
		if msg.ask == nil || o.gone {
			o.closed = true
			return o, nil
		}
		// The server's words, and none of the TUI's (R6).
		o.ask = newConfirm(o.e, "Move "+o.name+"?", msg.ask.Message, func() tea.Cmd { return o.send(true) })
	case sessionsMsg:
		o.polled(msg)
	case listingMsg:
		if o.picking() {
			o.settle()
		}
	case tea.KeyPressMsg:
		return o, o.key(msg)
	}
	return o, nil
}

// polled hears a poll: a session no longer listed, or a daemon no longer
// running, is gone, and the picker or the confirm says so. While a move is
// out the session may be briefly unlisted, so it is not judged then.
func (o *sessionsMove) polled(msg sessionsMsg) {
	if o.row.S == nil || o.gone || o.moving != "" {
		return
	}
	id := o.row.S.ID
	switch {
	case errors.Is(msg.Err, client.ErrNoDaemon):
	case msg.Err != nil, slices.ContainsFunc(msg.List, func(s client.Session) bool { return s.ID == id }):
		return
	}
	o.gone, o.ask = true, nil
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
	case key.Matches(msg, k.Done), key.Matches(msg, k.Close):
		o.closed = true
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
	failed := func(err error) tea.Msg {
		return sessionsMoveSaid(o, toastMsg{Text: name + " was not moved: " + err.Error(), Level: levelErr})
	}
	if c := o.row.C; c != nil {
		n := NewSession{Account: id, Resume: c.ID, Cwd: c.Dir, Cols: cols, Rows: rows}
		store := b.Defaults().Store
		return o.e.callOr(sessionsMoveCreate, func(ctx context.Context) tea.Msg {
			s, started, err := b.Create(ctx, n)
			if err != nil {
				return failed(err)
			}
			msgs := []tea.Msg{sessionChangedMsg{Session: s, Attach: true, Said: said}}
			if started {
				msgs = append(msgs, toastMsg{Text: "started the rota daemon for " + store +
					" (control socket only; rota serve stop ends it)", Level: levelInfo})
			}
			return sessionsMoveSaid(o, msgs...)
		}, failed, nil)
	}
	sid := o.row.S.ID
	return o.e.callOr(sessionsMoveWait, func(ctx context.Context) tea.Msg {
		s, err := b.Move(ctx, sid, id, confirm, cols, rows)
		var no *client.Refusal
		switch {
		case !confirm && errors.As(err, &no) && no.Reason == "confirm":
			return sessionsMoveMsg{o: o, ask: no}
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
	lines := append(editWrap(th.Title, "Move "+o.name+" to another account", w-1), "")
	at := len(lines)
	choices := o.choices()
	if len(choices) == 0 {
		lines = append(lines, th.Muted.Render(sessionsViewFit("no other "+clean(o.provider)+" account", w)))
	} else {
		cols := sessionsMoveLayout(w)
		lines = append(lines, th.Muted.Render(sessionsMoveHeader(cols)))
		now := o.e.now()
		for _, a := range choices {
			if a.ID == o.sel {
				at = len(lines)
			}
			lines = append(lines, o.line(cols, a, a.ID == o.sel, now))
		}
	}
	switch {
	case o.moving != "":
		lines = append(lines, "", th.Muted.Render(sessionsViewFit(o.moving, w)))
	case o.row.C != nil && o.sel != 0:
		// The TUI cannot tell organizations apart, so it says the thinking
		// cost itself before a conversation moves (R12).
		say := "rota cannot tell whether #" + strconv.Itoa(o.sel) + " is in the same organization: " + holdwire.MoveThinking
		lines = append(append(lines, ""), editWrap(th.Warn, say, w-1)...)
	}
	return editCut(lines, h, at, at)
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

// sessionsMoveOver is an account whose deciding window (R9) is at or over
// its threshold.
func sessionsMoveOver(a wire.Account) bool {
	w, ok := deciding(a)
	return ok && level(w.Percent, a.Threshold) == lvOver
}

// offerMoves offers m once for each account that went from below its
// threshold to at or over it between two listings while a live session m
// can move runs on it (R31), and marks it over. An account back below, or
// gone, is unmarked, and offers again when it next crosses. A watch
// principal, who cannot move anything, is marked but offered nothing.
func (t *sessionsTab) offerMoves(before, after Listing) tea.Cmd {
	var cmds []tea.Cmd
	for id := range t.over {
		if !slices.ContainsFunc(after.Accounts, func(a wire.Account) bool { return a.ID == id }) {
			delete(t.over, id)
		}
	}
	for _, a := range after.Accounts {
		if !sessionsMoveOver(a) {
			delete(t.over, a.ID)
			continue
		}
		i := slices.IndexFunc(before.Accounts, func(b wire.Account) bool { return b.ID == a.ID })
		if t.over[a.ID] || i < 0 || sessionsMoveOver(before.Accounts[i]) {
			continue
		}
		var names []string
		for _, s := range t.list {
			if s.Account == a.ID && sessionsLive(s) && sessionsMoves(sessRow{S: &s}) {
				names = append(names, sessionsName(s))
			}
		}
		if len(names) == 0 {
			continue
		}
		t.over[a.ID] = true
		if t.e.control() {
			cmds = append(cmds, toast(levelWarn, "#%d %s is over its %d%%: m moves %s to another account",
				a.ID, accountsLabel(a), barsThreshold(a.Threshold), strings.Join(names, " or ")))
		}
	}
	return tea.Batch(cmds...)
}
