package tui

// How the Services tab draws: its five sections, top to bottom, and the
// invite it shows over the tabs.

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// A fact is drawn as the Accounts tab's details are: indented, its label
// in a column of its own, and its value after a gap, wrapped under itself.
const (
	servicesViewIndent = 2
	servicesViewLabel  = 14
	servicesViewGap    = 2
	servicesViewValue  = servicesViewIndent + servicesViewLabel + servicesViewGap
)

// servicesViewNone is what the tab says where there is no ServiceBackend.
func servicesViewNone() string {
	if runtime.GOOS == "windows" {
		return "held sessions and the rota daemon run on linux and macOS"
	}
	return "no rota daemon can be reached from here"
}

// View draws the Daemon, Addresses, Viewers, Sinks and Audit sections. The
// audit tail takes the rows the others leave, its newest lines kept.
func (t *servicesTab) View(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	th := t.e.th
	switch {
	case t.backend() == nil:
		return th.Muted.Render(servicesViewLine(servicesViewNone(), width))
	case !t.read && t.failed != nil:
		return strings.Join(servicesViewCut(servicesViewWrap(th.Over, "the daemon's state could not be read: "+clean(t.failed.Error()), width, 0), height), "\n")
	case !t.read:
		return th.Muted.Render(servicesViewLine("reading the daemon's state…", width))
	}
	t.arm()
	// Where the rows run short, the daemon's files are left out first, the
	// store's first and the config's last, so the audit keeps its heading
	// and a line.
	audit := t.auditLines(width)
	var lines []string
	for drop := 0; ; drop++ {
		lines = nil
		for _, part := range [][]string{t.daemonLines(width, drop), t.addressLines(width), t.viewerLines(width), t.sinkLines(width)} {
			lines = append(lines, part...)
		}
		if len(lines)+min(len(audit), 2) <= height || drop >= len(servicesViewFiles) {
			break
		}
	}
	if room := height - len(lines); room < len(audit) && t.svc.Local {
		// The heading, and the newest lines that fit under it.
		if room <= 1 {
			audit = audit[:max(room, 0)]
		} else {
			audit = append(audit[:1:1], audit[len(audit)-(room-1):]...)
		}
	}
	return strings.Join(servicesViewCut(append(lines, audit...), height), "\n")
}

// servicesViewFiles are the daemon's files the Daemon section names, in
// the order they are left out where the rows run short.
var servicesViewFiles = []string{"store", "control socket", "log", "config"}

// daemonLines are the Daemon section: whether it runs, where its files
// are, but the first drop of them, its unit and its sessions, and over SSH
// where its commands are run.
func (t *servicesTab) daemonLines(w, drop int) []string {
	th, s, now := t.e.th, t.svc, t.e.now()
	out := []string{servicesViewHead(th, "Daemon", w)}
	if s.Running {
		parts := []string{"● running"}
		if s.PID > 0 {
			parts = append(parts, "pid "+strconv.Itoa(s.PID))
		}
		if v := clean(s.Version); v != "" {
			parts = append(parts, "rota "+v)
		}
		if !s.Started.IsZero() {
			parts = append(parts, "since "+servicesViewClock(s.Started, now, t.e.o.Loc)+" ("+servicesViewSpan(now.Sub(s.Started))+")")
		}
		out = append(out, servicesViewWrap(th.Good, strings.Join(parts, " · "), w, servicesViewIndent)...)
	} else {
		say := "○ not running"
		if t.can() {
			say += " · s starts it"
		}
		out = append(out, servicesViewWrap(th.Muted, say, w, servicesViewIndent)...)
	}
	if t.acting != "" {
		out = append(out, servicesViewWrap(th.Warn, t.Busy()+"…", w, servicesViewIndent)...)
	}
	if t.failed != nil {
		out = append(out, servicesViewWrap(th.Over, "the daemon's state could not be read: "+clean(t.failed.Error()), w, servicesViewIndent)...)
	}
	if s.Err != "" {
		out = append(out, servicesViewWrap(th.Over, clean(s.Err), w, servicesViewIndent)...)
	}
	for i, path := range []string{s.Store, s.Ctl, s.Log, s.Config} {
		if i >= drop {
			out = append(out, servicesViewField(th, servicesViewFiles[i], servicesViewOr(clean(path), "not known"), w)...)
		}
	}
	unit := "none on this system"
	switch {
	case s.Unit != "" && s.Installed:
		unit = clean(s.Unit) + " (installed)"
	case s.Unit != "":
		unit = "not installed"
		if t.can() {
			unit += " · i installs it"
		}
	}
	out = append(out, servicesViewField(th, "unit", unit, w)...)
	out = append(out, servicesViewField(th, "sessions", fmt.Sprintf("%d running, %d stopped", s.Live, s.Stopped), w)...)
	if !s.Local {
		say := "on " + servicesViewHost(s) + ": rota serve start|stop|install|uninstall; $EDITOR " + servicesViewOr(clean(s.Config), "server.toml")
		out = append(out, servicesViewWrap(th.Muted, say, w, servicesViewIndent)...)
	}
	return out
}

