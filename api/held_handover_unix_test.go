//go:build linux || darwin

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/professor93/rota/internal/events"
	"github.com/professor93/rota/internal/holdwire"
)

// These are about a live held session moving to another account in place
// (PATCH /v1/terminals/{id} {"account":N,"confirm":true}), on the fake
// holder: accounts 1 (a@x) and 3 (b@x) are claude accounts of one
// organization, and a viewer stays attached by WebSocket throughout.

/* ------------------------------------------------------------ the harness --- */

// handoverRig is heldChangeRig on accounts 1 and 3 of one organization,
// with the conversation in account 1's home, each holder logging its own
// request and handed what each says for it, by its number from 1; and a
// live session mv on account 1, at 100×30, on heldChangeConv. reqs is the
// requests the holders were handed, in order.
func handoverRig(t *testing.T, env []string, each func(n int) []string, tune ...func(*Options)) (p *terms, id string, reqs func() []holdwire.Request) {
	t.Helper()
	dir := t.TempDir()
	var n atomic.Int32
	count := func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			cmd := hold()
			i := int(n.Add(1))
			cmd.Env = append(cmd.Env, "FAKE_HOLDER_LOG="+filepath.Join(dir, fmt.Sprintf("req-%d.json", i)))
			if each != nil {
				cmd.Env = append(cmd.Env, each(i)...)
			}
			return cmd
		}
	}
	p, _ = heldChangeRig(t, env, append(tune, count)...)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id = p.start(map[string]any{"account": 1, "label": "mv", "cols": 100, "rows": 30})["id"].(string)
	p.waitFor(id, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	reqs = func() []holdwire.Request {
		var out []holdwire.Request
		for i := 1; ; i++ {
			path := filepath.Join(dir, fmt.Sprintf("req-%d.json", i))
			if _, err := os.Stat(path); err != nil {
				return out
			}
			out = append(out, heldRequest(t, path))
		}
	}
	return p, id, reqs
}

// handoverMove is a live move of id to account to, confirmed.
func handoverMove(p *terms, id string, to int) (int, map[string]any) {
	return heldChangePatch(p.harness, id, map[string]any{"account": to, "confirm": true})
}

// handoverHold holds a move at the seam named stage until release: reached
// closes once a move is there.
func handoverHold(t *testing.T, stage string) (reached <-chan struct{}, release func()) {
	t.Helper()
	at, gate := make(chan struct{}), make(chan struct{})
	var once, let sync.Once
	handoverAt = func(s string) {
		if s == stage {
			once.Do(func() {
				close(at)
				<-gate
			})
		}
	}
	release = func() { let.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		release()
		handoverAt = func(string) {}
	})
	return at, release
}

// handoverWait waits for ch, for at most d.
func handoverWait[T any](t *testing.T, ch <-chan T, d time.Duration, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatalf("%s did not come within %v", what, d)
	}
	var zero T
	return zero
}

// handoverAsk is one request as alice that neither fails a test nor touches
// the harness's token, for goroutines of a test: the status, 0 for none.
func handoverAsk(p *terms, method, path string, body any) int {
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, p.srv.URL+path, r)
	req.Header.Set("Authorization", "Bearer "+p.alice)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

const handoverTyping = "session mv is moving to #3 b@x; typing goes on once it has"

// handoverOldGone waits for the CLI a move of id stopped to have gone: its
// far end reads stopped while the session moves.
func handoverOldGone(t *testing.T, p *terms, id string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		ts := p.api.findTerminal(id)
		if ts == nil {
			continue
		}
		if h, ok := ts.far().(*heldTerm); ok && ts.heldHandoverOn() {
			h.mu.Lock()
			gone := h.state != heldLive
			h.mu.Unlock()
			if gone {
				return
			}
		}
	}
	t.Fatalf("the CLI the move of %s stopped never went", id)
}

// handoverEnded is every session.ended said of id, once a moment has passed
// for a second one to have come.
func handoverEnded(p *terms, id string) []events.Event {
	time.Sleep(200 * time.Millisecond)
	return sessOf(p.api, events.SessionEnded, id)
}

/* ---------------------------------------------------------------- moving --- */

