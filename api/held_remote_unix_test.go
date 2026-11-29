//go:build linux || darwin

package api

import (
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/holdwire"
)

// With terminal.remote_control on, a session started with Remote Control
// from the page, whose only Remote Control is rota's own one-word flag, is
// resumed and moved from the page as it was started: readied on its account
// as createTerminal readies one, the flag last and no guard, and audited the
// same way, by the name of who asked. Any other Remote Control in its arguments, a name in a
// word of its own, --rc, a second flag, an empty or a refused name, stays
// this machine's alone, refused before anything is readied.
func TestAPageStartedRemoteControlSessionResumesAndMovesFromThePage(t *testing.T) {
	var log logBuf
	p, held := heldChangeRig(t, nil, func(o *Options) {
		o.Terminal.RemoteControl = true
		o.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	heldLogin(t, p, time.Now().Add(time.Hour))
	audited := func(n int, account string) {
		t.Helper()
		var lines []string
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.Contains(line, `msg="terminal remote control"`) {
				lines = append(lines, line)
			}
		}
		if len(lines) != n {
			t.Fatalf("the audit log has %d Remote Control lines, want %d:\n%s", len(lines), n, log.String())
		}
		if last := lines[n-1]; !strings.Contains(last, " account="+account+" ") || !strings.HasSuffix(strings.TrimSpace(last), " by=token") {
			t.Fatalf("the audit line %q does not say account=%s by=token", last, account)
		}
	}
	const refused = "session rc was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach"
	for _, args := range [][]string{
		{"--remote-control", "laptop"},
		{"--rc"},
		{"--rc=laptop"},
		{"--remote-control=laptop", "--rc"},
		{"--remote-control", "--remote-control"},
		{"--remote-control="},
		{"--remote-control= laptop"},
		{"--remote-control=a\u202eb"},
		{"--remote-control", "--model", "opus"},
		{"--model", "opus", "--remote-control", "remote-control"},
	} {
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv, Args: args})
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusForbidden || doc["error"] != refused {
			t.Errorf("resuming %q: %d %v, want 403 %q", args, status, doc, refused)
		}
		heldMoveRefused(t, p, held, id, map[string]any{"account": 3, "confirm": true}, http.StatusForbidden, "", refused)
	}
	if p.storedRemoteControl(1) || p.storedRemoteControl(3) {
		t.Fatal("a refused resume or move turned an account's Remote Control on")
	}
	if _, err := os.Stat(held); err == nil {
		t.Fatal("a refused resume or move started a holder")
	}

	// Resumed: readied, the name in the flag's own word, last, and audited.
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv,
		Args: []string{"--model", "opus", "--remote-control=laptop"}})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resuming from the page: %d %v", status, doc)
	}
	if !p.storedRemoteControl(1) {
		t.Fatal("the resume did not ready account 1")
	}
	if r := heldRequest(t, held); r.Guard != "" || !slices.Equal(r.Args, []string{"--resume", heldChangeConv, "--model", "opus", "--remote-control=laptop"}) {
		t.Fatalf("the holder was handed %q (guard %q)", r.Args, r.Guard)
	}
	audited(1, "1")

	// Moved, stopped: readied on the target, and audited there.
	heldMoveWrite(t, p, 1, heldChangeConv2)
	mv := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv2, Args: []string{"--remote-control"}})
	if status, doc := heldChangePatch(p.harness, mv, map[string]any{"account": 3, "confirm": true}); status != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("moving from the page: %d %v", status, doc)
	}
	if !p.storedRemoteControl(3) {
		t.Fatal("the move did not ready account 3")
	}
	if r := heldRequest(t, held); r.Account != 3 || r.Guard != "" || !slices.Equal(r.Args, []string{"--resume", heldChangeConv2, "--remote-control"}) {
		t.Fatalf("the holder was handed #%d %q (guard %q)", r.Account, r.Args, r.Guard)
	}
	audited(2, "3")
}

