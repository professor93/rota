package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
)

// PATCH /v1/terminals/{id}: a held session changed, in one of three ways.
// A stopped one is resumed under its own id on its conversation, a session
// is moved to another claude account (held_move.go), or a stopped one is
// forgotten. Each is the rota daemon's alone, since only it holds sessions.
//
// A resume never replays what the session was started with. Its arguments
// are rebuilt (holdwire.ResumeArgs) and go through the one launch path
// every session takes (prepareHeld: chooseTerminal, then argsFor), so
// Remote Control and the guard against it are decided again, for the
// account the session lands on; the record never holds the guard.

// termChange is the body of a PATCH: exactly one of resume, account or
// forget, with what goes with it.
type termChange struct {
	Resume  bool     `json:"resume"`
	Account int      `json:"account"`
	Confirm bool     `json:"confirm"`
	Forget  bool     `json:"forget"`
	Cols    uint16   `json:"cols"`
	Rows    uint16   `json:"rows"`
	Env     []string `json:"env"`
}

// changeRefusal is a PATCH refused with a reason a program can act on:
// written {"error":msg,"reason":reason}, with warnings when there are any.
type changeRefusal struct {
	code        int
	reason, msg string
	warnings    []string
}

func (c *changeRefusal) Error() string { return c.msg }

// heldAs is a stopped held session taken up again under its own id: the
// conversation it was on and the folder that is in, and the offset its
// output goes on from. account is the account its record was on when it
// was read, which it must still be on once it is claimed, 0 leaving that
// unasked, and name what it was called then (heldChangeRecheck).
type heldAs struct {
	id, conversation, convCwd string
	offset                    int64
	account                   int
	name                      string
}

// The sentences this file answers with, beside the ones built from a
// session's name.
const (
	heldChangeOne      = "a change to a terminal is one of resume, account or forget"
	heldChangeConfirm  = "confirm goes with account"
	heldChangeForget   = "forget takes nothing else"
	heldChangeNotHeld  = "this server runs its terminals itself, so it holds no session to resume, move or forget; the rota daemon does that"
	heldChangeShell    = "a shell has no conversation to resume"
	heldChangeProvider = "only a Claude Code session resumes: rota knows its conversation from Claude Code's own registry"
)

// heldChangeRefuse is a changeRefusal with no warnings.
func heldChangeRefuse(code int, reason, msg string) error {
	return &changeRefusal{code: code, reason: reason, msg: msg}
}

/* ------------------------------------------------------------- the route --- */

// changeTerminal is PATCH /v1/terminals/{id}. The body is read strictly and
// must say exactly one thing; env is taken only over the control socket, as
// a new terminal's is. The answer is the session's description, {"ok":true}
// for a forget, or a refusal with its reason.
func (s *Server) changeTerminal(w http.ResponseWriter, r *http.Request) {
	var ch termChange
	if err := strictJSON(r.Body, &ch); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	n := 0
	for _, on := range []bool{ch.Resume, ch.Account != 0, ch.Forget} {
		if on {
			n++
		}
	}
	switch {
	case n != 1:
		fail(w, http.StatusBadRequest, heldChangeOne)
		return
	case ch.Confirm && ch.Account == 0:
		fail(w, http.StatusBadRequest, heldChangeConfirm)
		return
	case ch.Forget && (ch.Cols != 0 || ch.Rows != 0 || ch.Env != nil):
		fail(w, http.StatusBadRequest, heldChangeForget)
		return
	}
	if !localPrincipal(r) && ch.Env != nil {
		fail(w, http.StatusForbidden, envLocal)
		return
	}
	if ch.Env != nil && len(ch.Env) == 0 {
		fail(w, http.StatusBadRequest, envEmpty)
		return
	}
	if s.opts.HoldCommand == nil {
		heldChangeWrite(w, &changeRefusal{code: http.StatusConflict, reason: "not_held", msg: heldChangeNotHeld})
		return
	}
	id := r.PathValue("id")
	var (
		ts  *termSession
		err error
	)
	switch {
	case ch.Resume:
		ts, err = s.resumeHeld(r, id, &ch)
	case ch.Forget:
		err = s.forgetHeld(r, id)
	default:
		ts, err = s.moveHeld(r, id, &ch)
	}
	var no *changeRefusal
	switch {
	case errors.As(err, &no):
		heldChangeWrite(w, no)
	case err != nil:
		s.report(w, r, err)
	case ts == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusOK, ts.view())
	}
}

