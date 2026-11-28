package tui

// n's form in the Sessions tab (R16, R17): a new held session on an
// account or the rotation's choice, in a folder, with a name, in a
// worktree of Claude Code's or with Remote Control where those are taken.
// It says whose environment the session starts with, and on a success the
// tab attaches to it at once (R15). Its drawing is in sessions_new_view.go.

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// The form's limits and words. sessionsNewWait is a create's deadline
// (R27), which may start the daemon first.
const (
	sessionsNewWait        = 60 * time.Second
	sessionsNewFolderLimit = 4096
	sessionsNewNameLimit   = 256

	sessionsNewNoWorktree   = "a worktree is Claude Code's: choose a claude account"
	sessionsNewWorktreeNote = "Claude Code makes a git worktree for the session; files git ignores, such as .env, are not in it."
	sessionsNewOwnEnv       = "It starts with this terminal's environment."
)

// sessionsNewBindings are the form's keys: tab and shift+tab move between
// the fields, ← and → choose the account, space switches a switch, enter
// starts on Start and goes to the next field elsewhere, and esc cancels.
type sessionsNewBindings struct {
	Next, Prev, Left, Right, Toggle, Start, Enter, Cancel key.Binding
}

func sessionsNewKeys() sessionsNewBindings {
	return sessionsNewBindings{
		Next:   key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "next")),
		Prev:   key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("⇧tab", "back")),
		Left:   key.NewBinding(key.WithKeys("left"), key.WithHelp("←/→", "account")),
		Right:  key.NewBinding(key.WithKeys("right")),
		Toggle: key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "switch")),
		Start:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "start")),
		Enter:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "next")),
		Cancel: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	}
}

// sessionsNewField is a field of the form, in the order drawn.
type sessionsNewField int

const (
	sessionsNewAccount sessionsNewField = iota
	sessionsNewFolder
	sessionsNewName
	sessionsNewWorktree
	sessionsNewRemote
	sessionsNewStart
	sessionsNewFields
)

// sessionsNewChoice is one account the form offers: 0 is the rotation's
// choice. why says why it cannot be chosen now, "" when it can.
type sessionsNewChoice struct {
	id   int
	acct wire.Account
	why  string
}

// sessionsNewForm is n's form.
type sessionsNewForm struct {
	e    *env
	keys sessionsNewBindings
	def  Defaults
	// live is the live sessions, as the tab listed them and each poll
	// since: what makes an exclusive account busy.
	live []client.Session

	at      sessionsNewField
	account int // the one chosen, 0 for the rotation's choice
	folder  textinput.Model
	name    textinput.Model
	// filled is what the folder was last filled with: while it still
	// reads that, choosing another account fills in that one's.
	filled           string
	worktree, remote bool

	// err is a refusal, or why the chosen account cannot start one, said
	// beside Start. starting says a create is out.
	err              string
	starting, closed bool
}

// sessionsNewDoneMsg is how form's create ended.
type sessionsNewDoneMsg struct {
	form    *sessionsNewForm
	s       client.Session
	started bool
	err     error
}

// newSessionForm is n's form, a new session; live are the sessions listed
// now. A principal that may not start one, or a TUI with no held sessions,
// gets none.
func newSessionForm(e *env, live []client.Session) overlay {
	if e.o.Sessions == nil || !e.control() {
		return overlayClosed()
	}
	f := &sessionsNewForm{e: e, keys: sessionsNewKeys(), def: e.o.Sessions.Defaults(),
		live: sessionsNewLive(live), folder: newInput(e.th), name: newInput(e.th)}
	f.folder.CharLimit, f.name.CharLimit = sessionsNewFolderLimit, sessionsNewNameLimit
	f.refill()
	f.focus(sessionsNewAccount)
	return f
}

// sessionsNewLive is the sessions of list that are live.
func sessionsNewLive(list []client.Session) []client.Session {
	return slices.DeleteFunc(slices.Clone(list), func(s client.Session) bool { return !sessionsLive(s) })
}

func (f *sessionsNewForm) About() (string, int) { return "new session", 0 }
func (f *sessionsNewForm) Closed() bool         { return f.closed }

func (f *sessionsNewForm) Typing() bool {
	return !f.starting && (f.at == sessionsNewFolder || f.at == sessionsNewName)
}

// choices is the rotation's choice, then every account in listing order,
// each with why it cannot be chosen.
func (f *sessionsNewForm) choices() []sessionsNewChoice {
	out := []sessionsNewChoice{{}}
	for _, a := range f.e.list.Accounts {
		out = append(out, sessionsNewChoice{id: a.ID, acct: a, why: f.why(a)})
	}
	return out
}

