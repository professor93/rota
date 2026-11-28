package api

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/professor93/rota/internal/holdwire"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/sessions"
)

// PATCH /v1/terminals/{id} with {"account":N}: a held claude session moved
// to another claude account, on the same conversation, under the same id.
//
// What a move can be refused for from the request and the store as they
// are is asked before anything changes, and before the confirm: the
// session, the conversation, the target, the arguments rebuilt for it, its
// folder, and Remote Control with the guard against it. Then what the move
// costs: a move that costs something is answered 409 confirm with the
// server's own sentence, and made only when it is asked again with
// "confirm":true. What only starting can tell (the target dying meanwhile,
// a holder that fails, a stop, the server stopping) comes after; the
// transcript copied by then is harmless, since a copy never replaces a
// newer one and a later move or resume finishes it.
//
// A stopped session moves as it resumes (held_change.go), on the target:
// claimed with its conversation in one step, read again from its record
// once claimed (heldMoveReread), listed as resuming meanwhile, its
// transcript copied to the target's home, and started under its own id
// through the one launch path, so the guard against Remote Control is
// decided for the account it lands on. A live session's move is
// moveLive's (held_handover.go).

// movePlan is a move that has passed every check: the session's name,
// whether it is live, the account it is on (nil when that has been
// removed) and the one it goes to, the request that starts it there, the
// session it is taken up as, and what moving it costs.
type movePlan struct {
	name     string
	live     bool
	from, to *rota.Account
	req      termRequest
	as       heldAs
	costs    []string
}

// The costs a move can have, as the warnings of its 409 confirm.
const (
	heldMoveTurn       = "turn"
	heldMoveOrg        = "organization"
	heldMoveOrgUnknown = "organization_unknown"
)

// moveHeld moves the held session id to the account ch names: a live one
// through moveLive, a stopped one started again there.
func (s *Server) moveHeld(r *http.Request, id string, ch *termChange) (*termSession, error) {
	ts, rec, err := s.heldMoveFind(id)
	if err != nil {
		return nil, err
	}
	p, err := s.planMove(r, ts, rec, ch)
	if err != nil {
		return nil, err
	}
	heldMovePlanned(id)
	if p.live {
		return s.moveLive(r, ts, p)
	}
	return s.heldMoveStopped(r, p, rec.Meta.Account)
}

// heldMoveFind is the session a move is of: one live here, with its record
// as it reads now, or a stopped one's record (stoppedRecord), with ts nil.
func (s *Server) heldMoveFind(id string) (*termSession, *holdwire.Record, error) {
	if !holdwire.IsID(id) || s.terminals == "" {
		return nil, nil, refuse(http.StatusNotFound, "no terminal "+id)
	}
	if ts := s.findTerminal(id); ts != nil && ts.held() && !ts.over() {
		rec := holdwire.Judge(s.terminals, id)
		return ts, &rec, nil
	}
	rec, err := s.stoppedRecord(id)
	if err != nil {
		return nil, nil, err
	}
	return nil, rec, nil
}

