//go:build linux || darwin

package sshd

import (
	"errors"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
)

/* ------------------------------------ n and p on a server's own terminals --- */

// attachShownOn waits until the one session of ids that has a viewer is
// want: the session an attach shows is the one it is a viewer of.
func attachShownOn(t *testing.T, r *commandsRig, want string, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var on []string
		for _, id := range ids {
			s, err := r.c.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Viewers) > 0 {
				on = append(on, id)
			}
		}
		if len(on) == 1 && on[0] == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the attach shows %v, want %s alone", on, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// On a server that runs its terminals itself, as foreground `rota serve`
// does, n and p go round the account's and shell terminals it lists, as
// they go round a daemon's held sessions: never to a shared terminal, which
// a name never finds either, nor to one that has ended. Before, its
// terminals saying no state, n said there was no other live session.
func TestNextGoesRoundTheTerminalsAServerRuns(t *testing.T) {
	r := commandsStart(t, commandsTty)
	c := r.signIn(r.me)
	api := r.open(t, "api")
	web := r.open(t, "web")
	old := r.open(t, "old")
	if err := r.c.Stop(old.ID); err != nil {
		t.Fatal(err)
	}
	sshdEventually(t, func() error {
		all, err := r.c.List()
		for _, s := range all {
			if s.ID == old.ID && s.Ended == nil {
				return errors.New("old has not ended")
			}
		}
		return err
	})
	shared := attachShare(t, "shared")
	everyone := []string{api.ID, web.ID, shared}

	a := attachOpen(t, c, "attach api", 80, 24)
	a.wait(0, "ready 80x24")
	attachShownOn(t, r, api.ID, everyone...)
	// Two to go round: n, n and n land on web, api and web, and p goes back.
	for _, step := range []struct {
		key  string
		want client.Session
	}{{"\x1cn", web}, {"\x1cn", api}, {"\x1cn", web}, {"\x1cp", api}} {
		a.typ(step.key)
		attachShownOn(t, r, step.want.ID, everyone...)
	}
	a.typ("\x1cd")
	if code := a.end(); code != 0 || a.err.String() != "rota: detached from api; attach api returns to it\r\n" {
		t.Errorf("Ctrl-\\ d after n and p: %d %q", code, a.err.String())
	}
	attachGivenBack(t, r)
}
