package tui

// How the Services tab draws: its five sections, top to bottom, and what
// it leaves out, step by step, where its rows run short.

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// A fact is drawn as the Accounts tab's details are: indented, its label
// in a column of its own, and its value after a gap, wrapped under itself.
const (
	servicesViewIndent = 2
	servicesViewLabel  = 14
	servicesViewGap    = 2
	servicesViewValue  = servicesViewIndent + servicesViewLabel + servicesViewGap
)

// The ladder: where the tab's rows run short, View takes these steps in
// order until what is left fits. Steps 1 to 4 leave out the daemon's
// files, the store's first and the config's last. A section a key acts on
// (the Daemon's, the Sinks) is never left out, and the selected sink's row
// stays drawn.
const (
	servicesShedViewers = 5  // the viewers said as a count
	servicesShedWraps   = 6  // the Daemon section's lines and the web line cut, not wrapped
	servicesShedAudit   = 7  // the audit tail
	servicesShedErrors  = 8  // every last error but the selected sink's
	servicesShedKey     = 9  // the SSH line cut, its host key with it
	servicesShedSinks   = 10 // every sink but the selected one
	servicesShedWho     = 11 // the Viewers section
	servicesShedAddr    = 12 // the Addresses section
	// servicesShedDaemon leaves the Daemon section its status alone, for
	// a body toasts have shrunk below the floor's twelve rows.
	servicesShedDaemon = 13
)

// servicesViewFiles are the daemon's files the Daemon section names, in
// the order they are left out.
var servicesViewFiles = []string{"store", "control socket", "log", "config"}

// servicesViewPart is one section's lines, and for the Sinks the sink each
// line draws, "" where it draws none.
type servicesViewPart struct {
	lines, sinks []string
}

// servicesViewNone is what the tab says where there is no ServiceBackend.
func servicesViewNone() string {
	if runtime.GOOS == "windows" {
		return "held sessions and the rota daemon run on linux and macOS"
	}
	return "no rota daemon can be reached from here"
}

// View draws the Daemon, Addresses, Viewers, Sinks and Audit sections in
// the rows the tab is given, taking the ladder's steps until they fit. The
// audit tail takes the rows the others leave, its newest lines kept. A
// heading is never drawn with nothing under it.
func (t *servicesTab) View(width, height int) string {
	t.sinkAt = nil
	if width <= 0 || height <= 0 {
		return ""
	}
	th := t.e.th
	switch {
	case t.backend() == nil:
		return th.Muted.Render(servicesViewLine(servicesViewNone(), width))
	case !t.read && t.failed != nil:
		return strings.Join(servicesViewCut(servicesViewWrap(th.Over, "the daemon's state could not be read: "+t.failedText, width, 0), height), "\n")
	case !t.read:
		return th.Muted.Render(servicesViewLine("reading the daemon's state…", width))
	}
	t.arm()
	var parts []servicesViewPart
	for lv := 0; ; lv++ {
		parts = t.parts(width, lv)
		n := 0
		for _, p := range parts {
			n += len(p.lines)
		}
		if lv < servicesShedAudit {
			if audit := t.auditLines(width, lv); n+min(len(audit), 2) <= height {
				parts = append(parts, servicesViewPart{lines: servicesViewTail(audit, height-n)})
				break
			}
			continue
		}
		if n <= height || lv >= servicesShedDaemon {
			break
		}
	}
	var out []string
	for _, p := range parts {
		room := height - len(out)
		if room < min(len(p.lines), 2) {
			break
		}
		for i := range min(room, len(p.lines)) {
			out = append(out, p.lines[i])
			name := ""
			if p.sinks != nil {
				name = p.sinks[i]
			}
			t.sinkAt = append(t.sinkAt, name)
		}
	}
	return strings.Join(out, "\n")
}

// parts are the sections but the audit, at step lv of the ladder.
func (t *servicesTab) parts(w, lv int) []servicesViewPart {
	ps := []servicesViewPart{{lines: t.daemonLines(w, lv)}}
	if lv < servicesShedAddr {
		ps = append(ps, servicesViewPart{lines: t.addressLines(w, lv)})
	}
	if lv < servicesShedWho {
		ps = append(ps, servicesViewPart{lines: t.viewerLines(w, lv)})
	}
	lines, sinks := t.sinkLines(w, lv)
	return append(ps, servicesViewPart{lines: lines, sinks: sinks})
}

// servicesViewTail is a section cut to room rows: its heading and its last
// lines, or nothing where the heading would be alone.
func servicesViewTail(lines []string, room int) []string {
	switch {
	case room >= len(lines):
		return lines
	case room < 2:
		return nil
	}
	return append(lines[:1:1], lines[len(lines)-(room-1):]...)
}

