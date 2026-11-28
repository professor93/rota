package tui

// How n's form (sessions_new.go) is drawn: a row per field, every
// account the form offers under the first, the notes under the folder and
// the worktree, and a refusal beside Start, each cleaned and fit to the
// width.

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"github.com/charmbracelet/x/ansi"
)

// The form's columns: the label after an indent and the focus mark, and
// the value after it.
const (
	sessionsNewIndent = 2
	sessionsNewLabelW = 15
	sessionsNewAt     = sessionsNewIndent + 2 + sessionsNewLabelW
)

var sessionsNewLabels = [...]string{"account", "folder", "name", "worktree", "remote control", "start"}

func (f *sessionsNewForm) View(w, h int) string {
	out := []string{f.e.th.Title.Render(sessionsViewFit("New session", w-1)), ""}
	hi, lo := 0, 0
	for fd := sessionsNewAccount; fd < sessionsNewFields; fd++ {
		if fd == sessionsNewRemote && !f.remoteShown() {
			continue
		}
		if fd == sessionsNewStart {
			out = append(out, "")
		}
		at := len(out)
		lines, keep := f.row(fd, w)
		out = append(out, lines...)
		switch {
		case fd != f.at:
		case keep >= 0:
			hi, lo = at+keep, at+keep
		default:
			hi, lo = at, len(out)-1
		}
	}
	for i, l := range out {
		out[i] = ansi.TruncateWc(l, w, "")
	}
	return editCut(out, h, hi, lo)
}

// row draws field fd: its label and its value, and under it what the
// field says. keep is the line of it that must show while it has focus,
// the account chosen, or -1 for all of it.
func (f *sessionsNewForm) row(fd sessionsNewField, w int) (lines []string, keep int) {
	th := f.e.th
	on := fd == f.at && !f.starting
	mark, style := "  ", th.Muted
	if on {
		mark, style = "> ", th.Accent
	}
	vw := max(w-sessionsNewAt-1, 1)
	var value, under []string
	keep = -1
	switch fd {
	case sessionsNewAccount:
		value, keep = f.accounts(on, vw)
	case sessionsNewFolder:
		value = []string{f.text(&f.folder, on, vw, "the daemon's own")}
		under = editWrap(th.Muted, f.whose(), vw)
	case sessionsNewName:
		value = []string{f.text(&f.name, on, vw, "none")}
	case sessionsNewWorktree:
		if !f.claudeByID() {
			value = editWrap(th.Faint, sessionsNewNoWorktree, vw)
			break
		}
		value = []string{th.Text.Render(sessionsViewFit(sessionsNewSwitch(f.worktree), vw))}
		under = editWrap(th.Muted, sessionsNewWorktreeNote, vw)
	case sessionsNewRemote:
		value = []string{th.Text.Render(sessionsViewFit(sessionsNewSwitch(f.remote), vw))}
	case sessionsNewStart:
		switch {
		case f.starting:
			value = editWrap(th.Muted, "starting…", vw)
		case f.err != "":
			value = editWrap(th.Over, f.err, vw)
		default:
			value = []string{""}
		}
	}
	pad := strings.Repeat(" ", sessionsNewAt)
	out := []string{strings.Repeat(" ", sessionsNewIndent) + mark + style.Render(fit(sessionsNewLabels[fd], sessionsNewLabelW)) + value[0]}
	for _, l := range append(value[1:], under...) {
		out = append(out, pad+l)
	}
	return out, keep
}

// accounts is a line per choice, the chosen one marked, and which line
// that is: the rotation's choice as auto (now #1 work@…), then each
// account with its provider, and one that cannot be chosen Faint, with
// why, on a line of its own when the two do not fit on one.
func (f *sessionsNewForm) accounts(on bool, w int) (out []string, chosen int) {
	th := f.e.th
	for _, c := range f.choices() {
		mark, style := "( ) ", th.Muted
		switch {
		case c.id == f.account && on:
			mark, style = "(*) ", th.Accent
		case c.id == f.account:
			mark, style = "(*) ", th.Text
		case c.why != "":
			style = th.Faint
		}
		if c.id == f.account {
			chosen = len(out)
		}
		say := mark + f.say(c)
		switch {
		case c.why == "":
		case textWidth(say+" · "+c.why) <= w:
			say += " · " + c.why
		default:
			out = append(out, style.Render(sessionsViewFit(say, w)))
			say = "    " + c.why
		}
		out = append(out, style.Render(sessionsViewFit(say, w)))
	}
	if f.gone() {
		// Still chosen, after the rest: start refuses it.
		a, _ := f.chosen()
		chosen = len(out)
		out = append(out, th.Over.Render(sessionsViewFit("(*) "+f.say(sessionsNewChoice{id: a.ID, acct: a})+" · gone", w)))
	}
	return out, chosen
}

// say is how a choice reads: auto, with the account the rotation would
// spend next; or #N label · provider.
func (f *sessionsNewForm) say(c sessionsNewChoice) string {
	if c.id != 0 {
		s := "#" + strconv.Itoa(c.id) + " " + accountsLabel(c.acct)
		if p := strings.TrimSpace(clean(c.acct.Provider)); p != "" {
			s += " · " + p
		}
		return s
	}
	next := f.e.list.Default
	if next == 0 {
		return "auto"
	}
	for _, a := range f.e.list.Accounts {
		if a.ID == next {
			return "auto (now #" + strconv.Itoa(next) + " " + accountsLabel(a) + ")"
		}
	}
	return "auto (now #" + strconv.Itoa(next) + ")"
}

// whose says whose environment the session starts with: this terminal's,
// or the daemon's on its host.
func (f *sessionsNewForm) whose() string {
	if f.def.OwnEnv {
		return sessionsNewOwnEnv
	}
	on := ""
	if host := strings.TrimSpace(clean(f.def.Host)); host != "" {
		on = " on " + host
	}
	return "It starts with the environment of the rota daemon" + on + ", not your shell's."
}

func sessionsNewSwitch(on bool) string {
	if on {
		return "[x] on"
	}
	return "[ ] off"
}

// text draws a field's text in w columns, cleaned, with the cursor where
// it stands while the field has focus: the text scrolls so the cursor
// shows. An empty field without focus reads empty, Faint.
func (f *sessionsNewForm) text(in *textinput.Model, on bool, w int, empty string) string {
	th := f.e.th
	v := clean(in.Value())
	if !on {
		if v == "" {
			return th.Faint.Render(sessionsViewFit(empty, w))
		}
		return th.Text.Render(sessionsViewFit(v, w))
	}
	runes := []rune(in.Value())
	at := min(textWidth(clean(string(runes[:min(in.Position(), len(runes))]))), textWidth(v))
	head, rest := editSplit(v, at)
	cur, tail := " ", ""
	if rest != "" {
		g, _ := ansi.FirstGraphemeCluster(rest, ansi.WcWidth)
		cur, tail = g, rest[len(g):]
	}
	if textWidth(cur) > w {
		cur, tail = " ", ""
	}
	for head != "" && textWidth(head)+textWidth(cur) > w {
		g, _ := ansi.FirstGraphemeCluster(head, ansi.WcWidth)
		head = head[len(g):]
	}
	if left := w - textWidth(head) - textWidth(cur); left > 0 && tail != "" {
		tail = sessionsViewFit(tail, left)
	} else {
		tail = ""
	}
	return th.Text.Render(head) + th.Selected.Render(cur) + th.Text.Render(tail)
}
