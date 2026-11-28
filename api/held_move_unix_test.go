//go:build linux || darwin

package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
	return heldMoveRefusedBy(t, p, p.harness, log, id, body, status, reason, msg)
}

// heldMoveRefusedBy is heldMoveRefused sent through h: the control socket's
// door, say. An empty msg asks only that there is one.
func heldMoveRefusedBy(t *testing.T, p *terms, h *harness, log, id string, body map[string]any, status int, reason, msg string) map[string]any {
	t.Helper()
	before := heldMoveMeta(t, p, id)
	got, doc := heldChangePatch(h, id, body)
	if msg == "" {
		msg, _ = doc["error"].(string)
	}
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
// exist, changes nothing, and is refused before it is asked to be
// confirmed: nothing is copied to the dead account's home.
func TestAMoveToADeadAccountChangesNothing(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 4: "o2"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	before := heldMoveMeta(t, p, id)
	for _, body := range []map[string]any{{"account": 4}, {"account": 4, "confirm": true}} {
		status, doc := heldChangePatch(p.harness, id, body)
		if status != http.StatusConflict || doc["error"] == nil || doc["reason"] == "confirm" {
			t.Errorf("a dead account, %v: %d %v, want 409 with why, not a confirm", body, status, doc)
		}
	}
	if after := heldMoveMeta(t, p, id); !bytes.Equal(before, after) {
		t.Errorf("a move to a dead account changed the record")
	}
	if _, err := os.Stat(log); err == nil {
		t.Errorf("a move to a dead account started a holder")
	}
	if _, err := os.Stat(heldMoveTranscript(t, p, 4, heldChangeConv)); err == nil {
		t.Errorf("a move to a dead account copied the transcript to its home")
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

/* ------------------------------------------------ what a move leaves behind --- */

// A stopped session's move goes on from where its output got to, lets go of
// its claim once it has started, is audited as a move, and the session can
// stop and move back again.
func TestAMoveGoesOnFromItsEndAndLetsGo(t *testing.T) {
	var out logBuf
	p, log := heldChangeRig(t, nil, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv, End: 123,
		Args: []string{"--model", "opus", "fix it"}})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3}); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Offset != 123 {
		t.Fatalf("the moved holder goes on from %d, want the record's end, 123", r.Offset)
	}
	p.api.termsMu.Lock()
	_, pending := p.api.pending[id]
	_, resuming := p.api.resumingRecords[id]
	p.api.termsMu.Unlock()
	if pending || resuming {
		t.Fatalf("a move that started kept its claim: pending %v, resuming %v", pending, resuming)
	}
	wantLog := []string{`msg="terminal moved"`, "terminal=" + id, "account=3", "from=1", "by=token", "dropped=1"}
	says := func() bool {
		for _, w := range wantLog {
			if !strings.Contains(out.String(), w) {
				return false
			}
		}
		return true
	}
	for deadline := time.Now().Add(5 * time.Second); !says() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if !says() {
		t.Fatalf("the audit does not say %q:\n%s", wantLog, out.String())
	}

	heldChangeStop(t, p, id)
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 1}); status != http.StatusOK || heldMoveOn(doc) != 1 {
		t.Fatalf("moving it back: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Account != 1 || r.Offset < 123 {
		t.Fatalf("moved back, the holder was handed #%d from %d", r.Account, r.Offset)
	}
}

// heldMoveBetween has f run once, with the session id planned to move and
// nothing claimed yet.
func heldMoveBetween(t *testing.T, id string, f func()) {
	t.Helper()
	heldMovePlanned = func(got string) {
		if got == id {
			heldMovePlanned = func(string) {}
			f()
		}
	}
	t.Cleanup(func() { heldMovePlanned = func(string) {} })
}

// heldMoveCounted is heldChangeRig on accounts 1 and 3 of one organization,
// with a stopped session mv on heldChangeConv, counting every holder
// started.
func heldMoveCounted(t *testing.T) (*terms, string, *atomic.Int32) {
	t.Helper()
	var started atomic.Int32
	p, _ := heldChangeRig(t, nil, func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			started.Add(1)
			return hold()
		}
	})
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	return p, heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv}), &started
}

