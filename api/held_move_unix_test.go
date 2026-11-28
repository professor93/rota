//go:build linux || darwin

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/professor93/rota/internal/events"
	"github.com/professor93/rota/internal/holdwire"
)

// These are about moving a held session to another claude account through
// PATCH /v1/terminals/{id} {"account":N}, on the fake holder. The harness's
// accounts are 1 (claude, a@x), 2 (codex), 3 (claude, b@x) and 4 (claude,
// dead). Their Remote Control is off unless a case says otherwise, so a
// moved session is handed sec-rc's guard --settings at both ends of its
// arguments, with --resume first among the rest.

/* ------------------------------------------------------------ the harness --- */

// heldMoveOrgs puts the claude accounts in the organizations orgs names, by
// id, and has each keep its conversations in its own home, so a move is a
// copy from one home to the other.
func heldMoveOrgs(t *testing.T, p *terms, orgs map[int]string) {
	t.Helper()
	heldMoveAccounts(t, p, func(id int, a map[string]any) bool {
		if a["provider"] == "claude" {
			a["sessions"] = "own"
			if org, ok := orgs[id]; ok {
				a["org"] = org
			}
		}
		return true
	})
}

// heldMoveAccounts rewrites the store's accounts: edit changes each one in
// place, and drops it by answering false.
func heldMoveAccounts(t *testing.T, p *terms, edit func(id int, a map[string]any) bool) {
	t.Helper()
	path := filepath.Join(p.dir, "accounts.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var kept []any
	for _, a := range doc["accounts"].([]any) {
		a := a.(map[string]any)
		if edit(int(a["id"].(float64)), a) {
			kept = append(kept, a)
		}
	}
	doc["accounts"] = kept
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// heldMoveTranscript is where conversation conv is in account id's home, as
// Claude Code files it.
func heldMoveTranscript(t *testing.T, p *terms, id int, conv string) string {
	t.Helper()
	st, err := p.api.openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := st.Find(id)
	if a == nil {
		t.Fatalf("no account %d", id)
	}
	return filepath.Join(st.Home(a), "projects", "-tmp-x", conv+".jsonl")
}

// heldMoveWrite writes conversation conv into account id's home.
func heldMoveWrite(t *testing.T, p *terms, id int, conv string) string {
	t.Helper()
	path := heldMoveTranscript(t, p, id, conv)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"`+conv+`","cwd":"/tmp/x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// heldMoveMeta is a session's record as it is on disk, to tell that a
// refused move left it exactly as it was.
func heldMoveMeta(t *testing.T, p *terms, id string) []byte {
	t.Helper()
	raw, err := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id)))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// heldMoveOn is the id of the account a description says the session is
// on, or 0.
func heldMoveOn(doc map[string]any) int {
	a, _ := doc["account"].(map[string]any)
	id, _ := a["id"].(float64)
	return int(id)
}

// heldMoveRefused sends a move that must be refused, and checks the answer,
// that the record is exactly as it was, and that no holder was started.
func heldMoveRefused(t *testing.T, p *terms, log, id string, body map[string]any, status int, reason, msg string) map[string]any {
	t.Helper()
	before := heldMoveMeta(t, p, id)
	got, doc := heldChangePatch(p.harness, id, body)
	if got != status || doc["error"] != msg || (reason != "" && doc["reason"] != reason) {
		t.Errorf("%v: %d %v, want %d %s %q", body, got, doc, status, reason, msg)
	}
	if after := heldMoveMeta(t, p, id); !bytes.Equal(before, after) {
		t.Errorf("%v: a refused move changed the record:\n%s\n%s", body, before, after)
	}
	if _, err := os.Stat(log); err == nil {
		t.Errorf("%v: a refused move started a holder: %+v", body, heldRequest(t, log))
	}
	return doc
}

/* ---------------------------------------------------------------- moving --- */

// A stopped session moves to another claude account of its organization
// with no confirm: under the same id, on the same conversation, its
// transcript copied to the target's home, and its arguments rebuilt there,
// behind the guard for an account whose Remote Control is off and with no
// guard for one whose setting is on.
func TestMoveAStoppedSessionToAnotherClaudeAccount(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv, Args: []string{"--model", "opus", "fix it"}})

	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3, "cols": 100, "rows": 30})
	if status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	wants(t, "the moved session", doc, map[string]any{"id": id, "state": "live", "conversation": heldChangeConv,
		"cols": 100.0, "rows": 30.0})
	if on := heldMoveOn(doc); on != 3 {
		t.Fatalf("the moved session is on #%d, want #3", on)
	}
	if _, err := os.Stat(heldMoveTranscript(t, p, 3, heldChangeConv)); err != nil {
		t.Fatalf("the transcript is not in the target's home: %v", err)
	}
	r := heldRequest(t, log)
	want := []string{"--resume", heldChangeConv, "--model", "opus"}
	if r.ID != id || r.Account != 3 || heldGuard(t, p, r) == nil || !slices.Equal(guardRest(r.Args), want) {
		t.Fatalf("the holder was handed %s on #%d %q, want %s on #3 with the guard around %q", r.ID, r.Account, r.Args, id, want)
	}
	if r.Conversation != heldChangeConv || r.Cols != 100 || r.Rows != 30 {
		t.Fatalf("the holder was handed conversation %q at %dx%d", r.Conversation, r.Cols, r.Rows)
	}
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("the moved session is listed %d times", n)
	}

	// With the target's Remote Control on, there is no guard.
	heldChangeStop(t, p, id)
	p.turnOn(3)
	heldMoveWrite(t, p, 1, heldChangeConv2)
	on := heldChangeRecord(t, p, holdwire.Meta{Name: "on", Conversation: heldChangeConv2})
	if status, doc := heldChangePatch(p.harness, on, map[string]any{"account": 3}); status != http.StatusOK {
		t.Fatalf("move to an account with Remote Control on: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Account != 3 || r.Guard != "" || !slices.Equal(r.Args, []string{"--resume", heldChangeConv2}) {
		t.Fatalf("with Remote Control on, the holder was handed #%d %q (guard %q)", r.Account, r.Args, r.Guard)
	}
}