// heldChangeWrite writes a refusal.
func heldChangeWrite(w http.ResponseWriter, no *changeRefusal) {
	doc := map[string]any{"error": no.msg, "reason": no.reason}
	if len(no.warnings) > 0 {
		doc["warnings"] = no.warnings
	}
	writeJSON(w, no.code, doc)
}

/* ------------------------------------------------------------- resuming --- */

// resumeHeld starts a stopped claude session again under its own id, on
// its conversation, from the folder that conversation is in, at the
// requester's size, its output going on from where it had got to. The
// session's own record is left as it was until a new holder takes the
// directory, so a resume that cannot start leaves it stopped and resumable.
func (s *Server) resumeHeld(r *http.Request, id string, ch *termChange) (*termSession, error) {
	rec, err := s.stoppedRecord(id)
	if err != nil {
		return nil, err
	}
	m, name := rec.Meta, rec.Name()
	if !rec.Resumable() {
		return nil, heldChangeUnresumable(rec)
	}
	if err := s.onConversation(m.Conversation, id); err != nil {
		return nil, err
	}
	args, dropped := holdwire.ResumeArgs(m.Args, m.Conversation)
	// Claude Code finds a conversation by the folder it ran in.
	cwd := m.ConversationCwd
	if cwd == "" {
		cwd = m.Cwd
	}
	if err := heldChangeFolder(name, cwd, m.Account, m.Conversation); err != nil {
		return nil, err
	}
	// Remote Control is taken up again only by this machine's own user, or,
	// where the server file lets a control principal ask for it, as the
	// request's remote_control when it is rota's own flag (heldChangeOwnRemote).
	// Asked here, where nothing is changed yet; argsFor then readies it, or
	// refuses what it cannot read, as for any session.
	args, own := s.heldChangeOwnRemote(r, args)
	if err := heldChangeRemote(r, name, args, cwd); err != nil {
		return nil, err
	}
	// Past heldChangeRemote, arguments that ask for Remote Control are this
	// machine's own user's, readied by argsFor as rota's own flag is: both
	// are audited as a terminal started with Remote Control is.
	asks, _ := holdwire.AsksRemoteControl(args, cwd)
	remote := own.on || asks
	req := termRequest{Account: m.Account, Args: args, Cwd: cwd, Label: m.Name, Env: ch.Env, RemoteControl: own, why: whyResumed}
	req.Cols, req.Rows = heldSize(ch.Cols, ch.Rows)
	// From the furthest of what its record, its recording and this
	// server's own copy of it reached.
	offset := s.stoppedOffset(id, m.End)
	as := &heldAs{id: id, conversation: m.Conversation, convCwd: m.ConversationCwd, offset: offset, account: m.Account, name: name}
	ts, err := s.startStopped(r, id, &req, as, "resume", nil)
	if err != nil {
		return nil, err
	}
	ts.audit("terminal resumed", "account", m.Account, "by", who(r).Name, "dropped", dropped)
	if remote {
		ts.audit("terminal remote control", "account", m.Account, "by", who(r).Name)
	}
	return ts, nil
}

// heldChangeUnresumable is why a stopped session cannot be resumed, in the
// words for each case Record.Resumable rules out.
func heldChangeUnresumable(rec *holdwire.Record) error {
	m, name := rec.Meta, rec.Name()
	msg := ""
	switch {
	case m == nil || m.Kind != holdwire.KindAccount:
		msg = heldChangeShell
	case rota.Flavor(m.Provider) != "claude":
		msg = heldChangeProvider
	case m.Conversation == "":
		msg = fmt.Sprintf("rota never learned which conversation session %s was in; rota run %d --resume <id> resumes one by its id", name, m.Account)
	case heldChangeNoID(m.Conversation):
		msg = fmt.Sprintf("session %s's conversation, %q, is not a Claude Code session id, so rota does not hand it to --resume", name, m.Conversation)
	default:
		msg = "session " + name + " was started with --cloud, --remote or --teleport, so its conversation is not on this machine to resume"
	}
	return heldChangeRefuse(http.StatusConflict, "conversation", msg)
}