// why is why a cannot be chosen (R17): a dead account, by its state; a
// codex, grok or kimi account a live held session runs on, by that
// session; "" for any other.
func (f *sessionsNewForm) why(a wire.Account) string {
	if a.Status == rota.StatusReauth {
		return "dead"
	}
	if rota.Flavor(a.Provider) == "claude" {
		return ""
	}
	for _, s := range f.live {
		if s.Account == a.ID {
			return "busy: held by session " + sessionsName(s)
		}
	}
	return ""
}

// chosen is the account chosen by id, and whether it is listed.
func (f *sessionsNewForm) chosen() (wire.Account, bool) {
	for _, a := range f.e.list.Accounts {
		if a.ID == f.account && f.account != 0 {
			return a, true
		}
	}
	return wire.Account{}, false
}

// claudeByID says a claude account is chosen by its id: the only choice a
// worktree is offered for.
func (f *sessionsNewForm) claudeByID() bool {
	a, ok := f.chosen()
	return ok && rota.Flavor(a.Provider) == "claude"
}

// remoteShown says Remote Control is offered: where it may be asked for
// (over the control socket), for the rotation's choice or a claude
// account.
func (f *sessionsNewForm) remoteShown() bool {
	return f.def.RemoteControl && (f.account == 0 || f.claudeByID())
}

// can says field fd takes focus: Remote Control only where it is shown,
// and the worktree only where it is offered.
func (f *sessionsNewForm) can(fd sessionsNewField) bool {
	switch fd {
	case sessionsNewWorktree:
		return f.claudeByID()
	case sessionsNewRemote:
		return f.remoteShown()
	}
	return true
}

func (f *sessionsNewForm) focus(fd sessionsNewField) {
	f.at = fd
	f.folder.Blur()
	f.name.Blur()
	switch fd {
	case sessionsNewFolder:
		_ = f.folder.Focus()
	case sessionsNewName:
		_ = f.name.Focus()
	}
}

// move gives focus to the next field that takes it, d fields on, round.
func (f *sessionsNewForm) move(d int) {
	n := int(sessionsNewFields)
	for i, s := 0, int(f.at); i < n; i++ {
		if s = (s + d + n) % n; f.can(sessionsNewField(s)) {
			f.focus(sessionsNewField(s))
			return
		}
	}
}

// pick chooses the next account d places on that can be chosen, stopping
// at either end, and fills in its folder.
func (f *sessionsNewForm) pick(d int) {
	cs := f.choices()
	i := slices.IndexFunc(cs, func(c sessionsNewChoice) bool { return c.id == f.account })
	for j := i + d; i >= 0 && j >= 0 && j < len(cs); j += d {
		if cs[j].why == "" {
			f.account = cs[j].id
			f.err = ""
			f.refill()
			return
		}
	}
}

// home is the folder the choice starts in when none is typed: the chosen
// account's, or for the rotation's choice the account it would spend
// next, when that account has one; else the daemon's default.
func (f *sessionsNewForm) home() string {
	id := f.account
	if id == 0 {
		id = f.e.list.Default
	}
	for _, a := range f.e.list.Accounts {
		if a.ID == id && a.Cwd != "" {
			return a.Cwd
		}
	}
	return f.def.Cwd
}

// refill puts the choice's folder in the field, unless something else
// was typed there.
func (f *sessionsNewForm) refill() {
	if f.folder.Value() != f.filled {
		return
	}
	f.filled = f.home()
	f.folder.SetValue(f.filled)
	f.folder.CursorEnd()
}

// listed takes a new listing: a chosen account that is gone leaves the
// rotation's choice chosen, and says so beside Start; the folder follows
// the choice while it was not typed over; and focus leaves a field that no
// longer takes it.
func (f *sessionsNewForm) listed() {
	if _, ok := f.chosen(); f.account != 0 && !ok {
		f.err = editGone(f.account)
		f.account = 0
	}
	f.refill()
	if !f.can(f.at) {
		f.move(1)
	}
}

// arm sets which keys work as the form stands.
func (f *sessionsNewForm) arm() {
	k, on := &f.keys, !f.starting
	for _, b := range []*key.Binding{&k.Next, &k.Prev, &k.Cancel} {
		b.SetEnabled(on)
	}
	k.Left.SetEnabled(on && f.at == sessionsNewAccount)
	k.Right.SetEnabled(on && f.at == sessionsNewAccount)
	k.Toggle.SetEnabled(on && (f.at == sessionsNewWorktree || f.at == sessionsNewRemote))
	k.Start.SetEnabled(on && f.at == sessionsNewStart)
	k.Enter.SetEnabled(on && f.at != sessionsNewStart)
}

