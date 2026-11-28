package attach

import (
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
)

// Live is a held session that says it is live and attachable, or a terminal
// the server runs itself, an account's CLI or a shell, until it has ended:
// what n and p go round, on a daemon and on foreground `rota serve` alike.
func TestLiveIsWhatNAndPGoRound(t *testing.T) {
	ended := time.Now()
	for _, x := range []struct {
		s    client.Session
		live bool
	}{
		{client.Session{State: "live", Attachable: true}, true},
		{client.Session{State: "live"}, false}, // one this rota cannot attach to
		{client.Session{State: "ended", Ended: &ended}, false},
		{client.Session{State: "resuming", Attachable: true}, false},
		{client.Session{Kind: "account"}, true}, // foreground serve's own
		{client.Session{Kind: "shell"}, true},
		{client.Session{Kind: "account", Ended: &ended}, false},
		{client.Session{Kind: "shared"}, false}, // its label is its sharer's
		{client.Session{}, false},
	} {
		if got := Live(x.s); got != x.live {
			t.Errorf("Live(%+v) = %v, want %v", x.s, got, x.live)
		}
	}
}

// On a server whose terminals say no state, as foreground `rota serve`'s
// do, n goes to the next of its own terminals and passes over a shared one
// and one that has ended; before, it said there was no other live session.
func TestNextGoesRoundAServersOwnTerminals(t *testing.T) {
	runKnobs(t)
	term := runNewTerm(80, 24)
	own := func(id string, i int, kind string) client.Session {
		s := runSession(id, i)
		s.State, s.Status, s.Attachable, s.Kind = "", "", false, kind
		return s
	}
	ended := time.Now()
	gone := own("d", 3, "shell")
	gone.Ended = &ended
	src := runNewSrc(own("a", 0, "account"), own("s", 1, "shared"), own("b", 2, "shell"), gone)
	for _, id := range []string{"a", "b", "a"} {
		src.add(runNewLink(id, 80, 24))
	}
	done := runAttach(t.Context(), term, src, "a", Options{})
	runWait(t, "a opened", func() bool { return len(src.gotOpens()) == 1 })
	for n := 2; n <= 3; n++ {
		term.typ(t, "\x1cn")
		runWait(t, "the next open", func() bool { return len(src.gotOpens()) == n })
	}
	if got := src.gotOpens(); len(got) != 3 || got[1] != "b" || got[2] != "a" {
		t.Errorf("opened %v, want a b a", got)
	}
	term.typ(t, "\x1cd")
	runResult(t, done)
}