// heldChangeNoID reports whether conv is not one of Claude Code's session
// ids, which ResumeArgs refuses to put on a command line.
func heldChangeNoID(conv string) bool {
	args, _ := holdwire.ResumeArgs(nil, conv)
	return args == nil
}

// heldChangeOnConversation is a conversation another session is on: two
// CLIs on one transcript would fork it.
func heldChangeOnConversation(other, conv string) error {
	return heldChangeRefuse(http.StatusConflict, "conversation",
		"session "+other+" is on conversation "+heldChangeShort(conv)+"; attach to it, or m moves it")
}

// heldChangeShort is a conversation id as a sentence names it: its first
// eight characters.
func heldChangeShort(conv string) string {
	return conv[:min(len(conv), 8)]
}

// heldChangeFolder refuses a resume or a move of session name from the
// folder cwd its conversation was in once that folder is gone, saying how
// account resumes it from another; nil while it is there, or for none.
func heldChangeFolder(name, cwd string, account int, conv string) error {
	if cwd == "" {
		return nil
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		return refuse(http.StatusBadRequest, fmt.Sprintf(
			"the folder session %s's conversation was in, %s, is gone; rota run %d --resume %s resumes it from another",
			name, cwd, account, conv))
	}
	return nil
}

// heldChangeOwnRemote is what a resume or a move over TCP makes of rota's own
// Remote Control flag among a session's arguments, as a terminal started with
// remote_control keeps it (holdwire.OwnRemoteControl). Where the server file
// lets a control principal ask for Remote Control (Terminal.RemoteControl),
// and that flag is the only Remote Control the arguments hold, it answers the
// arguments without it and the request's remote_control it stands for, so the
// session is readied for it as createTerminal readies one, and audited the
// same way. Otherwise, and over the control socket, the arguments are
// answered as they are, for heldChangeRemote and remoteArgs to read.
func (s *Server) heldChangeOwnRemote(r *http.Request, args []string) ([]string, remoteControl) {
	if localPrincipal(r) || !s.opts.Terminal.RemoteControl {
		return args, remoteControl{}
	}
	rest, name, ok := holdwire.OwnRemoteControl(args)
	if !ok {
		return args, remoteControl{}
	}
	return rest, remoteControl{on: true, name: name}
}

// heldChangeRemote refuses, from anybody but this machine's own user, a
// resume or a move of session name whose arguments ask for Remote Control:
// asked where nothing is changed yet, never readied.
func heldChangeRemote(r *http.Request, name string, args []string, cwd string) error {
	if localPrincipal(r) {
		return nil
	}
	if asks, _ := holdwire.AsksRemoteControl(args, cwd); asks {
		return refuse(http.StatusForbidden, "session "+name+
			" was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach")
	}
	return nil
}

// stoppedOffset is where the output of the stopped session id goes on from
// when it starts again: the furthest of from, what its recording reached,
// and this server's own copy of it. Offsets for one id never go backwards.
func (s *Server) stoppedOffset(id string, from int64) int64 {
	offset := max(from, recordedEnd(s.terminals, id))
	if old := s.findTerminal(id); old != nil && old.held() && old.over() {
		offset = max(offset, old.end())
	}
	return offset
}

// heldSize is the size a stopped session starts at: the requester's, with
// 120×40 for what it does not say, bounded as every size is.
func heldSize(cols, rows uint16) (uint16, uint16) {
	if cols == 0 {
		cols = 120
	}
	if rows == 0 {
		rows = 40
	}
	return boundSize(cols, rows)
}