// A live session moved keeps its id and its viewer: the viewer is told
// moved, is repainted, and then sees the new CLI's output, past everything
// before, and is never sent an exit. The new holder goes on from the old
// end, at the session's size.
func TestAMoveKeepsTheSessionAndItsViewers(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	tm.typeIn("before\r")
	tm.waitOut("got:before")
	end := int64(p.describe(id)["offset"].(float64))

	status, doc := handoverMove(p, id, 3)
	if status != http.StatusOK || doc["id"] != id || heldMoveOn(doc) != 3 || doc["state"] != "live" {
		t.Fatalf("move: %d %v, want 200, %s live on #3", status, doc, id)
	}
	moved := tm.waitType("moved")
	if a, _ := moved["account"].(map[string]any); a["id"] != float64(3) || a["label"] != "b@x" || a["provider"] != "claude" {
		t.Fatalf("moved said %v", moved)
	}
	if rp := tm.waitType("repaint"); rp["offset"].(float64) < float64(end) {
		t.Fatalf("the repaint goes on from %v, before the old end %d", rp["offset"], end)
	}
	tm.typeIn("after\r")
	tm.waitOut("got:after")
	for _, d := range tm.c.log {
		if d["type"] == "exit" {
			t.Fatalf("the viewer was sent an exit: %v", d)
		}
	}
	if now := int64(p.describe(id)["offset"].(float64)); now <= end {
		t.Fatalf("the output is at %d, not past the old end %d", now, end)
	}
	rs := reqs()
	if len(rs) != 2 {
		t.Fatalf("%d holders were started, want 2", len(rs))
	}
	if r := rs[1]; r.ID != id || r.Account != 3 || r.Offset != end || r.Cols != 100 || r.Rows != 30 || r.Conversation != heldChangeConv {
		t.Fatalf("the new holder was handed %s #%d from %d at %d×%d on %q", r.ID, r.Account, r.Offset, r.Cols, r.Rows, r.Conversation)
	}
}

// A live move costs the turn, so it is asked first, and the CLI runs on.
func TestALiveMoveAsksFirst(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 3})
	if msg, _ := doc["error"].(string); status != http.StatusConflict || doc["reason"] != "confirm" ||
		!strings.Contains(msg, "whatever it is doing in this turn is lost") {
		t.Fatalf("an unconfirmed live move: %d %v", status, doc)
	}
	if doc := p.describe(id); doc["state"] != "live" || heldMoveOn(doc) != 1 {
		t.Fatalf("the session meanwhile: %v", doc)
	}
	heldChangeType(p, id, "still here")
	if n := len(reqs()); n != 1 {
		t.Fatalf("%d holders were started", n)
	}
}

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

/* ----------------------------------------------------- what cannot start --- */

