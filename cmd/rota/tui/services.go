package tui

// The Services tab (phase 4): the daemon, its addresses, who is attached,
// the event sinks and the audit tail; and, from one place, the keys that
// start, stop, install, edit, invite and test. The state is read through
// Options.Services; who is attached comes from the Sessions tab's poll.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// How often the daemon's state is read: while the tab is shown, and while
// it is not (R14).
const (
	servicesEvery       = 5 * time.Second
	servicesEveryHidden = 30 * time.Second
)

// The calls' deadlines (R27): `rota serve stop` waits up to a minute, an
// invite is one request, and a sink's test waits servicesTestWithin for
// its answer, which the TUI outwaits.
const (
	servicesActWait    = 70 * time.Second
	servicesInviteWait = 10 * time.Second
	servicesTestWithin = 15 * time.Second
	// servicesInviteFor is how long an invite asked for here lasts.
	servicesInviteFor = 10 * time.Minute
)

// servicesTestWait is the sink test's own deadline, which a test shortens.
var servicesTestWait = 20 * time.Second

// servicesKeys are the Services tab's keys. All but Up and Down are gated:
// a watch principal is offered none of them.
type servicesKeys struct{ Up, Down, Daemon, Unit, Edit, Invite, Copy, Test key.Binding }

func servicesTabKeys() servicesKeys {
	return servicesKeys{
		Up:     key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "previous sink")),
		Down:   key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "next sink")),
		Daemon: key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start or stop the daemon")),
		Unit:   key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "install or remove the service unit")),
		Edit:   key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "edit server.toml")),
		Invite: key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "invite")),
		Copy:   key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy the invite")),
		Test:   key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "test the sink")),
	}
}

// What the tab's calls answer.
type (
	// serviceMsg is the daemon's state as read, or why it could not be.
	serviceMsg struct {
		Service Service
		Err     error
	}
	// actedMsg is how `rota serve <Act>` ended: what it said last, or why
	// it failed.
	actedMsg struct {
		Act, Said string
		Err       error
	}
	// invitedMsg is an invite asked for, or why there is none.
	invitedMsg struct {
		Invite Invite
		Err    error
	}
	// testedMsg is how the sinks took a test sent to Sink, or Left when
	// the tab was left before they said, which ended the wait.
	testedMsg struct {
		Sink     string
		Outcomes []SinkOutcome
		Err      error
		Left     bool
	}
)

// servicesPollMsg is the read timer's firing, for the timer of gen: a
// timer set before the tab was last shown or hidden is let go.
type servicesPollMsg struct{ gen int }

// servicesEditedMsg is the editor handed the terminal ending: how, and
// the last line it wrote to stderr.
type servicesEditedMsg struct {
	Err  error
	Last string
}

// servicesViewer is one person attached to a live session, as the
// Viewers section draws them.
type servicesViewer struct {
	Session, Name, Role string
	Keyboard            bool
}

// servicesTab is the Services tab.
type servicesTab struct {
	e    *env
	keys servicesKeys

	// svc is the daemon's state as last read, and text the same with every
	// text in it cleaned, once per read, which is what View draws; svc's
	// own sink names select and test. read says one has been. failed is
	// why the last read failed, until one succeeds, and failedText that,
	// cleaned.
	svc, text  Service
	read       bool
	failed     error
	failedText string
	// asking says a read is out, and again that another is wanted once it
	// is back. parked counts the reads answered for and still running
	// (env.callOr).
	asking, again bool
	parked        atomic.Int32
	// started says a place has been heard, shown that this tab is the one
	// shown, and gen counts the changes between the two, which the read
	// timer is set for.
	started, shown bool
	gen            int

	// viewers is who is attached, from the latest poll of the sessions;
	// polled says one has come, and polledErr why it failed, if it did.
	viewers   []servicesViewer
	polled    bool
	polledErr error
	// sink is the selected sink's name, and sinkAt the sink drawn on each
	// row of the last View, "" where none is, which a click is read against.
	sink   string
	sinkAt []string

	// acting is the `rota serve` act that runs, "" for none; inviting and
	// testing say an invite or a test is out. The invite itself is shown
	// only in its overlay, and leaves nothing behind on the tab.
	acting            string
	inviting, testing bool
	// untest ends the wait of the test that is out, when the tab is left
	// or the program ends; nil when none is.
	untest context.CancelFunc
}