// startStopped starts the stopped held session id again, as req and as say,
// for what, a "resume" or a stopped session's "move": a place under
// max_sessions, the folder confined as any terminal's is, the session taken
// (heldChangeClaim, which also claims its conversation), its record read
// again (heldChangeRecheck), then bring, when there is one (a move's copy
// of its transcript to the target's home, so a change refused up to there
// copies nothing), and the holder started and listed under its own id.
func (s *Server) startStopped(r *http.Request, id string, req *termRequest, as *heldAs, what string, bring func() error) (*termSession, error) {
	list, err := s.reserveTerminal()
	if err != nil {
		return nil, err
	}
	// A session that never gets as far as being listed gives its place
	// back; one that was listed has made this a no-op.
	defer list(nil)
	cwd, err := s.terminalCwd(req.Cwd)
	if err != nil {
		return nil, err
	}
	conv := ""
	if as != nil {
		conv = as.conversation
	}
	heldChangeBeforeClaim(id)
	if err := s.heldChangeClaim(id, conv, true); err != nil {
		return nil, err
	}
	defer s.heldChangeDone(id)
	if as != nil {
		if err := s.heldChangeRecheck(as, what); err != nil {
			return nil, err
		}
	}
	if bring != nil {
		if err := bring(); err != nil {
			return nil, err
		}
	}
	kind := termKindAccount
	if req.Kind == termKindShell {
		kind = termKindShell
	}
	return s.startHeldAs(r, kind, req, cwd, list, as)
}

// heldChangeBeforeClaim is called with a stopped session's id just before
// its start claims it, after its record was read. A test's seam for what
// happens to the session in that moment; nothing otherwise.
var heldChangeBeforeClaim = func(string) {}

// heldChangeRecheck reads the record of a stopped session again once it is
// claimed, since it was read before (store.Open's lock among what lies
// between): what, "resume" or "move", is refused unless the session is
// still there (404 not_found: a forget got there first), still stopped
// (409 running), readable (409 foreign), resumable (409 conversation, as the
// first check answers), on the same conversation (409 moving), and on the
// same account (409 moving; for a move the account it moves from), each
// refusal saying what changed, of the session by the name it had when it
// was read. Its offset is taken from what was
// just read, so a life it had in between (resumed and stopped meanwhile) is
// gone on from where that one got to, and never from further back.
func (s *Server) heldChangeRecheck(as *heldAs, what string) error {
	rec := holdwire.Judge(s.terminals, as.id)
	name := as.name
	if name == "" {
		name = as.id
	}
	switch m := rec.Meta; {
	case noRecord(&rec):
		return heldChangeRefuse(http.StatusNotFound, "not_found", "session "+name+" was forgotten while the "+what+" was asked for")
	case rec.State == holdwire.StateLive:
		return heldChangeRefuse(http.StatusConflict, "running", "session "+name+" started again while the "+what+" was asked for; stop it first")
	case rec.State != holdwire.StateEnded && rec.State != holdwire.StateInterrupted:
		return heldChangeRefuse(http.StatusConflict, "foreign", "session "+name+"'s record cannot be read any more, so the "+what+" is not made")
	case !rec.Resumable():
		return heldChangeUnresumable(&rec)
	case m.Conversation != as.conversation:
		return heldChangeRefuse(http.StatusConflict, "moving", "session "+name+" is on another conversation now; ask again")
	case as.account != 0 && m.Account != as.account:
		return heldChangeRefuse(http.StatusConflict, "moving", fmt.Sprintf("session %s moved to account %d while the %s was asked for; ask again", name, m.Account, what))
	}
	as.offset = s.stoppedOffset(as.id, max(as.offset, rec.Meta.End))
	return nil
}

/* ----------------------------------------------------------- forgetting --- */