// Whatever happened to a stopped session between the reading its move was
// planned on and its claim is seen once it is claimed: a forget wins, a
// session started again, put on another conversation or moved meanwhile
// is not moved, and a resume that ran and stopped meanwhile is gone on
// from, never gone back over.
func TestAMoveReadsItsSessionAgainOnceClaimed(t *testing.T) {
	refused := func(t *testing.T, p *terms, id string, started *atomic.Int32, holders int32, status int, reason, want string) {
		t.Helper()
		got, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3})
		if got != status || doc["reason"] != reason || doc["error"] != want {
			t.Fatalf("%d %v, want %d %s %q", got, doc, status, reason, want)
		}
		if n := started.Load(); n != holders {
			t.Fatalf("%d holders were started, want %d", n, holders)
		}
		// Refused once claimed, before its copy: the target's home is as it
		// was, unless a move meanwhile brought it there.
		if _, err := os.Stat(heldMoveTranscript(t, p, 3, heldChangeConv)); err == nil && holders == 0 {
			t.Fatal("a move refused once claimed copied the transcript to the target's home")
		}
	}
	t.Run("forgotten", func(t *testing.T) {
		p, id, started := heldMoveCounted(t)
		heldMoveBetween(t, id, func() {
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true}); status != http.StatusOK {
				t.Errorf("forget meanwhile: %d %v", status, doc)
			}
		})
		refused(t, p, id, started, 0, http.StatusNotFound, "not_found", "session mv was forgotten while the move was asked for")
		if _, err := os.Stat(holdwire.Dir(p.terminals(), id)); err == nil {
			t.Fatal("the forgotten session's record is back")
		}
	})
	t.Run("started again", func(t *testing.T) {
		p, id, started := heldMoveCounted(t)
		var release func()
		heldMoveBetween(t, id, func() {
			var err error
			if release, err = holdwire.Lock(holdwire.Dir(p.terminals(), id)); err != nil {
				t.Errorf("taking the session's lock: %v", err)
			}
		})
		defer func() {
			if release != nil {
				release()
			}
		}()
		refused(t, p, id, started, 0, http.StatusConflict, "running", "session mv started again while the move was asked for; stop it first")
	})
	t.Run("another conversation", func(t *testing.T) {
		p, id, started := heldMoveCounted(t)
		heldMoveBetween(t, id, func() {
			dir := holdwire.Dir(p.terminals(), id)
			m, err := holdwire.ReadMeta(dir)
			if err == nil {
				m.Conversation = heldChangeConv2
				err = holdwire.WriteMeta(dir, m)
			}
			if err != nil {
				t.Error(err)
			}
		})
		refused(t, p, id, started, 0, http.StatusConflict, "moving", "session mv is on another conversation now; ask again")
	})
	t.Run("moved meanwhile", func(t *testing.T) {
		p, id, started := heldMoveCounted(t)
		heldMoveBetween(t, id, func() {
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3}); status != http.StatusOK {
				t.Errorf("a move meanwhile: %d %v", status, doc)
				return
			}
			heldChangeStop(t, p, id)
		})
		refused(t, p, id, started, 1, http.StatusConflict, "moving", "session mv moved to account 3 while the move was asked for; ask again")
	})
	t.Run("resumed and stopped", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
		var end int64
		heldMoveBetween(t, id, func() {
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
				t.Errorf("resume meanwhile: %d %v", status, doc)
				return
			}
			tm := heldChangeType(p, id, "some output to move the offset on")
			tm.c.conn.Close()
			rec := heldChangeStop(t, p, id)
			end = max(rec.Meta.End, recordedEnd(p.terminals(), id))
			if ts := p.api.findTerminal(id); ts != nil {
				end = max(end, ts.end())
			}
		})
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3}); status != http.StatusOK {
			t.Fatalf("move: %d %v", status, doc)
		}
		if r := heldRequest(t, log); end == 0 || r.Account != 3 || r.Offset != end {
			t.Fatalf("the move handed #%d offset %d; the resume meanwhile got to %d", r.Account, r.Offset, end)
		}
	})
	// A life in between that this server never held, as another daemon's
	// would be: only its record says where it got to.
	t.Run("a record that got further", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
		heldMoveBetween(t, id, func() {
			dir := holdwire.Dir(p.terminals(), id)
			m, err := holdwire.ReadMeta(dir)
			if err == nil {
				m.End = 39
				err = holdwire.WriteMeta(dir, m)
			}
			if err != nil {
				t.Error(err)
			}
		})
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3}); status != http.StatusOK {
			t.Fatalf("move: %d %v", status, doc)
		}
		if p.api.findTerminal(id) == nil {
			t.Fatal("the moved session is not listed")
		}
		if r := heldRequest(t, log); r.Account != 3 || r.Offset != 39 {
			t.Fatalf("the move handed #%d offset %d, want #3 from 39, where the record says the session got to", r.Account, r.Offset)
		}
	})
}

// A move over the control socket whose saved arguments ask for Remote
// Control, beside a --managed-settings that would lift the guard, is
// readied on the target as a launch readies it, not refused for the guard
// it will not need: the target's setting is turned on, and the session
// starts with no guard and its --remote-control.
func TestAMoveThatAsksForRemoteControlIsReadied(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	// Accounts 1 and 3 on logins kept in their homes, which Remote Control
	// needs.
	heldLogin(t, p, time.Now().Add(time.Hour))
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv,
		Args: []string{"--remote-control", "--managed-settings", `{"disableRemoteControl":false}`}})
	if p.storedRemoteControl(3) {
		t.Fatal("account 3's Remote Control is on already, so this proves nothing")
	}
	status, doc := heldChangePatch(p.door(&localControl).harness, id, map[string]any{"account": 3})
	if status != http.StatusOK || heldMoveOn(doc) != 3 {
		t.Fatalf("a local move asking for Remote Control: %d %v, want 200 on account 3", status, doc)
	}
	if !p.storedRemoteControl(3) {
		t.Fatal("the move did not ready account 3")
	}
	if r := heldRequest(t, log); r.Guard != "" || !slices.Contains(r.Args, "--remote-control") {
		t.Fatalf("the holder was handed %q (guard %q), want --remote-control and no guard", r.Args, r.Guard)
	}
}