// newServices makes the Services tab, at place 40.
func newServices(e *env) tab {
	return &servicesTab{e: e, keys: servicesTabKeys()}
}

func (t *servicesTab) Title() string           { return "Services" }
func (t *servicesTab) Typing() bool            { return false }
func (t *servicesTab) Leave(context.Context)   { t.stopTest() }
func (t *servicesTab) backend() ServiceBackend { return t.e.o.Services }

// stopTest ends the wait for the test that is out, if one is; the daemon
// may still send the test.
func (t *servicesTab) stopTest() {
	if t.untest != nil {
		t.untest()
		t.untest = nil
	}
}

// Busy is what quitting would cut short: a `rota serve` act that runs.
func (t *servicesTab) Busy() string {
	if t.acting == "" {
		return ""
	}
	return "rota serve " + t.acting + " is running"
}

func (t *servicesTab) Update(msg tea.Msg) (tab, tea.Cmd) {
	if t.backend() == nil {
		return t, nil
	}
	switch msg := msg.(type) {
	case shownMsg:
		return t, t.showing(msg.Place)
	case servicesPollMsg:
		if msg.gen != t.gen {
			return t, nil
		}
		return t, tea.Batch(t.pollIn(), t.ask())
	case serviceMsg:
		return t, t.got(msg)
	case sessionsMsg:
		t.viewers, t.polled, t.polledErr = servicesViewersOf(msg), true, msg.Err
	case actedMsg:
		return t, t.acted(msg)
	case invitedMsg:
		return t, t.invited(msg)
	case testedMsg:
		return t, t.tested(msg)
	case servicesEditedMsg:
		return t, t.edited(msg)
	case tea.KeyPressMsg:
		return t, t.key(msg)
	case tea.MouseClickMsg:
		if m := msg.Mouse(); m.Button == tea.MouseLeft && m.Y >= 0 && m.Y < len(t.sinkAt) && t.sinkAt[m.Y] != "" {
			t.sink = t.sinkAt[m.Y]
		}
	case tea.MouseWheelMsg:
		switch msg.Mouse().Button {
		case tea.MouseWheelUp:
			t.step(-1)
		case tea.MouseWheelDown:
			t.step(1)
		}
	}
	return t, nil
}

// showing hears which tab is shown. The state is read at once when this
// one is, and the timer is set again for the new rate whenever it changes.
func (t *servicesTab) showing(place int) tea.Cmd {
	shown := place == tabsServices
	if t.started && shown == t.shown {
		return nil
	}
	t.started, t.shown = true, shown
	t.gen++
	if !shown {
		t.stopTest()
		return t.pollIn()
	}
	return tea.Batch(t.pollIn(), t.ask())
}

func (t *servicesTab) pollIn() tea.Cmd {
	gen, every := t.gen, servicesEveryHidden
	if t.shown {
		every = servicesEvery
	}
	return t.e.tick(every, func(time.Time) tea.Msg { return servicesPollMsg{gen: gen} })
}

// ask reads the daemon's state, unless a read is out: then it is read
// again once that one is back.
func (t *servicesTab) ask() tea.Cmd {
	if t.asking || t.parked.Load() > 0 {
		t.again = true
		return nil
	}
	t.asking, t.again = true, false
	sv := t.backend()
	return t.e.callOr(envCallTimeout, func(ctx context.Context) tea.Msg {
		s, err := sv.Service(ctx)
		return serviceMsg{Service: s, Err: err}
	}, func(err error) tea.Msg { return serviceMsg{Err: err} }, &t.parked)
}