// forgetHeld takes a stopped session's record away: its directory under
// the store's terminals, under that directory's own lock, as keep_stopped's
// expiry does, and then this server's own copy of it. Its recording, its
// folder and any worktree are never touched.
func (s *Server) forgetHeld(r *http.Request, id string) error {
	rec, err := s.stoppedRecord(id)
	if err != nil {
		return err
	}
	if err := s.heldChangeClaim(id, "", false); err != nil {
		return err
	}
	defer s.heldChangeDone(id)
	release, err := holdwire.Lock(rec.Dir)
	if errors.Is(err, holdwire.ErrHeld) {
		return heldChangeRefuse(http.StatusConflict, "running", "session "+rec.Name()+" is running; only a stopped session is forgotten")
	}
	if err != nil {
		return err
	}
	defer release()
	if err := os.RemoveAll(rec.Dir); err != nil {
		s.log.Warn("a stopped held session could not be forgotten", "terminal", id, "err", err)
		return err
	}
	if ts := s.findTerminal(id); ts != nil && ts.over() {
		s.dropTerminalIf(ts)
	}
	s.log.Info("held session forgotten", "terminal", id, "by", who(r).Name)
	return nil
}

/* ------------------------------------------------- which one, and whose --- */

// stoppedRecord is the record of the stopped held session id, read afresh,
// or why there is none to change: 404 for an id nobody knows, 409 running
// for one that runs, foreign for one this rota cannot read, not_held for a
// terminal that is not a held session, and moving for one on its way back
// already.
func (s *Server) stoppedRecord(id string) (*holdwire.Record, error) {
	if !holdwire.IsID(id) || s.terminals == "" {
		return nil, refuse(http.StatusNotFound, "no terminal "+id)
	}
	s.termsMu.Lock()
	ts := s.terms[id]
	started, pending := s.pending[id]
	_, resuming := s.resumingRecords[id]
	s.termsMu.Unlock()
	if ts != nil && !ts.held() {
		return nil, heldChangeRefuse(http.StatusConflict, "not_held",
			"terminal "+id+" is not a held session; only a held session is resumed, moved or forgotten")
	}
	if pending && started && (ts == nil || ts.over()) {
		name := id
		if ts != nil {
			name = heldChangeName(ts)
		} else if rec := holdwire.Judge(s.terminals, id); !noRecord(&rec) {
			name = rec.Name()
		}
		if ts == nil && !resuming {
			// A new session, which startHeldAs marks pending until it is
			// listed: neither resumed nor moved, only starting.
			return nil, heldChangeRefuse(http.StatusConflict, "moving", "session "+name+" is starting; wait for that to finish")
		}
		return nil, heldChangeMoving(name)
	}
	if ts != nil && !ts.over() {
		if ts.heldHandoverOn() {
			return nil, heldChangeMoving(heldChangeName(ts))
		}
		return nil, heldChangeRefuse(http.StatusConflict, "running",
			"session "+heldChangeName(ts)+" is running; only a stopped session is resumed or forgotten")
	}
	rec := holdwire.Judge(s.terminals, id)
	switch rec.State {
	case holdwire.StateEnded, holdwire.StateInterrupted:
		return &rec, nil
	case holdwire.StateLive:
		return nil, heldChangeRefuse(http.StatusConflict, "running",
			"session "+rec.Name()+" is running; only a stopped session is resumed or forgotten")
	case holdwire.StateUnreadable:
		msg := "session " + rec.Name() + " has a record this rota cannot read, so it can neither resume nor forget it; the rota that made it can"
		if by := holdwire.MadeBy(rec.Meta); by != "unknown" {
			msg = "session " + rec.Name() + " was made by rota " + by + ", which this rota can neither resume nor forget; that version can"
		}
		return nil, heldChangeRefuse(http.StatusConflict, "foreign", msg)
	}
	if noRecord(&rec) {
		return nil, refuse(http.StatusNotFound, "no terminal "+id)
	}
	return nil, heldChangeRefuse(http.StatusConflict, "foreign",
		"session "+id+"'s record cannot be read, so this rota can neither resume nor forget it")
}

// heldChangeMoving is a change that arrives while a resume or a move of the
// same session is under way.
func heldChangeMoving(name string) error {
	return heldChangeRefuse(http.StatusConflict, "moving", "session "+name+" is being resumed or moved already; wait for that to finish")
}

// heldChangeName is what a session this server holds is called.
func heldChangeName(ts *termSession) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if h, ok := ts.back.(*heldTerm); ok {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.name()
	}
	return ts.id
}

