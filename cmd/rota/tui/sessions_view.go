package tui

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
)

// What the tab says where it lists nothing.
const (
	sessionsViewNoDaemon      = "No rota daemon is running for this store. n starts a session, and the daemon with it."
	sessionsViewNoDaemonWatch = "No rota daemon is running."
	sessionsViewNone          = "No sessions yet. n starts one."
	sessionsViewNoneWatch     = "No sessions yet."
	sessionsViewNoHeld        = "held sessions and the rota daemon run on linux and macOS"
	sessionsViewUnreachable   = "no rota daemon can be reached from here"
)

// View draws the list and, beside it from 80 columns or under it below,
// the selected row's details, then the preview in what the details leave
// (R13). The columns depend on width alone (sessionsLayout).
func (t *sessionsTab) View(width, height int) string {
	t.drawn, t.listWidth = nil, 0
	if width <= 0 || height <= 0 {
		return ""
	}
	th := t.e.th
	if t.e.o.Sessions == nil {
		say := sessionsViewUnreachable
		if runtime.GOOS == "windows" {
			say = sessionsViewNoHeld
		}
		return th.Muted.Render(sessionsViewFit(say, width))
	}
	list, side, cols := sessionsLayout(width)
	t.listWidth = list
	r, ok := t.current()
	var details []string
	if ok {
		details = t.details(r, max(side, list))
	}
	if side > 0 {
		left := t.listLines(cols, list, height)
		right := t.side(details, side, height)
		lines := make([]string, max(len(left), len(right)))
		for i := range lines {
			var l, rt string
			if i < len(left) {
				l = left[i]
			}
			if i < len(right) {
				rt = right[i]
			}
			pad := max(list-textWidth(ansi.Strip(l)), 0)
			lines[i] = strings.TrimRight(l+strings.Repeat(" ", pad+sessionsLayoutSideGap)+rt, " ")
		}
		return strings.Join(lines, "\n")
	}
	// Under the list: the list takes what the details leave, but at least
	// half the height, and the details what is left after a rule.
	n := len(t.lines(cols, list))
	listH := min(n, height)
	if len(details) > 0 {
		listH = min(n, max(height-1-len(details), height/2))
	}
	lines := t.listLines(cols, list, listH)
	if room := height - len(lines) - 1; ok && room > 0 {
		lines = append(lines, sessionsViewRule(th, width))
		lines = append(lines, details[:min(room, len(details))]...)
	}
	return strings.Join(lines, "\n")
}

// side is the pane beside the list: the details, then the preview under a
// rule in the rows they leave, when it shows anything.
func (t *sessionsTab) side(details []string, width, height int) []string {
	out := details[:min(len(details), height)]
	if room := height - len(out) - 1; room > 0 {
		if pv := t.pv.View(width, room); pv != "" {
			out = append(out, sessionsViewRule(t.e.th, width))
			for i, l := range strings.Split(pv, "\n") {
				if i == room {
					break
				}
				out = append(out, ansi.Truncate(l, width, ""))
			}
		}
	}
	return out
}

// sessionsViewText is one list line, and the key of the row it draws ("" for none).
type sessionsViewText struct{ text, key string }

