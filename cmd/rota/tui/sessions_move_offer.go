package tui

// The over mark and the offer of m when a live session's account crosses
// its limit (R31; Task 14).

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/wire"
)

// sessionsMoveOver is an account whose deciding window (R9) is at or over
// its threshold.
func sessionsMoveOver(a wire.Account) bool {
	w, ok := deciding(a)
	return ok && level(w.Percent, a.Threshold) == lvOver
}

// sessionsMoveMark keeps the tab's over marks to listing l, the first one
// included: every account at or over its threshold is marked, whatever
// runs on it and however it got there, and one below it, or gone, is not.
// The tab calls it on each listing, after offerMoves.
func sessionsMoveMark(t *sessionsTab, l Listing) {
	for id := range t.over {
		if !slices.ContainsFunc(l.Accounts, func(a wire.Account) bool { return a.ID == id }) {
			delete(t.over, id)
		}
	}
	for _, a := range l.Accounts {
		if sessionsMoveOver(a) {
			t.over[a.ID] = true
		} else {
			delete(t.over, a.ID)
		}
	}
}

// offerMoves offers m once for each account that went from below its
// threshold to at or over it between two listings while a live session m
// can move runs on it (R31), and so again each time it crosses. It only
// offers: the marks are sessionsMoveMark's. A watch principal, who cannot
// move anything, is offered nothing.
func (t *sessionsTab) offerMoves(before, after Listing) tea.Cmd {
	if !t.e.control() {
		return nil
	}
	var cmds []tea.Cmd
	for _, a := range after.Accounts {
		i := slices.IndexFunc(before.Accounts, func(b wire.Account) bool { return b.ID == a.ID })
		if !sessionsMoveOver(a) || i < 0 || sessionsMoveOver(before.Accounts[i]) {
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
		cmds = append(cmds, toast(levelWarn, "#%d %s is over its %d%%: m moves %s to another account",
			a.ID, accountsLabel(a), barsThreshold(a.Threshold), strings.Join(names, " or ")))
	}
	return tea.Batch(cmds...)
}