// heldChangeClaim makes a stopped held session this server's to start
// again (resume) or to forget, in one step under termsMu, so that two
// changes can never both have it. One that is live, on its way back, or
// being forgotten is refused, 409 moving. With conv, the conversation is
// claimed in the same step: refused while another live or pending session
// is on it (I6), so two resumes of two sessions on one conversation never
// both start.
//
// The id is marked pending: true for a resume, which has its place under
// max_sessions already, and false for a forget. A sweep, a second resume, a
// move or a forget leaves it alone meanwhile. An ended copy this server
// still lists stays listed, read as resuming, until the next life replaces
// it, so the id never goes missing and nothing it had got to is lost if the
// resume fails. heldChangeDone lets go of the mark.
func (s *Server) heldChangeClaim(id, conv string, resume bool) error {
	var (
		records []holdwire.Record
		claimed holdwire.Record
	)
	if s.terminals != "" {
		if conv != "" {
			records = holdwire.Scan(s.terminals)
		}
		claimed = holdwire.Judge(s.terminals, id)
	}
	s.termsMu.Lock()
	defer s.termsMu.Unlock()
	ts := s.terms[id]
	name := func() string {
		switch {
		case ts != nil:
			return heldChangeName(ts)
		case claimed.Meta != nil:
			return claimed.Name()
		}
		return id
	}
	if started, on := s.pending[id]; on {
		if !started {
			return heldChangeRefuse(http.StatusConflict, "moving", "session "+name()+" is being forgotten")
		}
		return heldChangeMoving(name())
	}
	if ts != nil && !ts.over() {
		return heldChangeMoving(name())
	}
	if conv != "" {
		if err := s.heldChangeOnLocked(records, conv, id); err != nil {
			return err
		}
	}
	s.pending[id] = resume
	if h, ok := heldChangeBack(ts); ok && resume {
		h.mu.Lock()
		h.resuming = true
		h.mu.Unlock()
	}
	// A session known only from its record is described from the record
	// it was claimed with, as resuming, until heldChangeDone: its directory
	// is the new holder's from early on, and reads live or half-written.
	if resume && ts == nil && claimed.Meta != nil {
		if s.resumingRecords == nil {
			s.resumingRecords = map[string]holdwire.Record{}
		}
		claimed.State = heldChangeResuming
		s.resumingRecords[id] = claimed
	}
	return nil
}

// heldChangeResuming is the state a session on its way back is described
// in, in memory and from its record alike.
const heldChangeResuming holdwire.RecordState = "resuming"

// heldChangeBack is ts's holder, when ts is a held session, read under
// ts.mu (far).
func heldChangeBack(ts *termSession) (*heldTerm, bool) {
	if ts == nil {
		return nil, false
	}
	h, ok := ts.far().(*heldTerm)
	return h, ok
}

// heldChangeDone lets go of what heldChangeClaim took: the pending mark,
// and a stop that cancelled the start. An ended copy still listed after a
// resume that did not start is as it was again, and stays listed for
// keepEnded from now, as a session that has just ended does.
func (s *Server) heldChangeDone(id string) {
	s.termsMu.Lock()
	delete(s.pending, id)
	delete(s.cancelled, id)
	delete(s.resumingRecords, id)
	ts := s.terms[id]
	keep := s.keepEnded()
	s.termsMu.Unlock()
	h, ok := heldChangeBack(ts)
	if !ok {
		return
	}
	h.mu.Lock()
	was := h.resuming
	h.resuming = false
	h.mu.Unlock()
	if was && ts.over() {
		time.AfterFunc(keep, func() { s.dropTerminalIf(ts) })
	}
}

// cancelPending marks a stopped session on its way back as cancelled by
// by, which a stop of it does: its start then starts no holder, or hangs
// up the one it started as soon as that is ready. False is an id that is
// not on its way back: none pending, a forget, or a session live already.
func (s *Server) cancelPending(id, by string) bool {
	s.termsMu.Lock()
	defer s.termsMu.Unlock()
	if started, on := s.pending[id]; !on || !started {
		return false
	}
	if ts := s.terms[id]; ts != nil && !ts.over() {
		return false
	}
	if s.cancelled == nil {
		s.cancelled = map[string]string{}
	}
	s.cancelled[id] = by
	return true
}