/* ------------------------------------- what is refused before it is asked --- */

// What the launch would refuse is refused before the move is asked to be
// confirmed, on a move across organizations, and nothing is copied: the
// policy tier lifting the guard, --settings that cannot be folded into it,
// a folder outside the server's roots or gone, --managed-settings and
// unreadable --settings over TCP, and a conversation another session is
// live on.
func TestWhatAMoveWouldBeRefusedIsRefusedBeforeItAsks(t *testing.T) {
	rig := func(t *testing.T, m holdwire.Meta) (*terms, string, string) {
		p, log := heldChangeRig(t, nil)
		heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o2"})
		heldMoveWrite(t, p, 1, heldChangeConv)
		m.Name, m.Conversation = "mv", heldChangeConv
		return p, log, heldChangeRecord(t, p, m)
	}
	notCopied := func(t *testing.T, p *terms) {
		t.Helper()
		if _, err := os.Stat(heldMoveTranscript(t, p, 3, heldChangeConv)); err == nil {
			t.Error("a refused move copied the transcript to the target's home")
		}
	}
	t.Run("the policy tier lifting the guard", func(t *testing.T) {
		p, log, id := rig(t, holdwire.Meta{Args: []string{"--managed-settings", `{"disableRemoteControl":false}`}})
		heldMoveRefusedBy(t, p, p.door(&localControl).harness, log, id, map[string]any{"account": 3},
			http.StatusBadRequest, "", managedReenables)
		heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusForbidden, "", managedLocal)
		notCopied(t, p)
	})
	t.Run("settings that cannot be read", func(t *testing.T) {
		p, log, id := rig(t, holdwire.Meta{Args: []string{"--settings", "/nonexistent/x.json"}})
		heldMoveRefusedBy(t, p, p.door(&localControl).harness, log, id, map[string]any{"account": 3},
			http.StatusBadRequest, "", guardUnread)
		heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusForbidden, "", settingsLocal)
		notCopied(t, p)
	})
	t.Run("a folder outside the roots", func(t *testing.T) {
		p, log, id := rig(t, holdwire.Meta{Cwd: t.TempDir()})
		if doc := heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusBadRequest, "", ""); doc["reason"] == "confirm" {
			t.Errorf("a folder outside the roots was asked to be confirmed: %v", doc)
		}
		notCopied(t, p)
	})
	t.Run("a folder that is gone", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o2"})
		gone := filepath.Join(p.root, "gone")
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv, ConversationCwd: gone})
		heldMoveRefused(t, p, log, id, map[string]any{"account": 3}, http.StatusBadRequest, "",
			"the folder session mv's conversation was in, "+gone+", is gone; rota run 3 --resume "+heldChangeConv+" resumes it from another")
	})
	t.Run("a conversation another session is live on", func(t *testing.T) {
		p, log, id := rig(t, holdwire.Meta{})
		busy := p.start(map[string]any{"account": 1, "label": "busy"})["id"].(string)
		p.waitFor(busy, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
		status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3})
		if want := "session busy is on conversation 0b5c7f1e; attach to it, or m moves it"; status != http.StatusConflict ||
			doc["reason"] != "conversation" || doc["error"] != want {
			t.Fatalf("a move onto a conversation another session is live on: %d %v, want 409 conversation %q", status, doc, want)
		}
		if r := heldRequest(t, log); r.ID != busy {
			t.Fatalf("a refused move started a holder: %+v", r)
		}
		notCopied(t, p)
	})
}

// Two stopped sessions on one conversation moved at once start one CLI
// between them: each claims the conversation as it claims its session.
func TestTwoSessionsOnOneConversationMoveOneAtATime(t *testing.T) {
	var started atomic.Int32
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s"}, func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			started.Add(1)
			return hold()
		}
	})
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	a := heldChangeRecord(t, p, holdwire.Meta{Name: "a", Conversation: heldChangeConv})
	b := heldChangeRecord(t, p, holdwire.Meta{Name: "b", Conversation: heldChangeConv})
	x := heldChangeLater(p.harness, a, map[string]any{"account": 3})
	y := heldChangeLater(p.harness, b, map[string]any{"account": 3})
	answers := []map[string]any{<-x, <-y}
	won := slices.IndexFunc(answers, func(d map[string]any) bool { return d["status"] == http.StatusOK })
	if won < 0 || answers[1-won]["status"] != http.StatusConflict ||
		(answers[1-won]["reason"] != "conversation" && answers[1-won]["reason"] != "moving") {
		t.Fatalf("two moves onto one conversation answered %v and %v, want one 200 and one 409", answers[0], answers[1])
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("%d holders were started, want one", n)
	}
}