// lines are every line of the list, unscrolled: the filter, then what is
// said where nothing is listed, then each group's line and its rows.
func (t *sessionsTab) lines(cols []col, width int) []sessionsViewText {
	th := t.e.th
	var out []sessionsViewText
	say := func(style lipgloss.Style, s string) {
		for _, l := range wrap(clean(s), width) {
			out = append(out, sessionsViewText{text: style.Render(l)})
		}
	}
	if t.filter.Focused() || t.filter.Value() != "" {
		t.filter.SetWidth(max(width-textWidth(t.filter.Prompt)-1, 1))
		out = append(out, sessionsViewText{text: ansi.Truncate(t.filter.View(), width, "")})
	}
	ctl := t.e.control()
	switch {
	case !t.seen && t.failed != "":
		say(th.Over, "the sessions could not be read: "+t.failed)
	case !t.seen:
		say(th.Muted, "reading the sessions…")
	case len(t.list) > 0:
		// A session held through a no-daemon poll is listed: no line.
	case t.noDaemon && ctl:
		say(th.Text, sessionsViewNoDaemon)
	case t.noDaemon:
		say(th.Text, sessionsViewNoDaemonWatch)
	case len(t.list) == 0 && ctl:
		say(th.Text, sessionsViewNone)
	case len(t.list) == 0:
		say(th.Text, sessionsViewNoneWatch)
	}
	rows := t.rows()
	if len(rows) == 0 && t.filter.Value() != "" {
		say(th.Muted, "nothing matches the filter")
	}
	now := t.e.now()
	var live, stopped, convs, need int
	for _, r := range rows {
		switch {
		case r.C != nil:
			convs++
		case sessionsLive(*r.S):
			live++
			if r.S.Status == "needs_you" {
				need++
			}
		default:
			stopped++
		}
	}
	group := ""
	for _, r := range rows {
		g := "Conversations · " + strconv.Itoa(convs)
		switch {
		case r.S != nil && sessionsLive(*r.S):
			g = "Live · " + strconv.Itoa(live)
			if need > 0 {
				g += " · " + strconv.Itoa(need) + " need you"
			}
		case r.S != nil:
			g = "Stopped · " + strconv.Itoa(stopped)
		}
		if g != group {
			group = g
			out = append(out, sessionsViewText{text: th.Muted.Render(sessionsViewFit(g, width))})
		}
		k := sessionsKey(r)
		out = append(out, sessionsViewText{text: t.row(cols, r, k == t.sel, now), key: k})
	}
	return out
}

// listLines are the list's lines in height rows: the filter stays at the
// top, and the rest scrolls only as far as the selected row needs. It
// keeps what each drawn line shows, for a click.
func (t *sessionsTab) listLines(cols []col, width, height int) []string {
	all := t.lines(cols, width)
	fixed := 0
	if t.filter.Focused() || t.filter.Value() != "" {
		fixed = 1
	}
	fixed = min(fixed, height, len(all))
	body, n := all[fixed:], max(height-fixed, 0)
	if at := slices.IndexFunc(body, func(l sessionsViewText) bool { return l.key != "" && l.key == t.sel }); at >= 0 {
		// The group's line over a group's first row comes into sight
		// with it.
		first := at
		if at > 0 && body[at-1].key == "" {
			first = at - 1
		}
		if first < t.top {
			t.top = first
		}
		if at >= t.top+n {
			t.top = at - n + 1
		}
	}
	t.top = min(max(t.top, 0), max(len(body)-n, 0))
	shown := append(all[:fixed:fixed], body[t.top:min(t.top+n, len(body))]...)
	out := make([]string, len(shown))
	t.drawn = make([]string, len(shown))
	for i, l := range shown {
		out[i], t.drawn[i] = l.text, l.key
	}
	return out
}

// row is one row of the list, every cell exactly its column's width. The
// mark and the name are reversed on the selected row.
func (t *sessionsTab) row(cols []col, r sessRow, selected bool, now time.Time) string {
	th := t.e.th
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
		case "name":
			lead = append(lead, fit(sessionsRowName(r), c.W))
		case "status":
			words, style := sessionsWords(th, r)
			rest = append(rest, sessionsViewCell(style, sessionsViewWord(words, c.W), c.W))
		case "account":
			rest = append(rest, t.accountCell(r, c.W))
		case "age":
			rest = append(rest, sessionsViewCell(th.Muted, sessionsAge(sessionsWhen(r), now), c.W))
		}
	}
	gap := strings.Repeat(" ", sessionsLayoutGap)
	head := strings.Join(lead, gap)
	if selected {
		head = th.Selected.Render(head)
	}
	return strings.TrimRight(strings.Join(append([]string{head}, rest...), gap), " ")
}