func (t *servicesTab) got(msg serviceMsg) tea.Cmd {
	t.asking = false
	if msg.Err != nil {
		t.failed, t.failedText = msg.Err, clean(msg.Err.Error())
	} else {
		t.svc, t.text, t.read, t.failed, t.failedText = msg.Service, servicesCleaned(msg.Service), true, nil, ""
		t.follow()
	}
	if t.again {
		return t.ask()
	}
	return nil
}

// servicesCleaned is s with every text in it cleaned, for View: each is
// cleaned once per read, not at every step of the layout.
func servicesCleaned(s Service) Service {
	c := s
	for _, p := range []*string{&c.Version, &c.Store, &c.Ctl, &c.Log, &c.Config, &c.Unit, &c.HTTP, &c.SSH, &c.SSHKey, &c.Host, &c.Err} {
		*p = clean(*p)
	}
	c.Sinks = make([]Sink, len(s.Sinks))
	for i, k := range s.Sinks {
		for _, p := range []*string{&k.Name, &k.Type, &k.Target, &k.State, &k.LastError, &k.LastTest} {
			*p = clean(*p)
		}
		c.Sinks[i] = k
	}
	c.Audit = make([]AuditLine, len(s.Audit))
	for i, a := range s.Audit {
		c.Audit[i] = AuditLine{At: a.At, Text: clean(a.Text)}
	}
	return c
}

// follow keeps the selected sink by its name, or selects the first.
func (t *servicesTab) follow() {
	if slices.ContainsFunc(t.svc.Sinks, func(s Sink) bool { return s.Name == t.sink }) {
		return
	}
	t.sink = ""
	if len(t.svc.Sinks) > 0 {
		t.sink = t.svc.Sinks[0].Name
	}
}

// selected is the selected sink's row, or -1.
func (t *servicesTab) selected() int {
	return slices.IndexFunc(t.svc.Sinks, func(s Sink) bool { return s.Name == t.sink })
}

func (t *servicesTab) step(d int) {
	if n := len(t.svc.Sinks); n > 0 {
		t.sink = t.svc.Sinks[min(max(t.selected()+d, 0), n-1)].Name
	}
}

// servicesViewersOf is everyone attached to a live session, the one at
// the keyboard said so. A stopped session's list is not. Their words are
// cleaned here, once per poll, for View to draw.
func servicesViewersOf(msg sessionsMsg) []servicesViewer {
	if msg.Err != nil {
		return nil
	}
	var out []servicesViewer
	for _, s := range msg.List {
		if s.State != "live" {
			continue
		}
		name, marked := clean(servicesSession(s)), false
		for _, v := range s.Viewers {
			kb := !marked && s.Holder != "" && v.Name == s.Holder
			marked = marked || kb
			out = append(out, servicesViewer{Session: name, Name: clean(v.Name), Role: clean(v.Role), Keyboard: kb})
		}
	}
	return out
}

// servicesSession is how a session is named: its name, its label, or the
// start of its id.
func servicesSession(s client.Session) string {
	for _, n := range []string{s.Name, s.Label} {
		if n = strings.TrimSpace(n); n != "" {
			return n
		}
	}
	id := []rune(s.ID)
	return string(id[:min(len(id), 8)])
}

// can says this principal may act on the daemon from here: a control one,
// on the daemon's own machine.
func (t *servicesTab) can() bool { return t.e.control() && t.read && t.svc.Local }

