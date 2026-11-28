package api

import "net/http"

// moveLive moves a live held session to the account p names. It is not
// built yet: a live session is refused and left running as it was, and it
// moves once its CLI is stopped.
func (s *Server) moveLive(r *http.Request, ts *termSession, p *movePlan) (*termSession, error) {
	return nil, heldChangeRefuse(http.StatusConflict, "running", "a live session moves once its CLI is stopped; s stops it")
}