// accountCell is the account a row runs on, "#12 work@…", or "#12" alone
// in a short column; an account over its limit (R31) has "over" after it,
// in Warn, or in a short column in place of its id.
func (t *sessionsTab) accountCell(r sessRow, w int) string {
	th := t.e.th
	id, label, kind := 0, "", ""
	if r.S != nil {
		id, label, kind = r.S.Account, r.S.AccountLabel, r.S.Kind
	} else {
		id, label = r.C.Account, r.C.Label
	}
	if id == 0 {
		switch {
		case kind == "shell":
			return sessionsViewCell(th.Muted, "shell", w)
		case r.C != nil && r.C.Shared:
			return sessionsViewCell(th.Muted, sessionsViewWord([]string{"shared", "home"}, w), w)
		}
		return strings.Repeat(" ", max(w, 0))
	}
	text := "#" + strconv.Itoa(id)
	if w > sessionsLayoutIDOnly {
		text += " " + clean(label)
	}
	const over = "over"
	switch {
	case !t.over[id]:
		return sessionsViewCell(th.Text, text, w)
	case w <= sessionsLayoutIDOnly:
		// Where the id alone fits, the mark takes its place; the details
		// still name the account.
		return sessionsViewCell(th.Warn, over, w)
	}
	body := strings.TrimRight(fit(text, w-textWidth(over)-1), " ")
	return body + " " + th.Warn.Render(over) + strings.Repeat(" ", max(w-textWidth(body)-1-textWidth(over), 0))
}

// sessionsWords are the ways to say a row's status, the longest first,
// and its style: a live session running, needing you or quiet, made by
// another rota or not answering; a stopped one ended with its exit,
// interrupted or broken; a conversation its provider.
func sessionsWords(th Theme, r sessRow) ([]string, lipgloss.Style) {
	if c := r.C; c != nil {
		if c.Provider == "claude" {
			return []string{clean(c.Provider)}, th.Muted
		}
		return []string{clean(c.Provider)}, th.Faint
	}
	s := *r.S
	switch {
	case !sessionsLive(s):
		switch s.State {
		case "interrupted", "broken", "resuming":
			return []string{s.State}, th.Faint
		}
		if s.Exit != nil {
			return []string{"ended " + strconv.Itoa(*s.Exit)}, th.Faint
		}
		return []string{"ended"}, th.Faint
	case s.MadeBy != "":
		return []string{"made by " + clean(s.MadeBy), "made by"}, th.Warn
	case s.State == "live" && !s.Reachable:
		return []string{"not answering", "no answer"}, th.Warn
	case s.Status == "needs_you":
		return []string{"needs you"}, th.Warn
	case s.Status == "quiet":
		return []string{"quiet"}, th.Muted
	}
	return []string{"running"}, th.Good
}

