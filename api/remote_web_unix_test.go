//go:build linux || darwin

package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// With terminal.remote_control on, a control principal over TCP may start a
// terminal with remote_control, true or the session's name, for an account
// named or the rotation's choice. It is readied exactly as over the control
// socket: the account's setting turned on first, Claude Code's flag added
// last, and no guard. The audit log names who did it. The watch role never
// may, and everything else stays the control socket's alone: env, arguments
// asking for Remote Control themselves, --settings rota cannot read, and a
// change to the account's setting.
func TestRemoteControlFromTheWebWhereTheServerTakesIt(t *testing.T) {
	const (
		wantRemoteLocal = "remote_control is taken only over the control socket"
		wantEnvLocal    = "env is taken only over the control socket"
	)
	var log logBuf
	held := t.TempDir() + "/request.json"
	p := withHeld(t, []string{"FAKE_HOLDER_LOG=" + held}, func(o *Options) {
		o.Terminal.RemoteControl = true
		o.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	// Remote Control needs the account's own stored login, as it would
	// over the control socket.
	heldLogin(t, p, time.Now().Add(time.Hour))
	start := func(h *terms, token string, body map[string]any) (int, string) {
		resp, raw := h.as(token, "POST", "/v1/terminals", body)
		return resp.StatusCode, string(raw)
	}
	tail := func(args []string, n int) []string { return args[max(0, len(args)-n):] }

	// A token with the control role, naming the account and the session.
	if code, raw := start(p, p.alice, map[string]any{"account": 1, "remote_control": "laptop", "args": []string{"--model", "opus"}}); code != http.StatusCreated {
		t.Fatalf("alice with remote_control \"laptop\" answers %d %s, want 201", code, raw)
	}
	if !p.storedRemoteControl(1) {
		t.Fatal("alice's remote_control did not ready account 1")
	}
	r := heldRequest(t, held)
	if r.Guard != "" || !slices.Equal(r.Args, []string{"--model", "opus", "--remote-control", "laptop"}) {
		t.Fatalf("the holder was handed %q (guard %q), want the arguments, then --remote-control laptop, and no guard", r.Args, r.Guard)
	}
	if got := log.String(); !strings.Contains(got, "msg=\"terminal remote control\"") || !strings.Contains(got, "account=1 by=alice") {
		t.Fatalf("the audit log does not name alice for account 1's Remote Control:\n%s", got)
	}

	// A user, through LocalHandler, on the rotation's choice: readied the
	// same way, the setting turned on again first.
	p.remoteOff(1)
	carol := p.door(&Principal{Name: "carol", Role: RoleControl, Via: "user"})
	if code, raw := start(carol, "", map[string]any{"remote_control": true}); code != http.StatusCreated {
		t.Fatalf("carol on the rotation's choice answers %d %s, want 201", code, raw)
	}
	if !p.storedRemoteControl(1) {
		t.Fatal("carol's remote_control did not ready the rotation's choice")
	}
	if r := heldRequest(t, held); r.Guard != "" || !slices.Equal(tail(r.Args, 1), []string{"--remote-control"}) {
		t.Fatalf("the holder was handed %q (guard %q), want --remote-control last and no guard", r.Args, r.Guard)
	}
	if got := log.String(); !strings.Contains(got, "by=carol") || strings.Count(got, "msg=\"terminal remote control\"") != 2 {
		t.Fatalf("the audit log does not name carol:\n%s", got)
	}

	// The watch role never may; nothing is readied.
	p.remoteOff(1)
	if code, raw := start(p, p.watch, map[string]any{"account": 1, "remote_control": true}); code != http.StatusForbidden {
		t.Errorf("the watch role with remote_control answers %d %s, want 403", code, raw)
	}
	looker := p.door(&Principal{Name: "looker", Role: RoleWatch, Via: "user"})
	if code, raw := start(looker, "", map[string]any{"account": 1, "remote_control": true}); code != http.StatusForbidden {
		t.Errorf("a watching user with remote_control answers %d %s, want 403", code, raw)
	}

	// Still the control socket's alone.
	for _, args := range remoteSpellings {
		if code, raw := start(p, p.alice, map[string]any{"account": 1, "args": args}); code != http.StatusForbidden || errorOf(raw) != tcpRefusal(args) {
			t.Errorf("alice with args %q answers %d %s, want 403 %q", args, code, raw, tcpRefusal(args))
		}
	}
	missing := t.TempDir() + "/missing.json"
	if code, raw := start(p, p.alice, map[string]any{"account": 1, "remote_control": true, "args": []string{"--settings", missing}}); code != http.StatusForbidden || errorOf(raw) != wantSettingsLocal {
		t.Errorf("alice with remote_control and unreadable --settings answers %d %s, want 403 %q", code, raw, wantSettingsLocal)
	}
	if code, raw := start(p, p.alice, map[string]any{"account": 1, "remote_control": true, "env": []string{"PATH=/bin"}}); code != http.StatusForbidden || errorOf(raw) != wantEnvLocal {
		t.Errorf("alice with env answers %d %s, want 403 %q", code, raw, wantEnvLocal)
	}
	if resp, raw := p.as(p.alice, "PATCH", "/v1/accounts/1", map[string]any{"remote_control": true}); resp.StatusCode != http.StatusForbidden || errorOf(string(raw)) != wantRemoteLocal {
		t.Errorf("alice turning the setting on answers %d %s, want 403 %q", resp.StatusCode, raw, wantRemoteLocal)
	}
	if p.storedRemoteControl(1) {
		t.Fatal("a refused request turned account 1's remote control on")
	}

	// The page is told the server takes it.
	resp, raw := p.as(p.alice, "GET", "/v1/schema", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"remote_control":true`) {
		t.Fatalf("the schema does not say remote_control is taken: %d %s", resp.StatusCode, raw)
	}
}

// Off, which is the default, a token's remote_control is refused in the
// sentence it always was, and the schema says it is not taken.
func TestRemoteControlFromTheWebIsOffByDefault(t *testing.T) {
	const wantRemoteLocal = "remote_control is taken only over the control socket"
	p := withTerminals(t)
	resp, raw := p.as(p.alice, "POST", "/v1/terminals", map[string]any{"account": 1, "remote_control": true})
	if resp.StatusCode != http.StatusForbidden || errorOf(string(raw)) != wantRemoteLocal {
		t.Fatalf("alice with remote_control answers %d %s, want 403 %q", resp.StatusCode, raw, wantRemoteLocal)
	}
	if p.storedRemoteControl(1) {
		t.Fatal("a refused remote_control turned the setting on")
	}
	resp, raw = p.as(p.alice, "GET", "/v1/schema", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"remote_control":false`) {
		t.Fatalf("the schema does not say remote_control is not taken: %d %s", resp.StatusCode, raw)
	}
}
