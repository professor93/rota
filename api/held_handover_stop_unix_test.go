//go:build linux || darwin

package api

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/holdwire"
)

// These are about a stop or the daemon's stopping at each moment of a live
// move (held_handover.go), on handoverRig's harness
// (held_handover_unix_test.go): whichever it is wins, the move is answered
// as itself, and the session is left where its record says.

/* --------------------------------------------------- a stop or a shutdown --- */

// A stop while the old CLI is still letting go wins: no new holder is
// started, the move is answered as ended by the stop, and the session is
// stopped.
func TestAStopDuringAMoveEndsIt(t *testing.T) {
	p, id, reqs := handoverRig(t, []string{"FAKE_HOLDER_RECORD_LATE=1500ms"}, nil)
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverOldGone(t, p, id)
	if resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE during the move: %d %s", resp.StatusCode, raw)
	}
	doc := handoverWait(t, answer, 30*time.Second, "the move's answer")
	if doc["status"] != http.StatusConflict || doc["reason"] != "moving" || doc["error"] != "a stop by token ended the move; the session is stopped" {
		t.Fatalf("the move answered %v", doc)
	}
	if n := len(reqs()); n != 1 {
		t.Fatalf("%d holders were started, want 1", n)
	}
	if doc := p.waitEnded(id); doc["resumable"] != true || heldMoveOn(doc) != 1 {
		t.Fatalf("the session after: %v", doc)
	}
	// Said once, as the stop it was, on the account its CLI ran on.
	if ended := handoverEnded(p, id); len(ended) != 1 || ended[0].Reason != whyStopped || ended[0].Account != 1 ||
		!strings.HasPrefix(ended[0].Text, "was stopped by token after ") {
		t.Fatalf("session.ended said %+v", ended)
	}
	if rec := heldChangeWaitStopped(t, p, id); !rec.Resumable() {
		t.Fatalf("the record is not resumable: %+v", rec.Meta)
	}
}

// A stop that comes just before the swap still wins: the new holder is
// hung up, records its own ending, and the session ends stopped and
// resumable.
func TestAStopJustBeforeTheSwapStillEndsIt(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	at, release := handoverHold(t, "swap")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the swap")
	resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil)
	release()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE at the swap: %d %s", resp.StatusCode, raw)
	}
	doc := handoverWait(t, answer, 30*time.Second, "the move's answer")
	if doc["status"] != http.StatusConflict || doc["reason"] != "moving" {
		t.Fatalf("the move answered %v", doc)
	}
	if n := len(reqs()); n != 2 {
		t.Fatalf("%d holders were started, want 2", n)
	}
	// The new holder took Stop and recorded its own ending on #3.
	rec := heldChangeWaitStopped(t, p, id)
	if rec.Meta.Account != 3 || rec.Meta.Exit == nil || !rec.Resumable() {
		t.Fatalf("the record after: %s %+v", rec.State, rec.Meta)
	}
	// The session follows its record, on #3, so a resume from the list
	// lands where its record says; its life is said as stopped, on #1.
	if doc := p.waitEnded(id); doc["resumable"] != true || heldMoveOn(doc) != 3 {
		t.Fatalf("the session after: %v", doc)
	}
	if ended := handoverEnded(p, id); len(ended) != 1 || ended[0].Reason != whyStopped || ended[0].Account != 1 {
		t.Fatalf("session.ended said %+v", ended)
	}
}

// A stop at the swap leaves the session ended at once, while its new
// holder, hung up, still holds the conversation until it records its own
// ending: a new terminal on that conversation is refused meanwhile, 409
// conversation, said as the session ending, so two CLIs are never on it,
// and starts once it has.
func TestAStopAtTheSwapHoldsTheConversationUntilTheHolderLetsGo(t *testing.T) {
	p, id, _ := handoverRig(t, nil, func(n int) []string {
		if n == 2 {
			return []string{"FAKE_HOLDER_RECORD_LATE=3s"}
		}
		return nil
	})
	at, release := handoverHold(t, "swap")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the swap")
	resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil)
	release()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE at the swap: %d %s", resp.StatusCode, raw)
	}
	if doc := handoverWait(t, answer, 30*time.Second, "the move's answer"); doc["status"] != http.StatusConflict || doc["reason"] != "moving" {
		t.Fatalf("the move answered %v", doc)
	}
	p.waitEnded(id)
	dir := holdwire.Dir(p.terminals(), id)
	if rec := holdwire.Judge(p.terminals(), id); rec.State != holdwire.StateLive || !holdwire.Locked(holdwire.LockPath(dir)) {
		t.Fatalf("the hung-up holder no longer holds the record: %s", rec.State)
	}
	status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": heldChangeConv})
	if want := "session mv is ending on conversation 0b5c7f1e; try again in a moment"; status != http.StatusConflict ||
		doc["reason"] != "conversation" || doc["error"] != want {
		t.Fatalf("a new terminal while the hung-up holder holds the conversation: %d %v, want 409 %q", status, doc, want)
	}
	heldChangeWaitStopped(t, p, id)
	if status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": heldChangeConv}); status != http.StatusCreated {
		t.Fatalf("a new terminal once the holder let go: %d %v", status, doc)
	}
}

