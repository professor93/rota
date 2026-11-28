package tui

import "github.com/professor93/rota/cmd/rota/client"

// newSessionForm is n's form, a new session (Task 13); live are the
// sessions listed now. Until Task 13 fills it in it is closed at once.
func newSessionForm(e *env, live []client.Session) overlay { return overlayClosed() }