// daemonLines are the Daemon section: whether it runs, where its files
// are, its unit and its sessions, and over SSH where its commands are run.
// Every text it draws was cleaned when the state was read (t.text).
func (t *servicesTab) daemonLines(w, lv int) []string {
	th, s, now, cut := t.e.th, t.text, t.e.now(), lv >= servicesShedWraps
	say := func(style lipgloss.Style, text string) []string {
		if cut {
			return []string{servicesViewPad + style.Render(servicesViewLine(text, w-servicesViewIndent))}
		}
		return servicesViewWrap(style, text, w, servicesViewIndent)
	}
	out := []string{servicesViewHead(th, "Daemon", w)}
	if s.Running {
		parts := []string{"● running"}
		if s.PID > 0 {
			parts = append(parts, "pid "+strconv.Itoa(s.PID))
		}
		if v := s.Version; v != "" {
			parts = append(parts, "rota "+v)
		}
		if !s.Started.IsZero() {
			parts = append(parts, "since "+servicesViewClock(s.Started, now, t.e.o.Loc)+" ("+servicesViewSpan(now.Sub(s.Started))+")")
		}
		out = append(out, say(th.Good, strings.Join(parts, " · "))...)
	} else {
		line := "○ not running"
		if t.can() {
			line += " · s starts it"
		}
		out = append(out, say(th.Muted, line)...)
	}
	if t.acting != "" {
		out = append(out, say(th.Warn, t.Busy()+"…")...)
	}
	if lv >= servicesShedDaemon {
		return out
	}
	if t.failed != nil {
		out = append(out, say(th.Over, "the daemon's state could not be read: "+t.failedText)...)
	}
	if s.Err != "" {
		out = append(out, say(th.Over, s.Err)...)
	}
	for i, path := range []string{s.Store, s.Ctl, s.Log, s.Config} {
		if i >= lv {
			out = append(out, servicesViewField(th, servicesViewFiles[i], servicesViewOr(path, "not known"), w, cut)...)
		}
	}
	unit := "none on this system"
	switch {
	case s.Unit != "" && s.Installed:
		unit = s.Unit + " (installed)"
	case s.Unit != "":
		unit = "not installed"
		if t.can() {
			unit += " · i installs it"
		}
	}
	out = append(out, servicesViewField(th, "unit", unit, w, cut)...)
	out = append(out, servicesViewField(th, "sessions", fmt.Sprintf("%d running, %d stopped", s.Live, s.Stopped), w, cut)...)
	if !s.Local {
		out = append(out, say(th.Muted, "on "+servicesViewHost(s)+": rota serve start|stop|install|uninstall; $EDITOR "+servicesViewOr(s.Config, "server.toml"))...)
	}
	return out
}

// addressLines are the Addresses section: the web page, and SSH with its
// host key. An invite's link is never here: it is a secret, shown only in
// its overlay.
func (t *servicesTab) addressLines(w, lv int) []string {
	th, s := t.e.th, t.text
	stopped := "none: the daemon is not running"
	web := s.HTTP
	switch {
	case web != "":
	case !s.Running:
		web = stopped
	default:
		web = "none ([server] listen in server.toml opens a port)"
	}
	ssh := s.SSH
	switch {
	case ssh != "" && s.SSHKey != "":
		ssh += " · " + s.SSHKey
	case ssh != "":
	case !s.Running:
		ssh = stopped
	default:
		ssh = "off ([ssh] enabled in server.toml turns it on)"
	}
	out := []string{servicesViewHead(th, "Addresses", w)}
	out = append(out, servicesViewField(th, "web", web, w, lv >= servicesShedWraps)...)
	return append(out, servicesViewField(th, "ssh", ssh, w, lv >= servicesShedKey)...)
}

