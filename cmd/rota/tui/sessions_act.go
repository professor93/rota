package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// The Sessions tab's actions on a row (Task 12): attach, watch, resume,
// stop, forget and copy. Until Task 12 fills them in they do nothing.

// attach hands the terminal to s, watching when watch is set.
func (t *sessionsTab) attach(s client.Session, watch bool) tea.Cmd { return nil }

// resume starts a stopped session, or a conversation, again, and attaches.
func (t *sessionsTab) resume(r sessRow) tea.Cmd { return nil }

// stop asks first, then stops s.
func (t *sessionsTab) stop(s client.Session) overlay { return overlayClosed() }

// forget asks first, then forgets s's record.
func (t *sessionsTab) forget(s client.Session) overlay { return overlayClosed() }

// copyPath copies the folder s's conversation lives in.
func (t *sessionsTab) copyPath(s client.Session) tea.Cmd { return nil }