// A target that cannot start leaves the session stopped at its true end and
// resumable, its viewer given the exit, and the move answered 502 saying so.
func TestAMoveThatCannotStartLeavesItResumable(t *testing.T) {
	fail := filepath.Join(t.TempDir(), "fail")
	p, id, _ := handoverRig(t, []string{"FAKE_HOLDER_FAIL_IF=" + fail}, nil)
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	if err := os.WriteFile(fail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	status, doc := handoverMove(p, id, 3)
	want := "session mv was stopped, but could not be started on #3 b@x: internal error; r resumes it where it was"
	if status != http.StatusBadGateway || doc["error"] != want {
		t.Fatalf("move: %d %v, want 502 %q", status, doc, want)
	}
	tm.waitType("exit")
	rec := heldChangeWaitStopped(t, p, id)
	if rec.State != holdwire.StateEnded || !rec.Resumable() || rec.Meta.Account != 1 {
		t.Fatalf("the record after: %s %+v", rec.State, rec.Meta)
	}
	if doc := p.waitEnded(id); doc["resumable"] != true || heldMoveOn(doc) != 1 {
		t.Fatalf("the session after: %v", doc)
	}
	// Said once, as stopped, on #1, saying why the move did not start.
	if ended := handoverEnded(p, id); len(ended) != 1 || ended[0].Account != 1 || ended[0].Reason != whyStopped ||
		ended[0].Text != "was stopped to move to b@x, but could not be started there: internal error" {
		t.Fatalf("session.ended said %+v", ended)
	}
}

/* ------------------------------------------------- nothing types meanwhile --- */

// Keystrokes sent while the session moves reach neither CLI, and the viewer
// is told why.
func TestTypingDuringAMoveReachesNoCLI(t *testing.T) {
	record := filepath.Join(t.TempDir(), "record")
	p, id, _ := handoverRig(t, []string{"FAKE_HOLDER_RECORD=" + record}, nil)
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	at, release := handoverHold(t, "spawn")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the spawn")
	tm.typeIn("meanwhile\r")
	tm.waitDoc("the moving refusal", func(d map[string]any) bool { return d["type"] == "error" && d["message"] == handoverTyping })
	release()
	if doc := handoverWait(t, answer, 30*time.Second, "the move's answer"); doc["status"] != http.StatusOK {
		t.Fatalf("the move answered %v", doc)
	}
	tm.typeIn("later\r")
	tm.waitOut("got:later")
	raw, _ := os.ReadFile(record)
	if strings.Contains(string(raw), "meanwhile") || !strings.Contains(string(raw), "later") {
		t.Fatalf("what the holders were typed:\n%s", raw)
	}
}

// A send while the session moves is refused, moving.
func TestASendDuringAMoveIsRefusedMoving(t *testing.T) {
	p, id, _ := handoverRig(t, nil, nil)
	at, release := handoverHold(t, "spawn")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the spawn")
	status, doc := p.send(p.alice, id, map[string]any{"text": "hello"})
	release()
	if status != http.StatusConflict || doc["reason"] != "moving" || doc["error"] != handoverTyping {
		t.Fatalf("a send during the move: %d %v", status, doc)
	}
	if doc := handoverWait(t, answer, 30*time.Second, "the move's answer"); doc["status"] != http.StatusOK {
		t.Fatalf("the move answered %v", doc)
	}
}

// A fit while the session moves is refused: the next CLI starts at the size
// the session had.
func TestAFitDuringAMoveIsRefused(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	at, release := handoverHold(t, "spawn")
	answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
	handoverWait(t, at, 30*time.Second, "the spawn")
	tm.say(map[string]any{"type": "resize", "cols": 80, "rows": 20, "fit": true})
	tm.waitDoc("the moving refusal", func(d map[string]any) bool { return d["type"] == "error" && d["message"] == handoverTyping })
	release()
	if doc := handoverWait(t, answer, 30*time.Second, "the move's answer"); doc["status"] != http.StatusOK {
		t.Fatalf("the move answered %v", doc)
	}
	if r := reqs()[1]; r.Cols != 100 || r.Rows != 30 {
		t.Fatalf("the new holder started at %d×%d, want 100×30", r.Cols, r.Rows)
	}
}

// The old CLI's kill timer never reaches the holder the session moved to.
func TestTheOldKillNeverReachesTheNewHolder(t *testing.T) {
	wasKill, wasLater := termKillAfter, holdKillLater
	termKillAfter, holdKillLater = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { termKillAfter, holdKillLater = wasKill, wasLater })
	signals := filepath.Join(t.TempDir(), "signals")
	p, id, _ := handoverRig(t, nil, func(n int) []string {
		if n == 2 {
			return []string{"FAKE_HOLDER_SIGNALS=" + signals}
		}
		return nil
	})
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	time.Sleep(2 * time.Second)
	if raw, err := os.ReadFile(signals); err == nil {
		t.Fatalf("the new holder was signalled: %s", raw)
	}
	if rec := holdwire.Judge(p.terminals(), id); rec.State != holdwire.StateLive || rec.Meta.Account != 3 {
		t.Fatalf("the new holder is not running: %s %+v", rec.State, rec.Meta)
	}
	if doc := p.describe(id); doc["state"] != "live" || heldMoveOn(doc) != 3 {
		t.Fatalf("the session after: %v", doc)
	}
}

/* ----------------------------------------------------- what it is on now --- */

// A session moved knows its conversation at once, from its move rather
// than its CLI, so it can move again.
func TestAMovedSessionKnowsItsConversationAtOnce(t *testing.T) {
	p := withHeld(t, nil)
	heldMoveOrgs(t, p, map[int]string{1: "o1", 3: "o1"})
	heldMoveWrite(t, p, 1, heldChangeConv)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "mv", Conversation: heldChangeConv})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK || doc["conversation"] != heldChangeConv {
		t.Fatalf("move: %d %v", status, doc)
	}
	if doc := p.describe(id); doc["conversation"] != heldChangeConv {
		t.Fatalf("after the move: %v", doc)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"account": 1}); status != http.StatusConflict || doc["reason"] != "confirm" {
		t.Fatalf("a second move: %d %v, want 409 confirm", status, doc)
	}
}