// addressLines are the Addresses section: the web page, SSH with its host
// key, and the invite while it lasts.
func (t *servicesTab) addressLines(w int) []string {
	th, s := t.e.th, t.svc
	stopped := "none: the daemon is not running"
	web := clean(s.HTTP)
	switch {
	case web != "":
	case !s.Running:
		web = stopped
	default:
		web = "none ([server] listen in server.toml opens a port)"
	}
	ssh := clean(s.SSH)
	switch {
	case ssh != "" && s.SSHKey != "":
		ssh += " · " + clean(s.SSHKey)
	case ssh != "":
	case !s.Running:
		ssh = stopped
	default:
		ssh = "off ([ssh] enabled in server.toml turns it on)"
	}
	out := []string{servicesViewHead(th, "Addresses", w)}
	out = append(out, servicesViewField(th, "web", web, w)...)
	out = append(out, servicesViewField(th, "ssh", ssh, w)...)
	if inv, ok := t.live(); ok {
		say := clean(inv.URL) + " · expires in " + timeLeft(inv.Expires, t.e.now())
		if t.keys.Copy.Enabled() {
			say += " · c copies it"
		}
		out = append(out, servicesViewField(th, "invite", say, w)...)
	}
	return out
}

// viewerLines are the Viewers section: one line per person attached to a
// live session.
func (t *servicesTab) viewerLines(w int) []string {
	th := t.e.th
	out := []string{servicesViewHead(th, "Viewers", w)}
	if len(t.viewers) == 0 {
		return append(out, th.Muted.Render(servicesViewLine(servicesViewPad+"nobody is attached", w)))
	}
	for _, v := range t.viewers {
		say := clean(v.Session) + ": " + clean(v.Name) + " (" + clean(v.Role) + ")"
		if v.Keyboard {
			say += ", has the keyboard"
		}
		out = append(out, servicesViewLine(servicesViewPad+say, w))
	}
	return out
}

// servicesViewPad is a line's indent.
var servicesViewPad = strings.Repeat(" ", servicesViewIndent)

