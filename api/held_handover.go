package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/professor93/rota/internal/events"
	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
)

// A live held session moves to another account in place: under the same
// id, with the same viewers, its output going on from where it got to.
//
// The move is claimed on the session (hand), its CLI is hung up as a stop
// hangs it up, and when its far end returns, run hands the session over
// (takeOver) instead of ending it: the old holder is given the time to let
// go of the session's directory, the transcript is brought to the target's
// home, the launch is prepared again for the target as it is then, and a
// new holder is started in the same directory, at the session's size, its
// output going on from the session's end. Under termsMu and then the
// session's mu, the lock order keepHeld uses, the new holder becomes the
// session's far end, its account becomes the target, every per-life field
// starts again, and every viewer is told moved and repainted. No viewer is
// sent an exit, and nothing is typed into the session in between.
//
// A stop during the move wins: no new holder is started, or the one started
// is hung up, and the session ends stopped by that person. A server that
// stops during the move answers it with 503, and leaves the session to the
// next daemon: stopped and resumable when its CLI had gone and the next was
// not started, or running on the target when it was. A move that cannot
// start the target ends the session at its true end, stopped and
// resumable, as a resume that cannot start leaves it.

// handover is a live move under way: what was planned, the account it goes
// to, who asked, and where its answer goes, once. cancel is who stopped
// the session meanwhile, "" for nobody, written under the session's mu. r
// is the request it was asked in, cut loose from that request's own end, so
// the target is readied again (prepareHeld) as that person would have it,
// however long the old CLI takes.
type handover struct {
	plan   *movePlan
	to     *rota.Account
	by     string
	done   chan error
	cancel string
	r      *http.Request
}

// handoverAt is called with "spawn" right before the target is prepared
// again and its holder started, and with "swap" right before the session is
// handed over to that holder. A test's seam; nothing otherwise.
var handoverAt = func(stage string) {}

// moveLive moves the live held session ts as p plans it: Remote Control is
// readied for the target before anything changes (prepareHeld), which a
// move that then fails leaves on (R1's cost); the move is claimed on the
// session; its CLI is hung up; and the answer is waited for, at most as
// long as every step of a move can take. A wait cut short is 504, and the
// move goes on.
func (s *Server) moveLive(r *http.Request, ts *termSession, p *movePlan) (*termSession, error) {
	r = r.WithContext(context.WithoutCancel(r.Context()))
	cwd, err := s.terminalCwd(p.req.Cwd)
	if err != nil {
		return nil, err
	}
	early := p.req
	ts.mu.Lock()
	early.Cols, early.Rows = ts.cols, ts.rows
	ts.mu.Unlock()
	if _, _, err := s.prepareHeld(r, termKindAccount, &early, cwd, &p.as); err != nil {
		return nil, err
	}
	by := who(r).Name
	hand := &handover{plan: p, to: p.to, by: by, done: make(chan error, 1), r: r}
	if err := ts.heldHandoverClaim(hand); err != nil {
		return nil, err
	}
	ts.audit("terminal moving", "account", p.to.ID, "by", by)
	ts.hangUpForMove()
	wait := termKillAfter + holdKillLater + holdSettle + time.Second + holdReady
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case err := <-hand.done:
		if err != nil {
			return nil, err
		}
		return ts, nil
	case <-t.C:
		return nil, refuse(http.StatusGatewayTimeout, "the move is still under way; the session list shows how it ends")
	}
}

// heldHandoverClaim makes the move hand the session's, in one step under
// its mu, unless it has ended, is being stopped, has been let go of, is
// moving already, or is on another account or conversation than the move
// was planned on. Its ending is said as a move from here on (endingAs).
func (ts *termSession) heldHandoverClaim(hand *handover) error {
	p := hand.plan
	ts.mu.Lock()
	defer ts.mu.Unlock()
	conv := ""
	if h, ok := ts.back.(*heldTerm); ok {
		h.mu.Lock()
		conv = h.conv
		h.mu.Unlock()
	}
	moving := func(msg string) error { return heldChangeRefuse(http.StatusConflict, "moving", msg) }
	switch {
	case ts.hand != nil:
		return heldChangeMoving(p.name)
	case ts.left:
		return moving("this server is stopping; session " + p.name + " goes on running as it was, for the next rota daemon")
	case ts.ended:
		return moving("session " + p.name + " ended while the move was asked for; ask again")
	case ts.killing:
		return moving("session " + p.name + " is being stopped, so it is not moved")
	case p.as.account != 0 && ts.account != p.as.account:
		return moving(fmt.Sprintf("session %s moved to account %d while the move was asked for; ask again", p.name, ts.account))
	case conv != "" && conv != p.as.conversation:
		return moving("session " + p.name + " is on another conversation now; ask again")
	}
	ts.hand = hand
	ts.endWhy, ts.endText = whyMoved, "is moving to "+p.to.Label()
	return nil
}