// The target is readied again right before its holder starts: a setting
// turned off while the old CLI went is the one the new CLI is launched by.
func TestTheTargetIsReadiedAgainRightBeforeItStarts(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	p.turnOn(3)
	handoverAt = func(stage string) {
		if stage == "spawn" {
			heldMoveAccounts(t, p, func(id int, a map[string]any) bool {
				if id == 3 {
					a["remoteControl"] = false
				}
				return true
			})
		}
	}
	t.Cleanup(func() { handoverAt = func(string) {} })
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	if r := reqs()[1]; heldGuard(t, p, r) == nil {
		t.Fatalf("the moved CLI was launched without the guard: %q", r.Args)
	}
}

// Moves back and forth race nothing that reads the session meanwhile.
func TestAMoveRacesNothing(t *testing.T) {
	p, id, _ := handoverRig(t, nil, nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	loop(func() { handoverAsk(p, "GET", "/v1/accounts", nil) })
	loop(func() { handoverAsk(p, "GET", "/v1/terminals", nil) })
	loop(func() { handoverAsk(p, "POST", "/v1/terminals/"+id+"/messages", map[string]any{"text": "hi"}) })
	attach := func() {
		// One attach at a time, each as far as its hello: a socket opened
		// and dropped with no pause piles up viewers faster than they go,
		// and every one of them is told of every other.
		if c, _ := dialWS(t, p.harness, "/v1/terminals/"+id+"/ws", "Sec-WebSocket-Protocol", "rota, bearer."+p.alice); c != nil {
			_, _, _ = readFrame(c)
			c.conn.Close()
			time.Sleep(5 * time.Millisecond)
		}
	}
	loop(attach)
	loop(attach)
	for i, to := range []int{3, 1, 3, 1, 3} {
		if status, doc := handoverMove(p, id, to); status != http.StatusOK || heldMoveOn(doc) != to {
			close(stop)
			wg.Wait()
			t.Fatalf("move %d to #%d: %d %v", i+1, to, status, doc)
		}
	}
	close(stop)
	wg.Wait()
}

/* --------------------------------------------------------- what it says --- */

// A live move is said as one: the session ended on A for a move, then
// started on B for one.
func TestALiveMoveIsSaidAsAMove(t *testing.T) {
	p, id, _ := handoverRig(t, nil, nil)
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	var said []events.Event
	for _, e := range published(p.api, events.SessionStarted, events.SessionEnded) {
		if e.Session == id {
			said = append(said, e)
		}
	}
	if len(said) != 3 || said[1].Type != events.SessionEnded || said[1].Reason != whyMoved || said[1].Account != 1 ||
		said[1].Text != "is moving to b@x" ||
		said[2].Type != events.SessionStarted || said[2].Reason != whyMoved || said[2].Account != 3 || said[2].Text != "moved to b@x (claude)" {
		t.Fatalf("what was said: %+v", said)
	}
}

// After a move, the session ends in its own words, on the account it moved
// to, stopped by nobody.
func TestAfterAMoveTheSessionEndsInItsOwnWords(t *testing.T) {
	p, id, _ := handoverRig(t, nil, nil)
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	heldChangeType(p, id, "exit 0")
	p.waitEnded(id)
	var ended []events.Event
	for deadline := time.Now().Add(5 * time.Second); len(ended) < 2 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		ended = sessOf(p.api, events.SessionEnded, id)
	}
	if len(ended) != 2 {
		t.Fatalf("session.ended was said %d times: %+v", len(ended), ended)
	}
	if e := ended[1]; e.Reason != whyExited || e.Account != 3 || e.Exit == nil || *e.Exit != 0 || !strings.HasPrefix(e.Text, "ended with exit 0 after ") {
		t.Fatalf("the moved session's end said %+v", e)
	}
}