// details are the selected row's facts, in the order the plan gives,
// each wrapped to width; a fact with no value is left out.
func (t *sessionsTab) details(r sessRow, width int) []string {
	th := t.e.th
	var out []string
	add := func(style lipgloss.Style, s string) {
		for _, l := range wrap(clean(s), width) {
			out = append(out, style.Render(l))
		}
	}
	now, loc := t.e.now(), t.e.o.Loc
	if c := r.C; c != nil {
		add(th.Title, sessionsRowName(r))
		if c.Account == 0 {
			add(th.Text, "shared home · "+c.Provider)
		} else {
			add(th.Text, t.accountLine(c.Account, c.Label, c.Provider))
		}
		if c.Dir != "" {
			add(th.Text, "folder "+c.Dir)
		}
		add(th.Text, "conversation "+sessionsShort(c.ID))
		if !c.At.IsZero() {
			add(th.Muted, "written "+sessionsAge(c.At, now)+" ago")
		}
		switch {
		case c.Provider != "claude":
			add(th.Muted, fmt.Sprintf("%s resumes with its own CLI's arguments: rota run %d -- resume %s", c.Provider, c.Account, c.ID))
		case t.e.control():
			add(th.Muted, "r resumes it, m moves it to another account")
		}
		return out
	}
	s := *r.S
	add(th.Title, sessionsName(s))
	words, style := sessionsWords(th, r)
	status := words[0]
	if sessionsLive(s) && s.WaitingFor != "" {
		if strings.Contains(strings.ToLower(s.WaitingFor), "permission") {
			status += ": waiting for permission"
		} else {
			status += ": waiting for an answer"
		}
	}
	add(style, status)
	if s.Title != "" {
		add(th.Text, s.Title)
	}
	if s.Account != 0 {
		add(th.Text, t.accountLine(s.Account, s.AccountLabel, s.Provider))
	}
	if s.Cwd != "" {
		add(th.Text, "folder "+s.Cwd)
	}
	if s.ConversationCwd != "" && s.ConversationCwd != s.Cwd {
		add(th.Text, "worktree "+s.ConversationCwd+" · c copies it")
	}
	if s.Conversation != "" {
		add(th.Text, "conversation "+sessionsShort(s.Conversation))
	} else if s.Provider == "claude" && sessionsLive(s) && t.e.control() {
		add(th.Muted, "m cannot move it: its conversation is not known")
	}
	switch {
	case sessionsLive(s) && !s.Started.IsZero():
		at := "15:04"
		if now.Sub(s.Started) >= 24*time.Hour {
			at = "Mon 15:04"
		}
		add(th.Text, "started "+s.Started.In(loc).Format(at)+" ("+sessionsAge(s.Started, now)+")")
	case !sessionsLive(s) && !s.Ended.IsZero():
		add(th.Text, "stopped "+sessionsAge(*s.Ended, now)+" ago")
	}
	if sessionsLive(s) {
		kb := "keyboard free"
		if s.Holder != "" {
			kb = "keyboard " + s.Holder
		}
		if n := sessionsWatching(s); n > 0 {
			kb += " · " + strconv.Itoa(n) + " watching"
		}
		add(th.Text, kb)
	}
	if s.Cols > 0 && s.Rows > 0 {
		add(th.Text, fmt.Sprintf("size %d×%d", s.Cols, s.Rows))
	}
	if s.MadeBy != "" && sessionsLive(s) {
		add(th.Warn, "made by rota "+s.MadeBy+"; s stops it")
	}
	if !sessionsLive(s) {
		end := "ended"
		switch {
		case s.State == "interrupted":
			end = "interrupted: its holder went away"
		case s.State == "broken":
			end = "broken: its record cannot be read"
		case s.State == "resuming":
			end = "resuming"
		case s.Exit != nil:
			end = "ended, exit " + strconv.Itoa(*s.Exit)
		}
		switch {
		case s.Resumable && t.e.control():
			end += " · r resumes it"
		case !s.Resumable && s.State != "resuming":
			end += " · " + sessionsWhyNot(s)
		}
		add(th.Faint, end)
	}
	return out
}

// accountLine is "#12 work@… · claude · login": the account, its
// provider, and the credential kind it runs on (R29), when it is listed.
func (t *sessionsTab) accountLine(id int, label, provider string) string {
	parts := []string{"#" + strconv.Itoa(id)}
	if label != "" {
		parts[0] += " " + label
	}
	if provider != "" {
		parts = append(parts, provider)
	}
	for _, a := range t.e.list.Accounts {
		if a.ID != id {
			continue
		}
		kind := "login"
		switch {
		case a.Credential == "apikey":
			kind = "API key"
		case barsTime(a.LongUntil).After(t.e.now()):
			kind = "long token"
		}
		parts = append(parts, kind)
	}
	return strings.Join(parts, " · ")
}