// With terminal.remote_control off, rota's own flag is no different: a
// resume or a move over TCP is refused, and nothing is readied.
func TestAPageStartedRemoteControlSessionStaysThisMachinesWithTheKeyOff(t *testing.T) {
	p, held := heldChangeRig(t, nil)
	heldLogin(t, p, time.Now().Add(time.Hour))
	const refused = "session rc was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach"
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv, Args: []string{"--remote-control=laptop"}})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusForbidden || doc["error"] != refused {
		t.Errorf("resuming: %d %v, want 403 %q", status, doc, refused)
	}
	heldMoveRefused(t, p, held, id, map[string]any{"account": 3, "confirm": true}, http.StatusForbidden, "", refused)
	if p.storedRemoteControl(1) || p.storedRemoteControl(3) {
		t.Fatal("a refused resume or move turned an account's Remote Control on")
	}
}

// This machine's own user resuming or moving a session with Remote Control
// over the control socket is audited as a terminal started with it is,
// by=local; a session without it is not.
func TestARemoteControlSessionResumedOrMovedOverTheSocketIsAudited(t *testing.T) {
	var log logBuf
	p, _ := heldChangeRig(t, nil, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	heldLogin(t, p, time.Now().Add(time.Hour))
	local := p.door(&localControl)
	lines := func() []string {
		var out []string
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.Contains(line, `msg="terminal remote control"`) {
				out = append(out, line)
			}
		}
		return out
	}
	plain := heldChangeRecord(t, p, holdwire.Meta{Name: "plain", Conversation: heldChangeConv, Args: []string{"--model", "opus"}})
	if status, doc := heldChangePatch(local.harness, plain, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resuming a plain session over the socket: %d %v", status, doc)
	}
	if got := lines(); len(got) != 0 {
		t.Fatalf("a session without Remote Control is audited as one: %q", got)
	}
	heldChangeStop(t, p, plain)
	rc := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv, Args: []string{"--rc"}})
	if status, doc := heldChangePatch(local.harness, rc, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resuming over the socket: %d %v", status, doc)
	}
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], " account=1 ") || !strings.HasSuffix(strings.TrimSpace(got[0]), " by=local") {
		t.Fatalf("the resume's Remote Control audit lines: %q", got)
	}
	heldMoveWrite(t, p, 1, heldChangeConv2)
	mv := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv2, Args: []string{"--remote-control"}})
	if status, doc := heldChangePatch(local.harness, mv, map[string]any{"account": 3, "confirm": true}); status != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("moving over the socket: %d %v", status, doc)
	}
	if got := lines(); len(got) != 2 || !strings.Contains(got[1], " account=3 ") || !strings.HasSuffix(strings.TrimSpace(got[1]), " by=local") {
		t.Fatalf("the move's Remote Control audit lines: %q", got)
	}
}

// A live session started with Remote Control from the page moves from the
// page too: the target readied before the move, the flag last, and the move
// audited as a terminal started with Remote Control is.
func TestAPageStartedRemoteControlSessionMovesLiveFromThePage(t *testing.T) {
	var log logBuf
	p, held := heldChangeRig(t, nil, func(o *Options) {
		o.Terminal.RemoteControl = true
		o.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	heldLogin(t, p, time.Now().Add(time.Hour))
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := p.start(map[string]any{"account": 1, "remote_control": "phone"})["id"].(string)
	p.waitFor(id, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3, "confirm": true}); status != http.StatusOK {
		t.Fatalf("moving a live session from the page: %d %v", status, doc)
	}
	if !p.storedRemoteControl(3) {
		t.Fatal("the move did not ready account 3")
	}
	if r := heldRequest(t, held); r.Account != 3 || r.Guard != "" || !slices.Equal(r.Args, []string{"--resume", heldChangeConv, "--remote-control=phone"}) {
		t.Fatalf("the holder was handed #%d %q (guard %q)", r.Account, r.Args, r.Guard)
	}
	var lines []string
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.Contains(line, `msg="terminal remote control"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 || !strings.Contains(lines[1], " account=3 ") || !strings.HasSuffix(strings.TrimSpace(lines[1]), " by=token") {
		t.Fatalf("the Remote Control audit lines:\n%s", strings.Join(lines, "\n"))
	}
}