// The daemon stopping at the swap lets the new holder go running, locked
// and unlinked, for the next daemon, and the move is answered 503 at once.
func TestTheDaemonStoppingAtTheSwapLetsTheNewHolderGo(t *testing.T) {
	p, id, _ := handoverRig(t, nil, nil)
	at, release := handoverHold(t, "swap")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the swap")
	p.api.Stop()
	release()
	doc := handoverWait(t, answer, 2*time.Second, "the move's answer")
	if doc["status"] != http.StatusServiceUnavailable ||
		doc["error"] != "this server is stopping; session mv moved and goes on running, for the next rota daemon" {
		t.Fatalf("the move answered %v", doc)
	}
	dir := holdwire.Dir(p.terminals(), id)
	if rec := holdwire.Judge(p.terminals(), id); rec.State != holdwire.StateLive || rec.Meta.Account != 3 || !holdwire.Locked(holdwire.LockPath(dir)) {
		t.Fatalf("the new holder is not running and locked: %s %+v", rec.State, rec.Meta)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if raw, _ := os.ReadFile(holdwire.LogPath(dir)); strings.Contains(string(raw), "the daemon closed a link") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the new holder's link was never closed")
		}
	}
}

// The daemon stopping while the old holder settles answers the move at
// once, and the next daemon finds the session stopped and resumable.
func TestTheDaemonStoppingMidMoveLeavesItResumable(t *testing.T) {
	p, id, reqs := handoverRig(t, []string{"FAKE_HOLDER_RECORD_LATE=1500ms"}, nil)
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverOldGone(t, p, id)
	p.api.Stop()
	doc := handoverWait(t, answer, 2*time.Second, "the move's answer")
	if msg, _ := doc["error"].(string); doc["status"] != http.StatusServiceUnavailable || !strings.HasPrefix(msg, "this server is stopping; ") {
		t.Fatalf("the move answered %v", doc)
	}
	heldChangeWaitStopped(t, p, id)
	next := p.restart()
	got := next.list()[id]
	if (got["state"] != "ended" && got["state"] != "interrupted") || got["resumable"] != true {
		t.Fatalf("the next daemon lists %v", got)
	}
	if n := len(reqs()); n != 1 {
		t.Fatalf("%d holders were started, want 1", n)
	}
}

/* ---------------------------------------- while the target is starting --- */

// handoverSpawning is handoverRig whose second holder takes slow to answer,
// and spawning, which says that holder is on its way.
func handoverSpawning(t *testing.T, slow string) (p *terms, id string, reqs func() []holdwire.Request, spawning <-chan struct{}) {
	t.Helper()
	ch := make(chan struct{}, 1)
	p, id, reqs = handoverRig(t, nil, func(n int) []string {
		if n != 2 {
			return nil
		}
		ch <- struct{}{}
		return []string{"FAKE_HOLDER_SLOW=" + slow}
	})
	return p, id, reqs, ch
}

// The daemon stopping while the target's holder starts is answered as the
// server stopping, not as the start it made fail, and leaves no CLI that
// nobody holds.
func TestTheDaemonStoppingWhileTheTargetStartsIsSaid(t *testing.T) {
	p, id, _, spawning := handoverSpawning(t, "1s")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, spawning, 30*time.Second, "the target's holder")
	p.api.Stop()
	doc := handoverWait(t, answer, 3*time.Second, "the move's answer")
	// The target's holder wrote the session's record before Stop let go of
	// the store, so the answer says where it is now.
	startedThere := "this server is stopping; session mv was stopped as it started on #3 b@x; r resumes it there"
	moved := "this server is stopping; session mv moved and goes on running, for the next rota daemon"
	switch {
	case doc["status"] != http.StatusServiceUnavailable:
		t.Fatalf("the move answered %v, want 503", doc)
	case doc["error"] == startedThere:
		if rec := heldChangeWaitStopped(t, p, id); !rec.Resumable() || rec.Meta.Account != 3 {
			t.Fatalf("the record after: %s %+v", rec.State, rec.Meta)
		}
	case doc["error"] == moved:
		// Linked before Stop let go of the store: it goes on, for the next.
		if rec := holdwire.Judge(p.terminals(), id); rec.State != holdwire.StateLive || rec.Meta.Account != 3 {
			t.Fatalf("the moved session is not running: %s %+v", rec.State, rec.Meta)
		}
	default:
		t.Fatalf("the move answered %v", doc)
	}
}

// A stop while the target's holder starts wins: the move is answered with
// the stop's words, and the session ends stopped, following its record.
func TestAStopWhileTheTargetStartsWins(t *testing.T) {
	p, id, reqs, spawning := handoverSpawning(t, "500ms")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, spawning, 30*time.Second, "the target's holder")
	if resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE while the target starts: %d %s", resp.StatusCode, raw)
	}
	doc := handoverWait(t, answer, 30*time.Second, "the move's answer")
	if doc["status"] != http.StatusConflict || doc["reason"] != "moving" || doc["error"] != "a stop by token ended the move; the session is stopped" {
		t.Fatalf("the move answered %v", doc)
	}
	rec := heldChangeWaitStopped(t, p, id)
	if doc := p.waitEnded(id); doc["resumable"] != true || heldMoveOn(doc) != rec.Meta.Account {
		t.Fatalf("the session after: %v, its record on #%d", doc, rec.Meta.Account)
	}
	if n := len(reqs()); n != 2 {
		t.Fatalf("%d holders were started, want 2", n)
	}
}
