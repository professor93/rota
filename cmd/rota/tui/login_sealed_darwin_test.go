package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/internal/claudecode"
)

// A sign-in the TUI finishes over a home whose keychain item Claude Code
// sealed is kept out of that home, and the TUI says why as it finishes, from
// the answer's warning: its own server's log is read by nobody.
func TestTheFlowSaysASealedHoldAsItFinishes(t *testing.T) {
	claudecode.Security = func(_ context.Context, args ...string) ([]byte, int, error) {
		if args[0] == "delete-generic-password" {
			return nil, 0, nil
		}
		if strings.HasSuffix(args[len(args)-1], "-overflow-a") || strings.HasSuffix(args[len(args)-1], "-overflow-b") {
			return []byte("sealed\n"), 0, nil
		}
		return []byte(`{"mcpOAuth":{"srv":{"accessToken":"mcp-secret"}},"keychainOverflow":{"slot":"a","key":"k3y"}}` + "\n"), 0, nil
	}
	t.Cleanup(claudecode.StandIn)
	approvals(t, map[string][2]string{"AS12": {"u12", "a@x"}})
	r := backendHTTPServe(t, api.RoleControl, seedStore(t, `{"accounts":[
	 {"id":12,"provider":"claude","email":"a@x","uuid":"u12","order":1,"token":{"accessToken":"tok-12","refreshToken":"R12"}}]}`))
	shellRegistry(t)
	register(tabsAccounts, newAccounts)
	m := shellModel(t, r.b, &fakeTicks{clock: time.Now()})
	loginSettle(t, m, tea.BatchMsg{m.Init()}, size(80, 24))
	loginSettle(t, m, selectMsg{Account: 12})
	loginSettle(t, m, press("l")...)
	loginSettle(t, m, press("enter")...)
	seen := loginSettle(t, m, tea.PasteMsg{Content: "AS12"})
	loginToasted(t, seen, "Refreshed #12 a@x")
	held := false
	for _, s := range loginToasts(seen) {
		if strings.Contains(s, "MCP server sign-ins and plugin secrets") && strings.Contains(s, "`rota login 12`") {
			held = true
		}
	}
	if !held {
		t.Fatalf("the sealed hold is not said as the sign-in finishes: %q", loginToasts(seen))
	}
}