// takeOver is run's step once the session's far end has returned with a
// move under way: it hands the session over to a holder on the target, and
// answers the move. next is the session going on with that holder; false
// is the move having ended without it, answered already, after which run
// ends the session (finish), or, when this server let go of it, leaves it.
//
// The life that ended is said once the move's outcome is known, in its true
// words: moved when the session was handed over, stopped by whoever stopped
// it, or stopped with why the move could not start there; always on the
// account it ran on.
func (ts *termSession) takeOver(code int) (next bool) {
	s := ts.s
	ts.mu.Lock()
	hand := ts.hand
	ts.mu.Unlock()
	p := hand.plan
	interrupted := ts.interrupted() // of the far end that returned
	give := func(err error) bool {
		if h := ts.heldHandoverTake(); h != nil {
			h.done <- err
		}
		return false
	}
	// follow is the account the target's holder wrote the session's record
	// on, if one did before the move ended: the session follows its record,
	// which every later resume, move and forget reads.
	var follow *rota.Account
	var followCwd string
	// halt answers a move a stop or this server's stopping ended, and says
	// the life that ended here, once: a stop as that person's, and this
	// server's stopping as a move it stopped before the target started. A
	// target holder that got as far as writing the session's record put it
	// there, and the answer says so.
	halt := func(err error) bool {
		ts.mu.Lock()
		left, cancel := ts.left, hand.cancel
		ts.mu.Unlock()
		if left && cancel == "" {
			ts.heldHandoverSay(code, interrupted, whyStopped, "was stopped to move to "+p.to.Label()+
				", and this server stopped before it started there", follow, followCwd)
			if follow != nil {
				err = refuse(http.StatusServiceUnavailable, "this server is stopping; session "+p.name+
					" was stopped as it started on "+heldMoveWho(follow)+"; r resumes it there")
			}
		} else {
			ts.heldHandoverSay(code, interrupted, "", "", follow, followCwd) // stopped by that person
		}
		return give(err)
	}
	fail := func(why string) bool {
		ts.heldHandoverSay(code, interrupted, whyStopped, "was stopped to move to "+p.to.Label()+
			", but could not be started there: "+why, follow, followCwd)
		return give(heldHandoverFailed(hand, why))
	}

	// The old holder records its ending and lets go of the directory,
	// which the new one takes.
	dir := holdwire.Dir(s.terminals, ts.id)
	lock := holdwire.LockPath(dir)
	for deadline := time.Now().Add(holdSettle + time.Second); holdwire.Locked(lock); time.Sleep(holdSettlePoll) {
		if err := ts.heldHandoverHalted(hand); err != nil {
			return halt(err)
		}
		if !time.Now().Before(deadline) {
			return fail("its CLI did not let go of the session in time")
		}
	}
	if err := ts.heldHandoverHalted(hand); err != nil {
		return halt(err)
	}
	// Offsets for one id never go backwards: on from the furthest the
	// session and its record got to.
	offset := ts.end()
	if m, err := holdwire.ReadMeta(dir); err == nil {
		offset = max(offset, m.End)
	}
	if err := s.heldMoveCopy(p); err != nil {
		return fail(err.Error())
	}

	// Prepared again for the target as it is now, so Remote Control and the
	// guard against it are decided right before it starts (M4), at the size
	// the session has, which nothing has changed since its CLI was hung up.
	// A stop or this server's stopping is looked for before each step and
	// after each that fails, so neither is answered as the failure it
	// caused, and no holder is started once this server has let go.
	handoverAt("spawn")
	if err := ts.heldHandoverHalted(hand); err != nil {
		return halt(err)
	}
	cwd, err := s.terminalCwd(p.req.Cwd)
	if err != nil {
		return fail(err.Error())
	}
	req, as := p.req, p.as
	as.offset = offset
	ts.mu.Lock()
	req.Cols, req.Rows = ts.cols, ts.rows
	ts.mu.Unlock()
	hreq, a, err := s.prepareHeld(hand.r, termKindAccount, &req, cwd, &as)
	if stop := ts.heldHandoverHalted(hand); stop != nil {
		return halt(stop)
	}
	if err != nil {
		return fail(err.Error())
	}
	hreq.Cols, hreq.Rows, hreq.Offset = req.Cols, req.Rows, offset
	h, _, ready, err := s.spawnLinked(hreq)
	if err != nil {
		// A holder that wrote the session's record before it failed or was
		// told to stop has put it on the target.
		if m, merr := holdwire.ReadMeta(dir); merr == nil && m.Account == a.ID {
			follow, followCwd = a, cwd
		}
		if stop := ts.heldHandoverHalted(hand); stop != nil {
			return halt(stop)
		}
		return fail(err.Error())
	}
	// On its conversation from the start, as a resumed session is (I5),
	// and keeping what its record keeps of its arguments; nobody sees it
	// before the swap.
	h.ts = ts
	h.mu.Lock()
	h.conv, h.convCwd = as.conversation, as.convCwd
	h.reg = holdwire.Registry{SessionID: as.conversation, Cwd: as.convCwd}
	h.mu.Unlock()
	kept := hreq.Keep
	if kept == nil {
		kept = hreq.Args
	}
	h.args = holdwire.StoredArgs(a.Provider, kept)

	handoverAt("swap")
	s.termsMu.Lock()
	ts.mu.Lock()
	cancel, stopping := hand.cancel, s.stopping || ts.left
	old := ts.back
	var ended events.Event
	said := false
	switch {
	case cancel != "":
		// Said as that person's stop, on the account its CLI ran on; then
		// the session follows its record, which the new holder wrote on the
		// target and records its own ending in.
		ts.endWhy, ts.endText = "", ""
		ended, said = ts.sayEndedLocked(code, interrupted)
		ts.heldHandoverFollow(a, cwd)
	case stopping:
		// It moved, and goes on for the next daemon, which says nothing of
		// a session it takes up.
		ended, said = ts.sayEndedLocked(code, interrupted)
		ts.left = true
	default:
		ended, said = ts.sayEndedLocked(code, interrupted) // moved, on the account it leaves
		ts.back = h
		ts.heldHandoverFollow(a, cwd)
		ts.runsOn(credOf(a), ready.TokenUntil)
		// Every per-life field starts again: this life ends in its own
		// words, and its token's end is said of its own token. started is
		// the session's, not the life's: it is one session, and its words
		// say how long it has run.
		ts.killing, ts.stoppedBy, ts.stoppedIdle = false, "", false
		ts.endWhy, ts.endText, ts.unsaid, ts.endSaid = "", "", false, false
		ts.tokenSaid = !ts.tokenUntil.IsZero() && !s.now().Before(ts.tokenUntil)
		ts.hand = nil
		ts.tell(map[string]any{"type": "moved",
			"account": map[string]any{"id": a.ID, "label": a.Label(), "provider": a.Provider}})
	}
	ts.mu.Unlock()
	s.termsMu.Unlock()
	if said {
		s.emit(ended)
	}
	switch {
	case cancel != "":
		// It records its own ending, so the session reads stopped and
		// resumable, and is let go of once it has.
		h.hangUp()
		go heldChangeLetGo(h, termKillAfter+holdKillLater)
		return give(heldChangeRefuse(http.StatusConflict, "moving", "a stop by "+cancel+" ended the move; the session is stopped"))
	case stopping:
		// Let go of running, for the next daemon to take up.
		h.detach()
		return give(refuse(http.StatusServiceUnavailable,
			"this server is stopping; session "+p.name+" moved and goes on running, for the next rota daemon"))
	}
	old.close() // the link to the holder it left, whose CLI has ended
	ts.repaintViewers()
	ts.audit("terminal moved", "account", a.ID, "from", p.as.account, "by", hand.by)
	if p.req.RemoteControl.on {
		ts.audit("terminal remote control", "account", a.ID, "by", hand.by)
	}
	s.sessionStarted(ts, hand.by, whyMoved, "")
	hand.done <- nil
	return true
}

