package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
)

// These are about PATCH /v1/terminals/{id} as a route: who may send it,
// where it is, and what a body may say. What it does to a held session is
// held_change_unix_test.go's.

// heldChangeWatch is a watch principal's token on heldChangeServer.
const heldChangeWatch = "watch-token-pppp"

// heldChangeServer is a server with the terminal group on, or off, and a
// watch token beside its own control one. It holds no sessions.
func heldChangeServer(t *testing.T, terminal bool) *harness {
	t.Helper()
	sum := sha256.Sum256([]byte(heldChangeWatch))
	return newHarness(t, Options{
		Tokens: []TokenPrincipal{{Name: "looker", Role: RoleWatch, SHA256: hex.EncodeToString(sum[:])}},
		Routes: &Routes{API: true, Health: true, WebSocket: true, Terminal: terminal},
	})
}

// The route is control, in the terminal group: a watch principal is
// refused, a server whose terminal group is off has no such path, and a
// caller on the control socket from inside a held session, who only ever
// watches, is refused like any watcher.
func TestTheRouteIsControlAndInTheTerminalGroup(t *testing.T) {
	if role, ok := roleFor["PATCH /v1/terminals/{id}"]; !ok || role != RoleControl {
		t.Fatalf("the role table says %v (%v) for PATCH /v1/terminals/{id}, want control", role, ok)
	}
	h := heldChangeServer(t, true)
	const path = "/v1/terminals/0123456789abcdef"
	body := `{"resume":true}`
	if code, raw := ask(h.handler, "PATCH", path, body, "Authorization", "Bearer "+heldChangeWatch); code != http.StatusForbidden {
		t.Errorf("a watch principal's PATCH answers %d %s, want 403", code, raw)
	}
	if code, raw := ask(h.api.LocalHandler(&localWatch), "PATCH", path, body); code != http.StatusForbidden || errorOf(raw) != callerWatchOnly {
		t.Errorf("the control socket's watch principal's PATCH answers %d %s, want 403 %q", code, raw, callerWatchOnly)
	}
	off := heldChangeServer(t, false)
	if code, raw := ask(off.handler, "PATCH", path, body, "Authorization", "Bearer "+off.token); code != http.StatusNotFound {
		t.Errorf("with the terminal group off, PATCH answers %d %s, want 404", code, raw)
	}
}

// A change is exactly one of resume, account and forget; confirm goes with
// account alone, and forget takes nothing beside it. Each is refused before
// anything is looked up, in its own words, and an unknown key is refused
// too.
func TestAChangeIsOneThing(t *testing.T) {
	h := heldChangeServer(t, true)
	for _, c := range []struct{ body, want string }{
		{`{}`, "a change to a terminal is one of resume, account or forget"},
		{`{"resume":true,"forget":true}`, "a change to a terminal is one of resume, account or forget"},
		{`{"resume":true,"account":3}`, "a change to a terminal is one of resume, account or forget"},
		{`{"resume":false}`, "a change to a terminal is one of resume, account or forget"},
		{`{"x":1}`, ""},
		{`{"resume":true,"confirm":true}`, "confirm goes with account"},
		{`{"forget":true,"confirm":true}`, "confirm goes with account"},
		{`{"forget":true,"cols":80}`, "forget takes nothing else"},
		{`{"forget":true,"rows":24}`, "forget takes nothing else"},
		{`{"forget":true,"env":["PATH=/bin"]}`, "forget takes nothing else"},
	} {
		code, raw := ask(h.handler, "PATCH", "/v1/terminals/0123456789abcdef", c.body, "Authorization", "Bearer "+h.token)
		if code != http.StatusBadRequest || (c.want != "" && errorOf(raw) != c.want) || errorOf(raw) == "" {
			t.Errorf("%s answers %d %s, want 400 %q", c.body, code, raw, c.want)
		}
	}
}

// A server that runs its terminals itself, foreground serve, holds no
// session to change, and says so with not_held, whatever the id.
func TestAForegroundServerHoldsNothingToChange(t *testing.T) {
	h := heldChangeServer(t, true)
	for _, body := range []string{`{"resume":true}`, `{"forget":true}`, `{"account":3}`} {
		code, raw := ask(h.handler, "PATCH", "/v1/terminals/0123456789abcdef", body, "Authorization", "Bearer "+h.token)
		if code != http.StatusConflict || heldChangeReason(raw) != "not_held" || errorOf(raw) != heldChangeNotHeld {
			t.Errorf("%s on a foreground server answers %d %s, want 409 not_held", body, code, raw)
		}
	}
}

// heldChangeReason is the reason an answer refused with.
func heldChangeReason(body string) string {
	var doc struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(body), &doc)
	return doc.Reason
}