// sinkLines are the Sinks section: each sink's name, type and state, what
// it sent, and its last error; the selected one in reverse.
func (t *servicesTab) sinkLines(w int) []string {
	th, now := t.e.th, t.e.now()
	out := []string{servicesViewHead(th, "Sinks", w)}
	if len(t.svc.Sinks) == 0 {
		return append(out, th.Muted.Render(servicesViewLine(servicesViewPad+"none: [[events.sink]] in server.toml adds one", w)))
	}
	nameW, typeW, stateW := 4, 4, 2
	for _, s := range t.svc.Sinks {
		nameW = max(nameW, min(textWidth(clean(s.Name)), 16))
		typeW = max(typeW, min(textWidth(clean(s.Type)), 10))
		stateW = max(stateW, min(textWidth(clean(s.State)), 8))
	}
	room := w - servicesViewIndent
	for _, s := range t.svc.Sinks {
		sent := "sent " + strconv.Itoa(s.Sent)
		if !s.LastSent.IsZero() {
			sent += " · last " + servicesViewClock(s.LastSent, now, t.e.o.Loc)
		}
		row := fit(clean(s.Name), nameW) + "  " + fit(clean(s.Type), typeW) + "  " + fit(clean(s.State), stateW) + "  " + sent
		row = servicesViewLine(row, room)
		switch {
		case s.Name == t.sink:
			row = th.Selected.Render(row)
		case s.State == "failing":
			row = th.Over.Render(row)
		case s.State == "ok":
			row = th.Text.Render(row)
		default:
			row = th.Muted.Render(row)
		}
		out = append(out, servicesViewPad+row)
		if s.LastError != "" {
			say := "last error " + clean(s.LastError)
			if !s.LastErrorAt.IsZero() {
				say += " (" + servicesViewClock(s.LastErrorAt, now, t.e.o.Loc) + ")"
			}
			pad := strings.Repeat(" ", servicesViewIndent+nameW+2)
			out = append(out, pad+th.Over.Render(servicesViewLine(say, w-len(pad))))
		}
	}
	return out
}

// auditLines are the Audit section: the daemon's audit tail, each line
// cleaned, the oldest first; over SSH, where the log is.
func (t *servicesTab) auditLines(w int) []string {
	th, s := t.e.th, t.svc
	out := []string{servicesViewHead(th, "Audit", w)}
	if !s.Local {
		say := "the audit log is on " + servicesViewHost(s) + " at " + servicesViewOr(clean(s.Log), "its daemon.log")
		return append(out, servicesViewWrap(th.Muted, say, w, servicesViewIndent)...)
	}
	if len(s.Audit) == 0 {
		return append(out, th.Muted.Render(servicesViewLine(servicesViewPad+"nothing yet", w)))
	}
	for _, a := range s.Audit {
		out = append(out, servicesViewLine(servicesViewPad+a.At.In(t.e.o.Loc).Format("15:04")+" "+clean(a.Text), w))
	}
	return out
}

// servicesViewHost is the daemon's machine by name.
func servicesViewHost(s Service) string {
	return servicesViewOr(clean(s.Host), "the daemon's machine")
}

func servicesViewOr(s, none string) string {
	if strings.TrimSpace(s) == "" {
		return none
	}
	return s
}

// servicesViewLine is s on one line of at most w columns.
func servicesViewLine(s string, w int) string { return strings.TrimRight(fit(s, w), " ") }

// servicesViewHead is a section's title.
func servicesViewHead(th Theme, title string, w int) string {
	return th.Title.Render(servicesViewLine(title, w))
}

// servicesViewWrap is text, which clean gave, wrapped in style into lines
// of w columns, each indented by indent.
func servicesViewWrap(style lipgloss.Style, text string, w, indent int) []string {
	pad := strings.Repeat(" ", indent)
	var out []string
	for _, l := range wrap(text, w-indent) {
		out = append(out, pad+style.Render(servicesViewLine(l, w-indent)))
	}
	return out
}

// servicesViewField is a fact: its label, and its value, which clean gave,
// wrapped under itself.
func servicesViewField(th Theme, label, value string, w int) []string {
	lines := wrap(value, w-servicesViewValue)
	if len(lines) == 0 {
		lines = []string{""}
	}
	head := servicesViewPad + th.Muted.Render(fit(label, servicesViewLabel)) + strings.Repeat(" ", servicesViewGap)
	under := strings.Repeat(" ", servicesViewValue)
	out := make([]string, len(lines))
	for i, l := range lines {
		pre := under
		if i == 0 {
			pre = head
		}
		out[i] = pre + th.Text.Render(servicesViewLine(l, w-servicesViewValue))
	}
	return out
}