// heldHandoverSay says the life a move ended has ended, as why and text say
// ("" for their own words), on the account it ran on, and then has the
// session follow the record to follow, when a holder on it wrote one.
func (ts *termSession) heldHandoverSay(code int, interrupted bool, why, text string, follow *rota.Account, cwd string) {
	ts.mu.Lock()
	ts.endWhy, ts.endText = why, text
	e, said := ts.sayEndedLocked(code, interrupted)
	if follow != nil {
		ts.heldHandoverFollow(follow, cwd)
	}
	ts.mu.Unlock()
	if said {
		ts.s.emit(e)
	}
}

// heldHandoverFollow puts the session on account a, in cwd, as its next
// holder's record has it. Called with ts.mu held.
func (ts *termSession) heldHandoverFollow(a *rota.Account, cwd string) {
	ts.account, ts.label, ts.provider, ts.cwd = a.ID, a.Label(), a.Provider, cwd
}

// heldHandoverHalted is what ended the move hand before the session was
// handed over, if anything has: a stop by somebody, or this server letting
// go of the session.
func (ts *termSession) heldHandoverHalted(hand *handover) error {
	ts.mu.Lock()
	cancel, left := hand.cancel, ts.left
	ts.mu.Unlock()
	switch {
	case cancel != "":
		return heldChangeRefuse(http.StatusConflict, "moving", "a stop by "+cancel+" ended the move; the session is stopped")
	case left:
		return heldHandoverStopping(hand)
	}
	return nil
}