// A move to an account of another organization costs Claude's earlier
// thinking, so it is asked first, in the server's own words, and nothing
// is started until it is confirmed.
func TestAMoveAcrossOrganizationsAsksFirst(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o2"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	doc := heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusConflict, "confirm",
		"Move mv to #3 b@x? #3 b@x is in another organization: "+holdwire.MoveThinking)
	if w, _ := doc["warnings"].([]any); len(w) != 1 || w[0] != "organization" {
		t.Fatalf("the warnings are %v, want [organization]", doc["warnings"])
	}
	if _, err := os.Stat(heldMoveTranscript(t, p, 3, heldChangeConv)); err == nil {
		t.Fatal("a move asked to be confirmed copied the transcript")
	}
	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3, "confirm": true})
	if status != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("confirmed: %d %v", status, doc)
	}
}

// A move that Remote Control would refuse is refused before it is asked to
// be confirmed, and the target's setting is left as it was.
func TestAMoveThatWouldBeRefusedIsRefusedBeforeItAsks(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o2"})
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv, Args: []string{"--remote-control"}})
	heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusForbidden, "",
		"session rc was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach")
	if p.storedRemoteControl(3) {
		t.Fatal("a refused move turned the target's Remote Control on")
	}
}

// A claude conversation cannot be read by another provider's CLI, so a
// move to one is refused by name.
func TestAMoveAcrossProvidersIsRefusedByName(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	heldMoveRefused(t, p, log, id, map[string]any{"account": 2}, http.StatusConflict, "provider",
		"session mv is a claude session and account 2 is a codex account; no CLI can read another's conversation")
}

// A move to the account the session is on already is a mistake in the
// request.
func TestAMoveToItsOwnAccountIsABadRequest(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	heldMoveRefused(t, p, log, id, map[string]any{"account": 1, "confirm": true}, http.StatusBadRequest, "",
		"session mv is on account 1 already")
}