// sessionsWhyNot is why a stopped session cannot be resumed (R5).
func sessionsWhyNot(s client.Session) string {
	switch {
	case s.Kind == "shell":
		return "a shell has no conversation to resume"
	case s.Provider != "" && s.Provider != "claude":
		why := s.Provider + " resumes with its own CLI's arguments"
		if s.Conversation != "" {
			why += fmt.Sprintf(": rota run %d -- resume %s", s.Account, s.Conversation)
		}
		return why
	case s.Conversation == "":
		return "its conversation is not known"
	case s.State == "broken":
		return "its record cannot be read"
	}
	return "its conversation runs or lives elsewhere"
}

// sessionsWatching is how many are attached to s beside whoever holds its
// keyboard.
func sessionsWatching(s client.Session) int {
	n := len(s.Viewers)
	for _, v := range s.Viewers {
		if s.Holder != "" && v.Name == s.Holder {
			return n - 1
		}
	}
	return n
}

// sessionsName is what a session is called: its name, else the label it
// was started with (a terminal the server runs itself has no name), else
// its folder's name, else the first 8 characters of its id.
func sessionsName(s client.Session) string {
	for _, n := range []string{s.Name, s.Label} {
		if strings.TrimSpace(clean(n)) != "" {
			return clean(n)
		}
	}
	if s.Cwd != "" {
		return clean(filepath.Base(s.Cwd))
	}
	return sessionsShort(s.ID)
}

// sessionsRowName is a row's name: a session's, or a conversation's name,
// else its folder's, else the start of its id.
func sessionsRowName(r sessRow) string {
	if r.S != nil {
		return sessionsName(*r.S)
	}
	c := r.C
	switch {
	case strings.TrimSpace(clean(c.Name)) != "":
		return clean(c.Name)
	case c.Dir != "":
		return clean(filepath.Base(c.Dir))
	}
	return sessionsShort(c.ID)
}

// sessionsFolder is the folder a session's conversation lives in, which c
// copies: its worktree's, else its own.
func sessionsFolder(s client.Session) string {
	if s.ConversationCwd != "" {
		return s.ConversationCwd
	}
	return s.Cwd
}

// sessionsShort is the first 8 characters of an id, cleaned.
func sessionsShort(id string) string {
	id = clean(id)
	if r := []rune(id); len(r) > 8 {
		return string(r[:8])
	}
	return id
}

// sessionsWhen is the moment a row's age is counted from: when a live
// session started, a stopped one stopped, a conversation was written.
func sessionsWhen(r sessRow) time.Time {
	switch {
	case r.C != nil:
		return r.C.At
	case r.S.Ended != nil && !r.S.Ended.IsZero():
		return *r.S.Ended
	}
	return r.S.Started
}

// sessionsAge is how long since at, in at most 7 columns: "<1m", "40m",
// "2h 3m", "3d 2h", ">99d"; "" for the zero time.
func sessionsAge(at, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	d := max(now.Sub(at), 0)
	days, hours, mins := int(d/(24*time.Hour)), int(d/time.Hour)%24, int(d/time.Minute)%60
	switch {
	case days > 99:
		return ">99d"
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%dm", mins)
	}
	return "<1m"
}

// sessionsViewCell is text in style, exactly w columns wide: cut to fit,
// and padded with spaces outside the style.
func sessionsViewCell(style lipgloss.Style, text string, w int) string {
	f := fit(text, w)
	body := strings.TrimRight(f, " ")
	if body == "" {
		return f
	}
	return style.Render(body) + strings.Repeat(" ", textWidth(f)-textWidth(body))
}

// sessionsViewWord is the first of words that fits in w columns, or the
// last cut to fit.
func sessionsViewWord(words []string, w int) string {
	for _, s := range words {
		if textWidth(s) <= w {
			return s
		}
	}
	return fit(words[len(words)-1], w)
}

// sessionsViewFit is s on one line of at most w columns.
func sessionsViewFit(s string, w int) string { return strings.TrimRight(fit(s, w), " ") }

// sessionsViewRule is the line between the list and the details, or the
// details and the preview.
func sessionsViewRule(th Theme, w int) string {
	g := "─"
	if textWidth(g) != 1 {
		g = "-"
	}
	return th.Rule.Render(strings.Repeat(g, w))
}
