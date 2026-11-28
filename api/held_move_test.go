package api

import (
	"slices"
	"testing"

	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
)

// What a move costs is asked of the two accounts' organizations and of
// whether the session is live: nothing for a stopped session within one
// organization, the thinking when the organizations differ or either is
// not known (an account removed is not known), and the turn for a live one.
func TestTheCostsOfAMove(t *testing.T) {
	in := func(org string) *rota.Account { return &rota.Account{ID: 3, Provider: "claude", Org: org} }
	for _, c := range []struct {
		what     string
		live     bool
		from, to *rota.Account
		want     []string
	}{
		{"stopped, one organization", false, in("o1"), in("o1"), nil},
		{"stopped, two organizations", false, in("o1"), in("o2"), []string{"organization"}},
		{"stopped, the session's unknown", false, in(""), in("o1"), []string{"organization_unknown"}},
		{"stopped, the target's unknown", false, in("o1"), in(""), []string{"organization_unknown"}},
		{"stopped, from a removed account", false, nil, in("o1"), []string{"organization_unknown"}},
		{"live, one organization", true, in("o1"), in("o1"), []string{"turn"}},
		{"live, two organizations", true, in("o1"), in("o2"), []string{"turn", "organization"}},
		{"live, from a removed account", true, nil, in("o1"), []string{"turn", "organization_unknown"}},
	} {
		if got := moveCosts(c.live, c.from, c.to); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// The confirm says what the move is and each of its costs, in the words of
// the HTTP contract, joined by single spaces.
func TestTheConfirmSaysWhatItCosts(t *testing.T) {
	to := &rota.Account{ID: 13, Provider: "claude", Email: "home@x.com"}
	const (
		ask  = "Move fix-it to #13 home@x.com?"
		turn = "Its CLI is stopped and starts again there on the same conversation; whatever it is doing in this turn is lost."
	)
	for _, c := range []struct {
		costs []string
		want  string
	}{
		{nil, ask},
		{[]string{"turn"}, ask + " " + turn},
		{[]string{"organization"}, ask + " #13 home@x.com is in another organization: " + holdwire.MoveThinking},
		{[]string{"organization_unknown"},
			ask + " rota cannot tell whether #13 home@x.com is in the same organization: " + holdwire.MoveThinking},
		{[]string{"turn", "organization"}, ask + " " + turn + " #13 home@x.com is in another organization: " + holdwire.MoveThinking},
		{[]string{"turn", "organization_unknown"},
			ask + " " + turn + " rota cannot tell whether #13 home@x.com is in the same organization: " + holdwire.MoveThinking},
	} {
		if got := moveSentence("fix-it", to, c.costs); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.costs, got, c.want)
		}
	}
}