// arm sets each key: gated for the principal, then off where it means
// nothing now. Over SSH s, i and e are not offered (R19), v not where the
// daemon serves no web page, and t not while it is stopped, since only a
// running daemon sends a test. c is the invite overlay's alone: the link
// is a secret, shown and copied only while that is open.
func (t *servicesTab) arm() {
	k := &t.keys
	t.e.gate(&k.Daemon, &k.Unit, &k.Edit, &k.Invite, &k.Test)
	off := func(b *key.Binding, on bool) {
		if !on {
			b.SetEnabled(false)
		}
	}
	off(&k.Daemon, t.can() && t.acting == "")
	off(&k.Unit, t.can() && t.acting == "" && t.svc.Unit != "")
	off(&k.Edit, t.can())
	off(&k.Invite, t.read && t.svc.HTTP != "" && !t.inviting)
	k.Copy.SetEnabled(false)
	off(&k.Test, t.svc.Running && t.selected() >= 0 && !t.testing)
	k.Up.SetEnabled(len(t.svc.Sinks) > 0)
	k.Down.SetEnabled(len(t.svc.Sinks) > 0)
	if t.svc.Running {
		k.Daemon.SetHelp("s", "stop the daemon")
	} else {
		k.Daemon.SetHelp("s", "start the daemon")
	}
	if t.svc.Installed {
		k.Unit.SetHelp("i", "uninstall the service unit")
	} else {
		k.Unit.SetHelp("i", "install the service unit")
	}
}

// Keys are the keys the tab takes now, the actions first.
func (t *servicesTab) Keys() []key.Binding {
	if t.backend() == nil {
		return nil
	}
	t.arm()
	k := t.keys
	var out []key.Binding
	for _, b := range []key.Binding{k.Daemon, k.Unit, k.Edit, k.Invite, k.Test, k.Up, k.Down} {
		if b.Enabled() {
			out = append(out, b)
		}
	}
	return out
}

func (t *servicesTab) key(msg tea.KeyPressMsg) tea.Cmd {
	t.arm()
	k := &t.keys
	switch {
	case key.Matches(msg, k.Up):
		t.step(-1)
	case key.Matches(msg, k.Down):
		t.step(1)
	case key.Matches(msg, k.Daemon):
		if t.svc.Running {
			return t.e.open(newConfirm(t.e, "Stop the rota daemon?",
				"Its sessions go on running; the next start takes them up.",
				func() tea.Cmd { return t.act("stop") }))
		}
		return t.act("start")
	case key.Matches(msg, k.Unit):
		if t.svc.Installed {
			return t.e.open(newConfirm(t.e, "Remove the rota service unit?",
				"The daemon stops; its sessions go on.",
				func() tea.Cmd { return t.act("uninstall") }))
		}
		return t.act("install")
	case key.Matches(msg, k.Edit):
		return t.edit()
	case key.Matches(msg, k.Invite):
		return t.askInvite()
	case key.Matches(msg, k.Test):
		return t.test()
	}
	return nil
}

// act runs `rota serve <a>`, one at a time.
func (t *servicesTab) act(a string) tea.Cmd {
	if t.acting != "" {
		return toast(levelWarn, "%s", t.Busy())
	}
	t.acting = a
	sv := t.backend()
	return t.e.callOr(servicesActWait, func(ctx context.Context) tea.Msg {
		said, err := sv.Act(ctx, a)
		return actedMsg{Act: a, Said: said, Err: err}
	}, func(err error) tea.Msg { return actedMsg{Act: a, Err: err} }, nil)
}

// acted says how an act ended, in its last line, and reads the state again.
func (t *servicesTab) acted(msg actedMsg) tea.Cmd {
	if msg.Act == t.acting {
		t.acting = ""
	}
	var said tea.Cmd
	switch last := servicesLast(msg.Said); {
	case msg.Err != nil:
		said = toast(levelErr, "rota serve %s failed: %v", msg.Act, msg.Err)
	case last != "":
		said = toast(levelInfo, "%s", last)
	default:
		said = toast(levelInfo, "rota serve %s is done", msg.Act)
	}
	return tea.Batch(said, t.ask())
}

// servicesLast is the last line of s that is not blank once cleaned, so a
// last line of escape sequences alone does not leave the answer unsaid.
func servicesLast(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(clean(lines[i])); l != "" {
			return l
		}
	}
	return ""
}

// edit hands the terminal to the editor on server.toml. The editor is
// made inside the command, since making it may look on disk, and one that
// is nil is said, not handed over.
func (t *servicesTab) edit() tea.Cmd {
	sv := t.backend()
	return func() tea.Msg {
		c := sv.Edit()
		if c == nil {
			return toastMsg{Text: "server.toml cannot be edited from here: there is no terminal to hand over", Level: levelWarn}
		}
		tl := execTail(c)
		return handOff(tl, func(err error) tea.Msg { return servicesEditedMsg{Err: err, Last: tl.Last()} })()
	}
}

