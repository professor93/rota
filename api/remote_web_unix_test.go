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
// last, and no guard. The audit log names who did it, whether the setting
// had to be turned on or not. The watch role never may, and everything else
// stays the control socket's alone: env, arguments asking for Remote Control
// themselves, --settings rota cannot read, and a change to the account's
// setting.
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
	// audited is the audit log's lines with message msg.
	audited := func(msg string) []string {
		var out []string
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.Contains(line, `msg="`+msg+`"`) {
				out = append(out, line)
			}
		}
		return out
	}
	// names says there are n Remote Control lines, the last of them for
	// account and by, said on that line itself.
	names := func(n int, account, by string) {
		t.Helper()
		lines := audited("terminal remote control")
		if len(lines) != n {
			t.Fatalf("the audit log has %d Remote Control lines, want %d:\n%s", len(lines), n, log.String())
		}
		if last := lines[n-1]; !strings.Contains(last, " account="+account+" ") || !strings.HasSuffix(strings.TrimSpace(last), " by="+by) {
			t.Fatalf("the audit line %q does not say account=%s by=%s", last, account, by)
		}
	}

	// A token with the control role, naming the account and the session:
	// the name goes in the flag's own word.
	if code, raw := start(p, p.alice, map[string]any{"account": 1, "remote_control": "laptop", "args": []string{"--model", "opus"}}); code != http.StatusCreated {
		t.Fatalf("alice with remote_control \"laptop\" answers %d %s, want 201", code, raw)
	}
	if !p.storedRemoteControl(1) {
		t.Fatal("alice's remote_control did not ready account 1")
	}
	r := heldRequest(t, held)
	if r.Guard != "" || !slices.Equal(r.Args, []string{"--model", "opus", "--remote-control=laptop"}) {
		t.Fatalf("the holder was handed %q (guard %q), want the arguments, then --remote-control=laptop, and no guard", r.Args, r.Guard)
	}
	names(1, "1", "alice")
	if len(audited("remote control turned on")) != 1 {
		t.Fatalf("turning the setting on is not logged once:\n%s", log.String())
	}

	// Started again with the setting on already: audited by name all the
	// same, and nothing is turned on.
	long := strings.Repeat("n", 64)
	if code, raw := start(p, p.alice, map[string]any{"account": 1, "remote_control": long}); code != http.StatusCreated {
		t.Fatalf("alice with a 64-character name answers %d %s, want 201", code, raw)
	}
	if r := heldRequest(t, held); !slices.Equal(tail(r.Args, 1), []string{"--remote-control=" + long}) {
		t.Fatalf("the holder was handed %q, want --remote-control=%s last", r.Args, long)
	}
	names(2, "1", "alice")
	if len(audited("remote control turned on")) != 1 {
		t.Fatalf("a setting already on is logged as turned on again:\n%s", log.String())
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
	names(3, "1", "carol")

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

// remoteNameProbes are names that are not names: each would reach Claude
// Code as a flag of its own, or as more than one line. The first three are
// the review's probe of the name handed over as a word of its own.
var remoteNameProbes = []string{
	`--managed-settings={"permissions":{"defaultMode":"bypassPermissions"}}`,
	"--settings=/nonexistent/x.json",
	"--resume=30040947-e103-4d58-8b0d-46417297cb1b",
	"-n",
	"two\nlines",
	"a\ttab",
	"bell\x07",
	"del\x7f",
	"rlo\u202ename",
	"zero\u200bwidth",
	"ls\u2028ps",
	strings.Repeat("n", 65),
}

// A remote_control name that is not one is refused before anything is
// chosen or readied, from a control principal over TCP where the server
// takes remote_control, and over the control socket alike, in one sentence.
func TestARemoteControlNameIsOnlyAName(t *testing.T) {
	const want = "remote_control's name is at most 64 characters, does not start with -, and holds no control, format or line-break character"
	held := t.TempDir() + "/request.json"
	p := withHeld(t, []string{"FAKE_HOLDER_LOG=" + held}, func(o *Options) { o.Terminal.RemoteControl = true })
	heldLogin(t, p, time.Now().Add(time.Hour))
	local := p.door(&localControl)
	for name, h := range map[string]*terms{"alice over TCP": p, "the control socket": local} {
		token := p.alice
		if h == local {
			token = ""
		}
		for _, probe := range remoteNameProbes {
			resp, raw := h.as(token, "POST", "/v1/terminals", map[string]any{"account": 1, "remote_control": probe})
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(errorOf(string(raw)), want) {
				t.Errorf("%s with remote_control %q answers %d %s, want 400 %q", name, probe, resp.StatusCode, raw, want)
			}
		}
		if p.storedRemoteControl(1) {
			t.Fatalf("%s: a refused name turned account 1's remote control on", name)
		}
	}
	// A name is still a name, spaces and all.
	resp, raw := local.do("POST", "/v1/terminals", map[string]any{"account": 1, "remote_control": "  my laptop  "})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("the socket with remote_control \"my laptop\" answers %d %s, want 201", resp.StatusCode, raw)
	}
	if r := heldRequest(t, held); !slices.Contains(r.Args, "--remote-control=my laptop") {
		t.Fatalf("the holder was handed %q, want --remote-control=my laptop as one word", r.Args)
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

// The schema says Remote Control is taken only where the terminal group is
// on as well: the option alone opens nothing.
func TestTheSchemasRemoteControlNeedsTheTerminalGroup(t *testing.T) {
	h := newHarness(t, Options{Terminal: Terminal{RemoteControl: true}})
	resp, raw := h.do("GET", "/v1/schema", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"remote_control":false`) || !strings.Contains(string(raw), `"terminal":false`) {
		t.Fatalf("with no terminal group the schema says %d %s, want terminal and remote_control false", resp.StatusCode, raw)
	}
}
