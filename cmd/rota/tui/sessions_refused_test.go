package tui

import (
	"errors"
	"net/http"
	"testing"

	"github.com/professor93/rota/cmd/rota/client"
)

// An attach the program refuses as it makes it, a server with no place
// left, say, is refused by Attach itself, before anything is handed the
// terminal.
func TestAnAttachRefusedAsItIsMadeIsAnError(t *testing.T) {
	c, stop := client.InProcess(http.NotFoundHandler())
	t.Cleanup(stop)
	full := errors.New("the server has no place left for another attach")
	b := NewSessions(SessionsConfig{
		Dial:   func(bool) (*client.Client, bool, error) { return c, false, nil },
		Attach: func(*client.Client, string, bool) (Attachment, error) { return nil, full },
	})
	a, err := b.Attach("t-api", false)
	if !errors.Is(err, full) || a != nil {
		t.Fatalf("a refused attach gave %v, %v; want nothing and the refusal", a, err)
	}
}