// edited says how the editor ended, and what an edit takes to be read
// (R24).
func (t *servicesTab) edited(msg servicesEditedMsg) tea.Cmd {
	if msg.Err != nil {
		why := msg.Last
		if why == "" {
			why = msg.Err.Error()
		}
		return tea.Batch(toast(levelErr, "the editor failed: %s", why), t.ask())
	}
	return tea.Batch(toast(levelInfo, "server.toml is read when the daemon starts: s stops it, and s again starts it"), t.ask())
}

// askInvite asks for an invite that lasts ten minutes.
func (t *servicesTab) askInvite() tea.Cmd {
	t.inviting = true
	sv := t.backend()
	return t.e.callOr(servicesInviteWait, func(ctx context.Context) tea.Msg {
		inv, err := sv.Invite(ctx, servicesInviteFor)
		return invitedMsg{Invite: inv, Err: err}
	}, func(err error) tea.Msg { return invitedMsg{Err: err} }, nil)
}

// invited shows an invite, or says why there is none.
func (t *servicesTab) invited(msg invitedMsg) tea.Cmd {
	t.inviting = false
	if msg.Err != nil {
		return toast(levelErr, "no invite: %v", msg.Err)
	}
	return t.e.open(servicesInviteOpen(t.e, msg.Invite))
}

// servicesCopy puts an invite's link on the clipboard, and says so.
func servicesCopy(url string) tea.Cmd {
	return tea.Batch(copyText(url), toast(levelInfo, "the invite link was sent to your terminal's clipboard"))
}

// test sends a test event to the selected sink.
func (t *servicesTab) test() tea.Cmd {
	i := t.selected()
	if i < 0 {
		return nil
	}
	t.testing = true
	sv, sink := t.backend(), t.svc.Sinks[i].Name
	here, untest := context.WithCancel(t.e.ctx)
	t.untest = untest
	return t.e.callOr(servicesTestWait, func(ctx context.Context) tea.Msg {
		defer untest()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(here, cancel)()
		outs, err := sv.TestSink(ctx, sink)
		if here.Err() != nil {
			return testedMsg{Sink: sink, Left: true}
		}
		return testedMsg{Sink: sink, Outcomes: outs, Err: err}
	}, func(err error) tea.Msg { return testedMsg{Sink: sink, Err: err} }, nil)
}

// tested says how each sink took the test, at the worst level among them,
// and reads the state again. A test its deadline cut may well have been
// sent, so it is said as late; any other failure, a crash among them, is
// said as what it was. A test whose tab was left is said not at all,
// though the daemon may still send it.
func (t *servicesTab) tested(msg testedMsg) tea.Cmd {
	t.testing, t.untest = false, nil
	switch {
	case msg.Left:
		return nil
	case errors.Is(msg.Err, context.DeadlineExceeded):
		return tea.Batch(toast(levelWarn, "the test of %s did not finish in %s; the sink's state says how it went", msg.Sink, servicesTestWait), t.ask())
	case msg.Err != nil:
		return tea.Batch(toast(levelErr, "the test of %s failed: %v", msg.Sink, msg.Err), t.ask())
	}
	level, said := levelInfo, []string{}
	for _, o := range msg.Outcomes {
		switch {
		case !o.Answered:
			level = max(level, levelWarn)
			said = append(said, o.Sink+": no answer within "+servicesTestWithin.String())
		case !o.OK:
			level = levelErr
			said = append(said, o.Sink+": the test failed: "+o.Error)
		default:
			said = append(said, o.Sink+": the test was delivered")
		}
	}
	if len(said) == 0 {
		said = append(said, "no sink took the test")
		level = levelWarn
	}
	return tea.Batch(toast(level, "%s", strings.Join(said, "; ")), t.ask())
}
