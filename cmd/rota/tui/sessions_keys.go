package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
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

// sessionsLeads says ⏎ resumes s: only an interrupted session leads with
// Resume (R5, spec section 13). An ended one that can be resumed offers r.
func sessionsLeads(s client.Session) bool { return s.State == "interrupted" && s.Resumable }

// sessionsMoves says a session's chat can be moved: a claude session on a
// known conversation (spec section 2), or a claude conversation.
func sessionsMoves(r sessRow) bool {
	if r.C != nil {
		return r.C.Provider == "claude"
	}
	return r.S.Provider == "claude" && r.S.Conversation != ""
}

// arm sets each key's state for the selected row and the principal: the
// changes gated, and each applied only where it means something (r on a
// stopped session that can be resumed or a claude conversation, s on a
// live one, x on a stopped one, m on a claude one on a known
// conversation). ⏎'s help says what it does on the row. With no session
// backend nothing is offered but moving the selection.
func (t *sessionsTab) arm() {
	k := &t.keys
	t.e.gate(&k.New, &k.Resume, &k.Move, &k.Stop, &k.Forget)
	ctl := t.e.control()
	r, ok := t.current()
	var live, stopped, conv bool
	switch {
	case ok && r.S != nil:
		live, stopped = sessionsLive(*r.S), !sessionsLive(*r.S)
	case ok:
		conv = r.C.Provider == "claude"
	}
	enter := "attach"
	switch {
	case live && !ctl:
		enter = "watch"
	case stopped && sessionsLeads(*r.S), conv:
		enter = "resume"
	case stopped && r.S.Resumable:
		enter = "r resumes"
	case stopped:
		enter = "why not"
	}
	k.Attach.SetHelp("⏎", enter)
	resuming := stopped && r.S.State == "resuming" // on its way back: no actions
	k.Attach.SetEnabled(live || ctl && (stopped && !resuming || conv))
	k.Watch.SetEnabled(live)
	k.Resume.SetEnabled(ctl && (stopped && r.S.Resumable || conv))
	k.Stop.SetEnabled(ctl && live)
	k.Forget.SetEnabled(ctl && stopped && !resuming)
	k.Move.SetEnabled(ctl && ok && !resuming && sessionsMoves(r))
	k.Copy.SetEnabled(ok && r.S != nil && sessionsFolder(*r.S) != "")
	if t.e.o.Sessions == nil {
		for _, b := range []*key.Binding{&k.Attach, &k.Watch, &k.New, &k.Resume, &k.Move, &k.Stop, &k.Forget, &k.Copy, &k.Filter} {
			b.SetEnabled(false)
		}
	} else {
		k.Filter.SetEnabled(true)
	}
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
		return t.enter(r)
	case key.Matches(msg, k.Resume):
		return t.do.resume(t, r)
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

// enter is ⏎: a live session is attached to (watching, for a watch
// principal); an interrupted one that can be resumed, and a claude
// conversation, are resumed. On an ended session that can be resumed it
// says r does it, and on any other stopped one why it cannot be.
func (t *sessionsTab) enter(r sessRow) tea.Cmd {
	switch {
	case r.C != nil && r.C.Provider == "claude":
		return t.do.resume(t, r)
	case r.C != nil:
		return nil
	case sessionsLive(*r.S):
		return t.do.attach(t, *r.S, !t.e.control())
	case sessionsLeads(*r.S):
		return t.do.resume(t, r)
	case r.S.Resumable:
		return toast(levelInfo, "r resumes %s", sessionsName(*r.S))
	}
	return toast(levelWarn, "%s cannot be resumed: %s", sessionsName(*r.S), sessionsWhyNot(*r.S))
}

// typed hands a key or a paste to the filter. A row the filter now hides
// gives the selection to the first it shows.
func (t *sessionsTab) typed(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.settle(-1)
	return cmd
}