// A viewer attached through a move joined once, and leaves once.
func TestAViewerThroughAMoveIsSaidToLeaveOnce(t *testing.T) {
	was := viewerSettle
	viewerSettle = 50 * time.Millisecond
	t.Cleanup(func() { viewerSettle = was })
	p, id, _ := handoverRig(t, nil, nil)
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	sessWait(t, p.api, events.ViewerJoined, id, 5*time.Second)
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	tm.waitType("moved")
	tm.c.conn.Close()
	sessWait(t, p.api, events.ViewerLeft, id, 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	if j, l := len(sessOf(p.api, events.ViewerJoined, id)), len(sessOf(p.api, events.ViewerLeft, id)); j != 1 || l != 1 {
		t.Fatalf("viewer.joined %d times and viewer.left %d times, want once each", j, l)
	}
}

// A move is audited as one: moving, then moved, and never killed.
func TestAMoveIsAuditedAsAMove(t *testing.T) {
	var out logBuf
	p, id, _ := handoverRig(t, nil, nil, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	if status, doc := handoverMove(p, id, 3); status != http.StatusOK {
		t.Fatalf("move: %d %v", status, doc)
	}
	log := out.String()
	if !strings.Contains(log, `msg="terminal moving"`) || !strings.Contains(log, `msg="terminal moved"`) ||
		strings.Contains(log, `msg="terminal killed"`) {
		t.Fatalf("the audit:\n%s", log)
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
	notStarted := "this server is stopping; session mv was stopped for its move to #3 b@x and is not started there; r resumes it where it was"
	moved := "this server is stopping; session mv moved and goes on running, for the next rota daemon"
	switch {
	case doc["status"] != http.StatusServiceUnavailable:
		t.Fatalf("the move answered %v, want 503", doc)
	case doc["error"] == notStarted:
		if rec := heldChangeWaitStopped(t, p, id); !rec.Resumable() {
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

/* ------------------------------------------------- what it is asked during --- */

// A move asked while a stop of the session is under way is refused, and
// starts nothing: the stop that was answered 200 is what happens.
func TestAMoveAskedWhileItStopsIsRefused(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, func(n int) []string {
		if n == 1 {
			return []string{"FAKE_HOLDER_DEAF=1"} // stops slowly: it ignores the stop
		}
		return nil
	})
	heldMoveBetween(t, id, func() {
		if resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("DELETE meanwhile: %d %s", resp.StatusCode, raw)
		}
	})
	status, doc := handoverMove(p, id, 3)
	if status != http.StatusConflict || doc["reason"] != "moving" || doc["error"] != "session mv is being stopped, so it is not moved" {
		t.Fatalf("a move during a stop: %d %v", status, doc)
	}
	if n := len(reqs()); n != 1 {
		t.Fatalf("%d holders were started, want 1", n)
	}
}

// A CLI that ends by itself as its move is claimed answers the move with
// that ending, at once, and ends in its own words.
func TestACLIThatEndsAsItsMoveIsAskedAnswersIt(t *testing.T) {
	p, id, reqs := handoverRig(t, nil, nil)
	answers := make(chan (<-chan map[string]any), 1)
	var once sync.Once
	terminalFinishing = func(got string) {
		if got != id {
			return
		}
		once.Do(func() {
			answer := heldChangeLater(p.harness, id, map[string]any{"account": 3, "confirm": true})
			answers <- answer
			ts := p.api.findTerminal(id)
			for deadline := time.Now().Add(10 * time.Second); !ts.heldHandoverOn() && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
	t.Cleanup(func() { terminalFinishing = func(string) {} })
	heldChangeType(p, id, "exit 0")
	answer := handoverWait(t, answers, 10*time.Second, "the move")
	doc := handoverWait(t, answer, 5*time.Second, "the move's answer")
	want := "session mv was stopped, but could not be started on #3 b@x: its CLI ended first, with exit 0; r resumes it where it was"
	if doc["status"] != http.StatusBadGateway || doc["error"] != want {
		t.Fatalf("the move answered %v", doc)
	}
	if ended := handoverEnded(p, id); len(ended) != 1 || ended[0].Reason != whyExited || ended[0].Account != 1 {
		t.Fatalf("session.ended said %+v", ended)
	}
	if n := len(reqs()); n != 1 {
		t.Fatalf("%d holders were started, want 1", n)
	}
}