// planMove asks everything a move of the session could be refused for, in
// this order, before anything changes: the session (held, readable, claude,
// on a known conversation), no other session on its conversation, the
// target (it exists, is not the session's own account, is a claude account
// and could be launched), the arguments rebuilt for it, Remote Control
// (which from anybody but this machine's own user is refused, never
// readied), and then the costs, which without a confirm are 409 confirm.
// ts is the session when it is live here, and nil for a stopped one known
// from rec.
func (s *Server) planMove(r *http.Request, ts *termSession, rec *holdwire.Record, ch *termChange) (*movePlan, error) {
	view := heldMoveView(ts, rec)
	m, name := view.Meta, view.Name()
	if !view.Resumable() {
		return nil, heldChangeUnresumable(&view)
	}
	if other, on := s.onConversation(m.Conversation, view.ID); on {
		return nil, heldChangeOnConversation(other, m.Conversation)
	}

	st, err := s.openStore()
	if err != nil {
		s.log.Error("opening the store", "err", err)
		return nil, refuse(http.StatusInternalServerError, "the account store could not be opened")
	}
	from, to := st.Find(m.Account), st.Find(ch.Account)
	launchable := func() error {
		ctx, cancel := joinContexts(r.Context(), s.ctx)
		defer cancel()
		return st.Launchable(ctx, to)
	}
	switch {
	case to == nil:
		err = refuse(http.StatusNotFound, "no account "+strconv.Itoa(ch.Account))
	case to.ID == m.Account:
		err = refuse(http.StatusBadRequest, fmt.Sprintf("session %s is on account %d already", name, to.ID))
	case rota.Flavor(to.Provider) != rota.Flavor(m.Provider):
		err = heldChangeRefuse(http.StatusConflict, "provider", fmt.Sprintf(
			"session %s is a %s session and account %d is a %s account; no CLI can read another's conversation",
			name, rota.Flavor(m.Provider), to.ID, rota.Flavor(to.Provider)))
	default:
		err = launchable()
	}
	st.Close()
	if err != nil {
		return nil, err
	}

	args, _ := holdwire.ResumeArgs(m.Args, m.Conversation)
	// Claude Code finds a conversation by the folder it ran in.
	cwd := m.ConversationCwd
	if cwd == "" {
		cwd = m.Cwd
	}
	if cwd != "" {
		if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
			return nil, refuse(http.StatusBadRequest, fmt.Sprintf(
				"the folder session %s's conversation was in, %s, is gone; rota run %d --resume %s resumes it from another",
				name, cwd, to.ID, m.Conversation))
		}
	}
	// Asked, never readied, here: remoteArgs changes nothing, so a move
	// refused for Remote Control is refused before it is asked to be
	// confirmed, and leaves the target's setting as it was.
	if !localPrincipal(r) {
		if asks, _ := holdwire.AsksRemoteControl(args, cwd); asks {
			return nil, refuse(http.StatusForbidden, "session "+name+
				" was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach")
		}
	}
	asks, err := remoteArgs(r, to, args, cwd)
	if err != nil {
		return nil, err
	}
	// What argsFor would refuse for an account whose Remote Control stays
	// off, asked here as it would ask it, writing nothing: a guard the
	// policy tier would lift, and --settings that cannot be folded into it.
	if rota.Flavor(to.Provider) == "claude" && !to.RemoteControl && !asks {
		if holdwire.ReadManaged(args).Reenables {
			return nil, refuse(http.StatusBadRequest, managedReenables)
		}
		if _, _, err := holdwire.GuardRemoteControl(args, cwd, ""); err != nil {
			return nil, refuse(http.StatusBadRequest, guardUnread)
		}
	}
	// The folder confined as any terminal's is.
	if _, err := s.terminalCwd(cwd); err != nil {
		return nil, err
	}

	p := &movePlan{name: name, live: ts != nil, from: from, to: to}
	p.costs = moveCosts(p.live, from, to)
	if len(p.costs) > 0 && !ch.Confirm {
		return nil, &changeRefusal{code: http.StatusConflict, reason: "confirm",
			msg: moveSentence(name, to, p.costs), warnings: p.costs}
	}
	p.req = termRequest{Account: to.ID, Args: args, Cwd: cwd, Label: m.Name, Env: ch.Env, why: whyMoved}
	p.as = heldAs{id: view.ID, conversation: m.Conversation, convCwd: m.ConversationCwd}
	if !p.live {
		// A stopped session starts at the requester's size, its output
		// going on from the furthest its record, its recording and this
		// server's own copy of it reached, as a resume's does. A live one
		// keeps its own size and goes on from where it is when it moves.
		p.req.Cols, p.req.Rows = heldSize(ch.Cols, ch.Rows)
		p.as.offset = max(m.End, recordedEnd(s.terminals, view.ID))
		if old := s.findTerminal(view.ID); old != nil && old.held() && old.over() {
			p.as.offset = max(p.as.offset, old.end())
		}
	}
	return p, nil
}