// servicesViewCut is lines cut to at most h.
func servicesViewCut(lines []string, h int) []string {
	if len(lines) > h {
		return lines[:max(h, 0)]
	}
	return lines
}

// servicesViewClock is when at was, in loc: the time of day today, the day
// and the time within a week, the date and the time before that.
func servicesViewClock(at, now time.Time, loc *time.Location) string {
	at, now = at.In(loc), now.In(loc)
	switch {
	case at.Year() == now.Year() && at.YearDay() == now.YearDay():
		return at.Format("15:04")
	case now.Sub(at) < 6*24*time.Hour:
		return at.Format("Mon 15:04")
	}
	return at.Format("2006-01-02 15:04")
}

// servicesViewSpan is how long d is, in its two largest units: "2h 3m",
// "1d 4h", "40m".
func servicesViewSpan(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd %dh", d/(24*time.Hour), d%(24*time.Hour)/time.Hour)
	case d >= time.Hour:
		return fmt.Sprintf("%dh %dm", d/time.Hour, d%time.Hour/time.Minute)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// servicesInviteBindings are the invite's keys: c copies its link, and esc
// or enter closes it.
type servicesInviteBindings struct{ Copy, Close key.Binding }

func servicesInviteKeys() servicesInviteBindings {
	return servicesInviteBindings{
		Copy:  key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy the link")),
		Close: key.NewBinding(key.WithKeys("esc", "enter"), key.WithHelp("esc", "close")),
	}
}

// servicesInvite shows an invite over the tabs: its link, wrapped, how
// long it lasts, and its QR code when there is one (qrRows).
type servicesInvite struct {
	e      *env
	keys   servicesInviteBindings
	inv    Invite
	closed bool
}

func servicesInviteOpen(e *env, inv Invite) overlay {
	return &servicesInvite{e: e, keys: servicesInviteKeys(), inv: inv}
}

func (o *servicesInvite) About() (string, int) { return "invite", 0 }
func (o *servicesInvite) Closed() bool         { return o.closed }
func (o *servicesInvite) Typing() bool         { return false }

func (o *servicesInvite) lasts() bool { return o.e.now().Before(o.inv.Expires) }

func (o *servicesInvite) Keys() []key.Binding {
	o.keys.Copy.SetEnabled(o.lasts())
	if o.lasts() {
		return []key.Binding{o.keys.Copy, o.keys.Close}
	}
	return []key.Binding{o.keys.Close}
}

func (o *servicesInvite) Update(msg tea.Msg) (overlay, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return o, nil
	}
	o.keys.Copy.SetEnabled(o.lasts())
	switch {
	case key.Matches(k, o.keys.Close):
		o.closed = true
	case key.Matches(k, o.keys.Copy):
		return o, servicesCopy(o.inv.URL)
	}
	return o, nil
}

func (o *servicesInvite) View(w, h int) string {
	th := o.e.th
	out := []string{servicesViewHead(th, "An invite to this rota", w), ""}
	out = append(out, servicesViewWrap(th.Accent, clean(o.inv.URL), w, 0)...)
	if o.lasts() {
		out = append(out, th.Muted.Render(servicesViewLine("expires in "+timeLeft(o.inv.Expires, o.e.now())+" · c copies it", w)))
	} else {
		out = append(out, th.Warn.Render(servicesViewLine("expired: esc closes it, and v asks for another", w)))
	}
	if rows := qrRows(o.inv.URL); len(rows) > 0 && len(out)+1+len(rows) <= h {
		fits := true
		for _, r := range rows {
			fits = fits && textWidth(r) <= w
		}
		if fits {
			out = append(append(out, ""), rows...)
		}
	}
	return strings.Join(servicesViewCut(out, h), "\n")
}
