package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/professor93/rota/cmd/rota/client"
)

// The Sessions and Services tabs in the whole TUI, as the store goldens
// draw Accounts: the real API on a throwaway store for the shell, the
// header and the accounts, and the two tabs over the fakes the daemon's
// sessions and services are drawn from in their own tests, holding the
// same fixtures (Task 8's fakes, Task 10's and Task 15's fixtures).

// storeGoldenP4 is storeGoldenModel with Sessions and Services over the
// fakes, the tab at place shown, at w×h.
func storeGoldenP4(t *testing.T, place, w, h int) string {
	t.Helper()
	ss := &fakeSessions{
		SessionsFn:      func(context.Context) ([]client.Session, error) { return sessionsFixture(), nil },
		ConversationsFn: func(context.Context) ([]Conversation, error) { return sessionsConvs(), nil },
		Def:             Defaults{Store: "/home/me/.rota"},
	}
	running := servicesRunning()
	m, _ := storeGoldenModel(t, p4FakesNow, w, h, func(o *Options) {
		o.Sessions, o.Services = ss, servicesServing(&running)
	})
	loginSettle(t, m, press(fmt.Sprint(place/10))...)
	return storeGoldenScreen(m)
}

func TestStoreGoldenSessionsAtThreeSizes(t *testing.T) {
	for _, sz := range [][2]int{{60, 20}, {80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			screen := storeGoldenP4(t, tabsSessions, sz[0], sz[1])
			for _, want := range []string{"Accounts  Sessions  Ask  Services", "Live · 2", "refactor", "Conversations · 2"} {
				if !strings.Contains(screen, want) {
					t.Fatalf("the screen lacks %q:\n%s", want, screen)
				}
			}
			golden(t, fmt.Sprintf("store-sessions-%dx%d", sz[0], sz[1]), screen)
		})
	}
}

func TestStoreGoldenServicesAt80x24(t *testing.T) {
	screen := storeGoldenP4(t, tabsServices, 80, 24)
	for _, want := range []string{"Accounts  Sessions  Ask  Services", "Daemon", "pid 4123", "refactor: local (control)"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("the screen lacks %q:\n%s", want, screen)
		}
	}
	golden(t, "store-services-80x24", screen)
}
