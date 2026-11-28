package tui

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/professor93/rota/cmd/rota/client"
)

// The Sessions tab's ladder (M20), in the shape of the Accounts table's,
// and its order (R18): the list's width and its columns depend on the
// terminal's width alone, and the rows' order on when each started,
// stopped or was written, so a session starting, ending or changing its
// status never reflows the list, nor moves a row under a finger.
const (
	// From sessionsLayoutWide columns the list is sessionsLayoutListWide
	// wide, and from sessionsLayoutMid sessionsLayoutListMid; either way
	// the preview and the details stand beside it, past a gap. Below
	// sessionsLayoutMid the list takes the width, and the details go under
	// it, with no preview.
	sessionsLayoutWide     = 100
	sessionsLayoutMid      = 80
	sessionsLayoutListWide = 44
	sessionsLayoutListMid  = 38
	sessionsLayoutSideGap  = 2
	// sessionsLayoutGap is the space between two of the list's columns.
	sessionsLayoutGap = 1
	// Below a list of sessionsLayoutShort the account is its id alone,
	// "#12", and below one of sessionsLayoutAged the age is not shown.
	sessionsLayoutShort = 44
	sessionsLayoutAged  = 50
	// The account column as its id alone: "#" and up to three digits.
	sessionsLayoutIDOnly = 4
)

// sessionsLayout is the list's width at width, the side's beside it (0
// when the details go under the list), and the list's columns: mark 2,
// name 10 to 24, status 11, account 14 ("#12 work@…", or "#12" alone
// below a list of 44) and age 7 (dropped below 50), a gap of 1 between
// each two. Width the columns leave goes to the status up to its 11, then
// to the account up to 24, then to the name up to 24. Where the list is
// too narrow even for that, the name, then the status, then the account
// give way, each down to one column.
func sessionsLayout(width int) (list, side int, cols []col) {
	switch {
	case width >= sessionsLayoutWide:
		list = sessionsLayoutListWide
	case width >= sessionsLayoutMid:
		list = sessionsLayoutListMid
	default:
		list = max(width, 0)
	}
	if list < width {
		side = max(width-list-sessionsLayoutSideGap, 0)
	}
	short := list < sessionsLayoutShort
	account := 14
	if short {
		account = sessionsLayoutIDOnly
	}
	cols = []col{
		{"mark", 2, true},
		{"name", 10, true},
		{"status", 11, true},
		{"account", account, true},
		{"age", 7, list >= sessionsLayoutAged},
	}
	at := func(key string) *col {
		for i := range cols {
			if cols[i].Key == key {
				return &cols[i]
			}
		}
		panic("sessions ladder: no column " + key)
	}
	name, status, acct := at("name"), at("status"), at("account")
	for _, c := range []*col{name, status, acct} {
		if over := sessionsLayoutTotal(cols) - list; over > 0 {
			c.W -= min(over, c.W-1)
		}
	}
	spare := list - sessionsLayoutTotal(cols)
	grow := func(c *col, upTo int) {
		if n := min(spare, upTo-c.W); n > 0 {
			c.W += n
			spare -= n
		}
	}
	grow(status, 11)
	if !short {
		grow(acct, 24)
	}
	grow(name, 24)
	return list, side, cols
}

// sessionsLayoutTotal is how wide cols draw: the shown columns, and a gap
// between each two.
func sessionsLayoutTotal(cols []col) int {
	total, shown := 0, 0
	for _, c := range cols {
		if c.Shown {
			total += c.W
			shown++
		}
	}
	if shown > 1 {
		total += sessionsLayoutGap * (shown - 1)
	}
	return total
}

// sessionsLive is a session that has not stopped.
func sessionsLive(s client.Session) bool { return s.Ended == nil }

// sessionsKey is a row's key, which the selection follows: a session's id,
// or a conversation's account and id, since one conversation can be in
// two homes (a resume or a move copies it, R34) and is then two rows.
func sessionsKey(r sessRow) string {
	if r.S != nil {
		return "s:" + r.S.ID
	}
	return "c:" + strconv.Itoa(r.C.Account) + ":" + r.C.ID
}

// rows are the rows in R18's order, filtered: live sessions, newest
// started first; then stopped ones, newest stopped first; then the
// conversations, newest first, but for one a listed session is on. A
// status changing never moves a row: the order is by when each started,
// stopped or was written, then by id.
func (t *sessionsTab) rows() []sessRow {
	var live, stopped, convs []sessRow
	on := map[string]bool{}
	for i := range t.list {
		s := &t.list[i]
		if s.Conversation != "" {
			on[s.Conversation] = true
		}
		if !t.matches(sessRow{S: s}) {
			continue
		}
		if sessionsLive(*s) {
			live = append(live, sessRow{S: s})
		} else {
			stopped = append(stopped, sessRow{S: s})
		}
	}
	for i := range t.convs {
		c := &t.convs[i]
		if !on[c.ID] && t.matches(sessRow{C: c}) {
			convs = append(convs, sessRow{C: c})
		}
	}
	slices.SortStableFunc(live, func(a, b sessRow) int {
		return cmp.Or(b.S.Started.Compare(a.S.Started), strings.Compare(a.S.ID, b.S.ID))
	})
	slices.SortStableFunc(stopped, func(a, b sessRow) int {
		return cmp.Or(b.S.Ended.Compare(*a.S.Ended), strings.Compare(a.S.ID, b.S.ID))
	})
	slices.SortStableFunc(convs, func(a, b sessRow) int {
		return cmp.Or(b.C.At.Compare(a.C.At), strings.Compare(sessionsKey(a), sessionsKey(b)))
	})
	return slices.Concat(live, stopped, convs)
}

// matches is whether r passes the filter: its name, label, account's
// label, folders or conversation's name holds what was typed, in any case.
func (t *sessionsTab) matches(r sessRow) bool {
	q := strings.ToLower(strings.TrimSpace(t.filter.Value()))
	if q == "" {
		return true
	}
	var in []string
	if s := r.S; s != nil {
		in = []string{sessionsName(*s), s.Label, s.AccountLabel, s.Cwd, s.ConversationCwd}
	} else {
		in = []string{r.C.Name, r.C.Label, r.C.Dir}
	}
	return slices.ContainsFunc(in, func(v string) bool { return strings.Contains(strings.ToLower(clean(v)), q) })
}

// index is the selected row's place in rows, or -1.
func (t *sessionsTab) index() int {
	return slices.IndexFunc(t.rows(), func(r sessRow) bool { return sessionsKey(r) == t.sel })
}

func (t *sessionsTab) has(k string) bool {
	return slices.ContainsFunc(t.rows(), func(r sessRow) bool { return sessionsKey(r) == k })
}

// current is the selected row.
func (t *sessionsTab) current() (sessRow, bool) {
	rows := t.rows()
	if i := slices.IndexFunc(rows, func(r sessRow) bool { return sessionsKey(r) == t.sel }); i >= 0 {
		return rows[i], true
	}
	return sessRow{}, false
}