// viewerLines are the Viewers section: one line per person attached to a
// live session, or how many once the rows run short.
func (t *servicesTab) viewerLines(w, lv int) []string {
	th := t.e.th
	out := []string{servicesViewHead(th, "Viewers", w)}
	muted := func(say string) []string {
		return append(out, th.Muted.Render(servicesViewLine(servicesViewPad+say, w)))
	}
	switch {
	case t.e.o.Sessions == nil:
		return muted("the sessions cannot be read from here")
	case !t.polled:
		return muted("not known until the sessions are read")
	case t.polledErr != nil && !errors.Is(t.polledErr, client.ErrNoDaemon):
		return append(out, th.Warn.Render(servicesViewLine(servicesViewPad+"the sessions could not be read", w)))
	case len(t.viewers) == 0:
		return muted("nobody is attached")
	case lv >= servicesShedViewers && len(t.viewers) > 1:
		return append(out, servicesViewLine(servicesViewPad+strconv.Itoa(len(t.viewers))+" attached", w))
	}
	for _, v := range t.viewers {
		say := v.Session + ": " + v.Name + " (" + v.Role + ")"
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
// it sent, and its last error; the selected one in reverse. With them, the
// sink each line draws.
func (t *servicesTab) sinkLines(w, lv int) (lines, sinks []string) {
	th, now := t.e.th, t.e.now()
	head := "Sinks"
	// raw are the sinks as read, by whose names one is selected; shown the
	// same, cleaned, which is what is drawn.
	raw, shown := t.svc.Sinks, t.text.Sinks
	if i := t.selected(); lv >= servicesShedSinks && i >= 0 && len(raw) > 1 {
		head = fmt.Sprintf("Sinks · %d of %d", i+1, len(raw))
		raw, shown = raw[i:i+1], shown[i:i+1]
	}
	lines, sinks = []string{servicesViewHead(th, head, w)}, []string{""}
	if len(raw) == 0 {
		return append(lines, th.Muted.Render(servicesViewLine(servicesViewPad+"none: [[events.sink]] in server.toml adds one", w))), append(sinks, "")
	}
	nameW, typeW, stateW := 4, 4, 2
	for _, s := range t.text.Sinks {
		nameW = max(nameW, min(textWidth(s.Name), 16))
		typeW = max(typeW, min(textWidth(s.Type), 10))
		stateW = max(stateW, min(textWidth(s.State), 8))
	}
	room := w - servicesViewIndent
	for i, s := range shown {
		name := raw[i].Name
		sent := "sent " + strconv.Itoa(s.Sent)
		if !s.LastSent.IsZero() {
			sent += " · last " + servicesViewClock(s.LastSent, now, t.e.o.Loc)
		}
		row := servicesViewLine(fit(s.Name, nameW)+"  "+fit(s.Type, typeW)+"  "+fit(s.State, stateW)+"  "+sent, room)
		switch {
		case name == t.sink:
			row = th.Selected.Render(row)
		case s.State == "failing":
			row = th.Over.Render(row)
		case s.State == "ok":
			row = th.Text.Render(row)
		default:
			row = th.Muted.Render(row)
		}
		lines, sinks = append(lines, servicesViewPad+row), append(sinks, name)
		if s.LastError == "" || lv >= servicesShedErrors && name != t.sink {
			continue
		}
		// The error is cut, never its time.
		pad := strings.Repeat(" ", servicesViewIndent+nameW+2)
		at := ""
		if !s.LastErrorAt.IsZero() {
			at = " (" + servicesViewClock(s.LastErrorAt, now, t.e.o.Loc) + ")"
		}
		say := servicesViewLine("last error "+s.LastError, w-len(pad)-textWidth(at)) + at
		lines, sinks = append(lines, pad+th.Over.Render(servicesViewLine(say, w-len(pad)))), append(sinks, name)
	}
	return lines, sinks
}

// auditLines are the Audit section: the daemon's audit tail, each line
// cleaned, the oldest first; over SSH, where the log is.
func (t *servicesTab) auditLines(w, lv int) []string {
	th, s := t.e.th, t.text
	out := []string{servicesViewHead(th, "Audit", w)}
	if !s.Local {
		say := "the audit log is on " + servicesViewHost(s) + " at " + servicesViewOr(s.Log, "its daemon.log")
		if lv >= servicesShedWraps {
			return append(out, servicesViewPad+th.Muted.Render(servicesViewLine(say, w-servicesViewIndent)))
		}
		return append(out, servicesViewWrap(th.Muted, say, w, servicesViewIndent)...)
	}
	if len(s.Audit) == 0 {
		return append(out, th.Muted.Render(servicesViewLine(servicesViewPad+"nothing yet", w)))
	}
	for _, a := range s.Audit {
		out = append(out, servicesViewLine(servicesViewPad+a.At.In(t.e.o.Loc).Format("15:04")+" "+a.Text, w))
	}
	return out
}

// servicesViewHost is the daemon's machine by name.
func servicesViewHost(s Service) string {
	return servicesViewOr(s.Host, "the daemon's machine")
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
// wrapped under itself, or cut to one line.
func servicesViewField(th Theme, label, value string, w int, cut bool) []string {
	lines := wrap(value, w-servicesViewValue)
	if len(lines) == 0 || cut {
		lines = []string{value}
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