func (f *sessionsNewForm) Keys() []key.Binding {
	f.arm()
	k := f.keys
	return editOn(k.Start, k.Enter, k.Left, k.Right, k.Toggle, k.Next, k.Prev, k.Cancel)
}

func (f *sessionsNewForm) Update(msg tea.Msg) (overlay, tea.Cmd) {
	switch msg := msg.(type) {
	case sessionsNewDoneMsg:
		if msg.form == f {
			return f, f.done(msg)
		}
	case listingMsg:
		// The shell has put the listing in env already.
		if msg.Err == nil {
			f.listed()
		}
	case sessionsMsg:
		switch {
		case errors.Is(msg.Err, client.ErrNoDaemon):
			f.live = nil
		case msg.Err == nil:
			f.live = sessionsNewLive(msg.List)
		}
	case tea.KeyPressMsg:
		return f, f.key(msg)
	case tea.PasteMsg:
		if in := f.input(); in != nil && f.Typing() {
			*in, _ = in.Update(msg)
		}
	}
	return f, nil
}

// input is the text field with focus, or nil.
func (f *sessionsNewForm) input() *textinput.Model {
	switch f.at {
	case sessionsNewFolder:
		return &f.folder
	case sessionsNewName:
		return &f.name
	}
	return nil
}

func (f *sessionsNewForm) key(msg tea.KeyPressMsg) tea.Cmd {
	f.arm()
	k := &f.keys
	switch {
	case f.starting:
	case key.Matches(msg, k.Cancel):
		f.closed = true
	case key.Matches(msg, k.Next), key.Matches(msg, k.Enter):
		f.move(1)
	case key.Matches(msg, k.Prev):
		f.move(-1)
	case key.Matches(msg, k.Left):
		f.pick(-1)
	case key.Matches(msg, k.Right):
		f.pick(1)
	case key.Matches(msg, k.Toggle):
		if f.at == sessionsNewWorktree {
			f.worktree = !f.worktree
		} else {
			f.remote = !f.remote
		}
	case key.Matches(msg, k.Start):
		return f.start()
	default:
		if in := f.input(); in != nil {
			*in, _ = in.Update(msg)
		}
	}
	return nil
}

// start asks for the session as the form stands, at this TUI's own size.
// A worktree and Remote Control go only where they are offered, whatever
// their switches read.
func (f *sessionsNewForm) start() tea.Cmd {
	f.err = ""
	if f.account != 0 {
		a, ok := f.chosen()
		switch why := f.why(a); {
		case !ok:
			f.err = editGone(f.account)
			return nil
		case why != "":
			f.err = "#" + strconv.Itoa(a.ID) + " " + accountsLabel(a) + " is " + why + "; choose another account"
			return nil
		}
	}
	n := NewSession{
		Account:       f.account,
		Cwd:           strings.TrimSpace(f.folder.Value()),
		Label:         strings.TrimSpace(f.name.Value()),
		Worktree:      f.worktree && f.claudeByID(),
		RemoteControl: f.remote && f.remoteShown(),
		Cols:          f.e.width,
		Rows:          f.e.height,
	}
	f.starting = true
	b := f.e.o.Sessions
	return f.e.callOr(sessionsNewWait, func(ctx context.Context) tea.Msg {
		s, started, err := b.Create(ctx, n)
		return sessionsNewDoneMsg{form: f, s: s, started: started, err: err}
	}, func(err error) tea.Msg { return sessionsNewDoneMsg{form: f, err: err} }, nil)
}

// done is a create's end. A success closes the form, and the tab selects
// the session and attaches to it; a refusal is said beside Start, with
// every field kept. A daemon started for it is said either way.
func (f *sessionsNewForm) done(msg sessionsNewDoneMsg) tea.Cmd {
	f.starting = false
	said := ""
	if msg.started {
		said = sessionsNewStarted(f.def.Store)
	}
	if msg.err != nil {
		f.err = msg.err.Error()
		if said != "" {
			return toast(levelInfo, "%s", said)
		}
		return nil
	}
	f.closed = true
	s := msg.s
	return func() tea.Msg { return sessionChangedMsg{Session: s, Attach: true, Said: said} }
}

// sessionsNewStarted says a daemon was started for store.
func sessionsNewStarted(store string) string {
	if store = clean(store); store != "" {
		store = " for " + store
	}
	return "started the rota daemon" + store + " (control socket only; rota serve stop ends it)"
}
