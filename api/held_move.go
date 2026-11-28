package api

import "net/http"

// moveHeld moves a held session to another claude account. It is not built
// yet: every move is refused, and the session is left as it was.
func (s *Server) moveHeld(r *http.Request, id string, ch *termChange) (*termSession, error) {
	return nil, heldChangeRefuse(http.StatusConflict, "not_held", "moving a session is not built yet")
}