// heldMoveView is the session a move is planned for, as a record: a live
// one as this server holds it, which knows its conversation before its
// record may (a session resumed or moved is on it from the start), and a
// stopped one as its record reads. It reads as stopped either way, so
// Record.Resumable and heldChangeUnresumable ask of it what a resume asks.
func heldMoveView(ts *termSession, rec *holdwire.Record) holdwire.Record {
	if ts == nil {
		return *rec
	}
	view := holdwire.Record{ID: ts.id, Dir: rec.Dir, State: holdwire.StateEnded}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	h, ok := ts.back.(*heldTerm)
	if !ok {
		return view
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := &holdwire.Meta{ID: ts.id, Name: ts.name, Kind: ts.kind, Account: ts.account, Provider: ts.provider,
		Cwd: ts.cwd, Args: h.args, Conversation: h.conv, ConversationName: h.convName, ConversationCwd: h.convCwd}
	if rec.Meta != nil {
		// What this server has not been told yet, from the record.
		if m.Conversation == "" {
			m.Conversation, m.ConversationCwd = rec.Meta.Conversation, rec.Meta.ConversationCwd
		}
		if m.Args == nil {
			m.Args = rec.Meta.Args
		}
	}
	view.Meta = m
	return view
}

// moveCosts is what moving a session from one account to another costs:
// "turn" when it is live, since whatever its CLI is doing in this turn is
// lost, and "organization" when the two accounts are in different
// organizations, or "organization_unknown" when either's is not known (from
// is nil for an account that has been removed), since Claude Code keeps
// Claude's earlier thinking to the organization it was written in
// (holdwire.MoveThinking). None at all is a stopped session moving within
// one organization, which needs no confirm.
func moveCosts(live bool, from, to *rota.Account) []string {
	var costs []string
	if live {
		costs = append(costs, heldMoveTurn)
	}
	switch {
	case from == nil || to == nil || from.Org == "" || to.Org == "":
		costs = append(costs, heldMoveOrgUnknown)
	case from.Org != to.Org:
		costs = append(costs, heldMoveOrg)
	}
	return costs
}

// moveSentence is a move's confirm: what it is, and what each of its costs
// is, in one sentence apiece, joined by single spaces.
func moveSentence(name string, to *rota.Account, costs []string) string {
	who := heldMoveWho(to)
	out := []string{"Move " + name + " to " + who + "?"}
	for _, c := range costs {
		switch c {
		case heldMoveTurn:
			out = append(out, "Its CLI is stopped and starts again there on the same conversation; whatever it is doing in this turn is lost.")
		case heldMoveOrg:
			out = append(out, who+" is in another organization: "+holdwire.MoveThinking)
		case heldMoveOrgUnknown:
			out = append(out, "rota cannot tell whether "+who+" is in the same organization: "+holdwire.MoveThinking)
		}
	}
	return strings.Join(out, " ")
}

// heldMovePlanned is called with a move's session id once its move is
// planned and before anything is claimed. A test's seam for what happens
// to the session in that moment; nothing otherwise.
var heldMovePlanned = func(string) {}

// heldMoveWho is how a move names the account it goes to: #N label.
func heldMoveWho(a *rota.Account) string {
	return "#" + strconv.Itoa(a.ID) + " " + a.Label()
}

// heldMoveStopped moves a stopped session as a resume starts one, on the
// target: a place under max_sessions, its folder confined as any
// terminal's is, and the session claimed with its conversation
// (heldChangeClaim), so it is listed as resuming and no resume, move or
// forget of it, and no other session on its conversation, can start
// meanwhile. Once claimed, nothing else can change it, so its record is
// read again (heldMoveReread): a forget, or a resume that ran and stopped,
// between the plan and the claim is seen, and the offset is taken from
// that reading. Only then is its transcript copied to the target's home, so
// a move refused up to there copies nothing, and then it is started under
// its own id. This is startStopped with the recheck and the copy in it.
// from is the account the session was on, said in the audit line even when
// it has been removed since.
func (s *Server) heldMoveStopped(r *http.Request, p *movePlan, from int) (*termSession, error) {
	id := p.as.id
	list, err := s.reserveTerminal()
	if err != nil {
		return nil, err
	}
	defer list(nil)
	cwd, err := s.terminalCwd(p.req.Cwd)
	if err != nil {
		return nil, err
	}
	if err := s.heldChangeClaim(id, p.as.conversation, true); err != nil {
		return nil, err
	}
	defer s.heldChangeDone(id)
	rec, offset, err := s.heldMoveReread("move", id, p.name, p.as.conversation, from, p.as.offset)
	if err != nil {
		return nil, err
	}
	p.as.offset = offset
	if err := s.heldMoveCopy(p); err != nil {
		return nil, err
	}
	ts, err := s.startHeldAs(r, termKindAccount, &p.req, cwd, list, &p.as)
	if err != nil {
		return nil, err
	}
	_, dropped := holdwire.ResumeArgs(rec.Meta.Args, p.as.conversation)
	ts.audit("terminal moved", "account", p.to.ID, "from", from, "by", who(r).Name, "dropped", dropped)
	return ts, nil
}

// heldMoveReread reads the record of the stopped session id again once it
// is claimed (heldChangeClaim), since anything could have happened to it
// between the reading a change was planned on and the claim. what is the
// change, "move" or "resume", and name what the session was called when it
// was planned. The record must still be there (404 not_found: a forget got
// there first), still stopped (409 running), resumable on the conversation
// conv (409 moving), and on account (409 moving; 0 asks nothing of the
// account, and for a move it is the account the session moves from).
// offset is where its output goes on from: the furthest of first (what the
// plan read), its record's end, its recording's, and this server's own
// ended copy of it, so a resume that ran and stopped meanwhile is gone on
// from, never gone back over.
func (s *Server) heldMoveReread(what, id, name, conv string, account int, first int64) (*holdwire.Record, int64, error) {
	rec := holdwire.Judge(s.terminals, id)
	if noRecord(&rec) {
		return nil, 0, heldChangeRefuse(http.StatusNotFound, "not_found",
			"session "+name+" was forgotten while the "+what+" was asked for")
	}
	m := rec.Meta
	switch {
	case rec.State != holdwire.StateEnded && rec.State != holdwire.StateInterrupted:
		return nil, 0, heldChangeRefuse(http.StatusConflict, "running",
			"session "+rec.Name()+" started again while the "+what+" was asked for; stop it first")
	case !rec.Resumable() || m.Conversation != conv:
		return nil, 0, heldChangeRefuse(http.StatusConflict, "moving",
			"session "+rec.Name()+" is on another conversation now; ask again")
	case account != 0 && m.Account != account:
		return nil, 0, heldChangeRefuse(http.StatusConflict, "moving", fmt.Sprintf(
			"session %s moved to account %d while the %s was asked for; ask again", rec.Name(), m.Account, what))
	}
	offset := max(first, m.End, recordedEnd(s.terminals, id))
	if old := s.findTerminal(id); old != nil && old.held() && old.over() {
		offset = max(offset, old.end())
	}
	return &rec, offset, nil
}

// heldMoveCopy brings the session's transcript to the target's home when
// that does not hold it, or holds an older copy, from whichever account of
// the same flavour holds it (sessions.CopyForResume). A removed account is
// in no home rota knows of, so nothing comes from it.
func (s *Server) heldMoveCopy(p *movePlan) error {
	st, err := s.openStore()
	if err != nil {
		s.log.Error("opening the store", "err", err)
		return refuse(http.StatusInternalServerError, "the account store could not be opened")
	}
	defer st.Close()
	to := st.Find(p.to.ID)
	if to == nil {
		return refuse(http.StatusNotFound, "no account "+strconv.Itoa(p.to.ID))
	}
	if err := sessions.CopyForResume(st, to, p.as.conversation); err != nil {
		s.log.Error("a conversation could not be copied for a move", "terminal", p.as.id,
			"account", to.ID, "err", err)
		short := p.as.conversation
		if len(short) > 8 {
			short = short[:8]
		}
		return refuse(http.StatusInternalServerError,
			fmt.Sprintf("the conversation %s could not be copied to account %d", short, to.ID))
	}
	return nil
}