// heldHandoverTake takes the move waiting on the session, to answer it:
// nil when there is none, or it has been answered.
func (ts *termSession) heldHandoverTake() *handover {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	hand := ts.hand
	ts.hand = nil
	return hand
}

// heldHandoverOn reports whether the session is moving.
func (ts *termSession) heldHandoverOn() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.hand != nil
}

// heldHandoverMoving is what typing into the session is told while it
// moves, and nil while it does not.
func (ts *termSession) heldHandoverMoving() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.hand == nil {
		return nil
	}
	return heldHandoverTyping(ts.hand)
}

// heldHandoverSent is a send's answer (letSendIn) while the session moves,
// or once it has moved from the far end the send was asked of, which
// heldHandoverSentAgain says.
const heldHandoverSent = "moving"

// heldHandoverSentAgain is a send that read the far end a move has since
// replaced: it was typed into neither, and goes again.
func heldHandoverSentAgain(name string) string {
	return "session " + name + " moved to another account as the send was asked for; send it again"
}

// heldHandoverTyping is the refusal of keystrokes, a resize or a send while
// the session moves (I4, R36).
func heldHandoverTyping(hand *handover) error {
	return heldChangeRefuse(http.StatusConflict, "moving",
		"session "+hand.plan.name+" is moving to "+heldMoveWho(hand.to)+"; typing goes on once it has")
}

// heldHandoverFailed is a move whose session was stopped and could not be
// started on the target, for why: it is stopped, and resumable where it
// was.
func heldHandoverFailed(hand *handover, why string) error {
	return refuse(http.StatusBadGateway, fmt.Sprintf("session %s was stopped, but could not be started on %s: %s; r resumes it where it was",
		hand.plan.name, heldMoveWho(hand.to), why))
}

// heldHandoverStopping is a move this server let go of before the session
// was started on the target: its CLI was stopped, so it is stopped and
// resumable, for the next daemon.
func heldHandoverStopping(hand *handover) error {
	return refuse(http.StatusServiceUnavailable, "this server is stopping; session "+hand.plan.name+
		" was stopped for its move to "+heldMoveWho(hand.to)+" and is not started there; r resumes it where it was")
}

// heldHandoverDescribe is a moving session's description: on its way, as a
// stopped session being resumed is, and not resumable meanwhile. It has not
// ended, though the CLI it is moving from may have: a session that ends
// answers its move as it does (finish). Called with the session's mu held.
func heldHandoverDescribe(doc map[string]any) {
	doc["state"], doc["resumable"] = string(heldChangeResuming), false
	doc["ended"], doc["waiting_for"] = false, ""
	delete(doc, "exit")
	delete(doc, "ended_at")
}