// heldChangeCancelledBy is who cancelled the start of id, if anybody did.
func (s *Server) heldChangeCancelledBy(id string) (string, bool) {
	s.termsMu.Lock()
	defer s.termsMu.Unlock()
	by, ok := s.cancelled[id]
	return by, ok
}

// heldChangeListing is called with a stopped session's id as its new life
// is about to be listed, after the last look for a stop. A test's seam for
// a stop arriving in that moment; nothing otherwise.
var heldChangeListing = func(string) {}

// heldChangeCancelled answers a start a stop cancelled: nil when none did.
// A holder h started for it already is hung up, so that it records its own
// ending and the session reads stopped, and is let go of once it has.
func (s *Server) heldChangeCancelled(id string, h *heldTerm) error {
	by, cancelled := s.heldChangeCancelledBy(id)
	if !cancelled {
		return nil
	}
	if h != nil {
		h.hangUp()
		go heldChangeLetGo(h, termKillAfter+holdKillLater)
	}
	return heldChangeStopped(by)
}

// heldChangeStopped is the answer to a start a stop by by cancelled.
func heldChangeStopped(by string) error {
	return heldChangeRefuse(http.StatusConflict, "moving", "a stop by "+by+" ended the resume; the session is stopped")
}

// heldChangeLetGo waits for a hung-up holder that is no session's to let go
// of its lock, which it does once it has recorded its ending, and kills it
// if it has not within wait, the time a stopped session is given. Then the
// link goes.
func heldChangeLetGo(h *heldTerm, wait time.Duration) {
	lock := holdwire.LockPath(h.dir)
	for deadline := time.Now().Add(wait); holdwire.Locked(lock) && time.Now().Before(deadline); {
		time.Sleep(holdSettlePoll)
	}
	if holdwire.Locked(lock) {
		h.end()
	}
	h.close()
}

// onConversation refuses, 409 conversation, while a live or pending held
// session other than except is on the conversation conv, and is nil while
// none is. One conversation runs in one session at a time, since two CLIs
// on one transcript would fork it.
func (s *Server) onConversation(conv, except string) error {
	if conv == "" {
		return nil
	}
	var records []holdwire.Record
	if s.terminals != "" {
		records = holdwire.Scan(s.terminals)
	}
	s.termsMu.Lock()
	defer s.termsMu.Unlock()
	return s.heldChangeOnLocked(records, conv, except)
}

// heldChangeOnLocked is onConversation over records scanned already, with
// termsMu held: a live held session this server holds whose conversation is
// conv, a new terminal starting on it, or a record on conv that is on its
// way back (pending) or running with no live session here. A running
// record whose session here is over is a holder still letting go — the
// hung-up target of a stopped move or resume, its CLI still shutting down
// — and is on conv until it records its ending, said as ending.
func (s *Server) heldChangeOnLocked(records []holdwire.Record, conv, except string) error {
	if name, on := s.resumeClaims[conv]; on {
		return heldChangeOnConversation(name, conv) // a new terminal starting on it (terminalsClaim)
	}
	for id, ts := range s.terms {
		if id == except {
			continue
		}
		ts.mu.Lock()
		h, ok := ts.back.(*heldTerm)
		on, name := false, ""
		if ok {
			h.mu.Lock()
			on, name = !ts.ended && h.conv == conv, h.name()
			h.mu.Unlock()
		}
		ts.mu.Unlock()
		if on {
			return heldChangeOnConversation(name, conv)
		}
	}
	for _, r := range records {
		if r.ID == except || r.Meta == nil || r.Meta.Conversation != conv {
			continue
		}
		if s.pending[r.ID] {
			return heldChangeOnConversation(r.Name(), conv)
		}
		if !r.Running() {
			continue
		}
		if ts := s.terms[r.ID]; ts == nil {
			return heldChangeOnConversation(r.Name(), conv)
		} else if ts.over() {
			return heldChangeRefuse(http.StatusConflict, "conversation",
				"session "+r.Name()+" is ending on conversation "+heldChangeShort(conv)+"; try again in a moment")
		}
	}
	return nil
}
