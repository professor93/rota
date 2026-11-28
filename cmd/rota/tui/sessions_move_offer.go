package tui

// The offer of m when a live session's account crosses its limit (R31;
// Task 14).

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
