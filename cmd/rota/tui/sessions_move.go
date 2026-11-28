package tui

import tea "charm.land/bubbletea/v2"

// newMovePicker is m's picker, the account to move r's chat to (Task 14).
// Until Task 14 fills it in it is closed at once.
func newMovePicker(e *env, r sessRow) overlay { return overlayClosed() }

// offerMoves offers m for a live session whose account crossed its limit
// between two listings, and keeps the tab's over marks (R31; Task 14).
// Until Task 14 fills it in it offers nothing.
func (t *sessionsTab) offerMoves(before, after Listing) tea.Cmd { return nil }