// A move to an account that could not be launched, or that does not
// exist, changes nothing.
func TestAMoveToADeadAccountChangesNothing(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	before := heldMoveMeta(t, p, id)
	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 4, "confirm": true})
	if status != http.StatusConflict || doc["error"] == nil {
		t.Errorf("a dead account: %d %v, want 409 with why", status, doc)
	}
	if after := heldMoveMeta(t, p, id); !bytes.Equal(before, after) {
		t.Errorf("a move to a dead account changed the record")
	}
	if _, err := os.Stat(log); err == nil {
		t.Errorf("a move to a dead account started a holder")
	}
	heldMoveRefused(t, p, log, id, map[string]any{"account": 99, "confirm": true}, http.StatusNotFound, "", "no account 99")
}

// Only a claude session moves: rota knows a conversation only from Claude
// Code's own registry.
func TestOnlyClaudeSessionsMove(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Kind: holdwire.KindAccount, Account: 2, Provider: "codex", Conversation: heldChangeConv})
	heldMoveRefused(t, p, log, id, map[string]any{"account": 3, "confirm": true}, http.StatusConflict, "conversation",
		"only a Claude Code session resumes: rota knows its conversation from Claude Code's own registry")
}

// A session whose account has been removed still moves: that account's
// organization is not known any more, so the move is asked first, and
// then started on the target.
func TestAMoveFromARemovedAccountStillStarts(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	heldMoveAccounts(t, p, func(id int, _ map[string]any) bool { return id != 1 })
	doc := heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusConflict, "confirm",
		"Move mv to #3 b@x? rota cannot tell whether #3 b@x is in the same organization: "+holdwire.MoveThinking)
	if w, _ := doc["warnings"].([]any); len(w) != 1 || w[0] != "organization_unknown" {
		t.Fatalf("the warnings are %v, want [organization_unknown]", doc["warnings"])
	}
	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3, "confirm": true})
	if status != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("confirmed: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Account != 3 || !slices.Equal(guardRest(r.Args), []string{"--resume", heldChangeConv}) {
		t.Fatalf("the holder was handed #%d %q", r.Account, r.Args)
	}
}

// A stopped session moved is said as moved, on the account it moved to.
func TestAStoppedMoveIsSaidAsAMove(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3}); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, e := range sessOf(p.api, events.SessionStarted, id) {
			if e.Reason == whyMoved && e.Account == 3 {
				return
			}
		}
	}
	t.Fatalf("no session.started with reason moved on #3: %+v", sessOf(p.api, events.SessionStarted, id))
}

/* ------------------------------------------------- one at a time, and live --- */

// A stopped session's move is a resume on another account: claimed with its
// conversation, listed as resuming on its way, and of two moves at once
// only one starts a holder.
func TestTwoMovesOfAStoppedSessionStartOneHolder(t *testing.T) {
	var started atomic.Int32
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=2s"}, func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			started.Add(1)
			return hold()
		}
	})
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	first := heldChangeLater(p.harness, id, map[string]any{"account": 3})
	heldChangeOnItsWay(t, p, id)
	if doc := p.list()[id]; doc["state"] != "resuming" {
		t.Errorf("a stopped session on its way to another account is listed %v, want resuming", doc["state"])
	}
	second := <-heldChangeLater(p.harness, id, map[string]any{"account": 3})
	if second["status"] != http.StatusConflict || second["reason"] != "moving" {
		t.Errorf("a second move meanwhile: %v, want 409 moving", second)
	}
	if doc := <-first; doc["status"] != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("the first move: %v", doc)
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("%d holders were started, want one", n)
	}
}

// A live session's move costs the turn its CLI is in, so it is asked
// first, and the session runs on as it was meanwhile.
func TestAMoveOfALiveSessionSaysItsTurnIsLost(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := p.start(map[string]any{"account": 1, "label": "busy"})["id"].(string)
	p.waitFor(id, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3})
	want := "Move busy to #3 b@x? Its CLI is stopped and starts again there on the same conversation; whatever it is doing in this turn is lost."
	if status != http.StatusConflict || doc["reason"] != "confirm" || doc["error"] != want {
		t.Fatalf("a live move: %d %v, want 409 confirm %q", status, doc, want)
	}
	if w, _ := doc["warnings"].([]any); len(w) != 1 || w[0] != "turn" {
		t.Fatalf("the warnings are %v, want [turn]", doc["warnings"])
	}
	if doc := p.describe(id); doc["state"] != "live" || heldMoveOn(doc) != 1 {
		t.Fatalf("the session meanwhile: %v, want live on #1", doc)
	}
}
