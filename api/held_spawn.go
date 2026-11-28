package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/ring"
	"github.com/professor93/rota/internal/termenv"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/store"
	"github.com/professor93/rota/wire"
)

// How a daemon comes to hold terminals: the claim on its store, and each
// holder started, asked and either linked to or turned into the answer a
// terminal this server ran itself would have given. The far end each one
// becomes is held.go's.

/* --------------------------------------------------------------- the claim --- */

// claimDaemon makes this server the one daemon of its store, or says which
// process already is, as a holdwire.DaemonRunning.
func (s *Server) claimDaemon() error {
	st, err := s.openStore()
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	terminals, err := st.TerminalDir()
	st.Close()
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	release, err := holdwire.ClaimDaemon(terminals, wire.Version)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	s.terminals, s.unclaim = terminals, release
	s.claimed.Store(true)
	return nil
}

// HoldsDaemon reports whether this server holds the daemon claim on the
// store whose terminals directory this is: from New, for a server with
// HoldCommand, until Stop lets go of it. Whatever only a store's daemon may
// do — listening on its control socket, above all — asks this rather than
// daemon.pid, which says which process held the claim last, not which server
// holds it now.
func (s *Server) HoldsDaemon(terminals string) bool {
	return s.claimed.Load() && s.terminals != "" && filepath.Clean(terminals) == filepath.Clean(s.terminals)
}

/* ------------------------------------------------------------ starting one --- */

// startHeld is startTerminal for a daemon: what may run is chosen here, by
// chooseTerminal as for any terminal, and everything after that — Prepare,
// the pseudo-terminal, the CLI — is the holder's. list is the place
// startTerminal took for it.
func (s *Server) startHeld(r *http.Request, kind string, req *termRequest, cwd string, list func(*termSession) bool) (*termSession, error) {
	return s.startHeldAs(r, kind, req, cwd, list, nil)
}

// startHeldAs is startHeld, or with as a stopped session started again in
// its own directory (startStopped): on its conversation from the start,
// its output going on from as.offset, and its recording taken up and added
// to. A start a stop cancelled while its holder was on its way
// (cancelPending) starts no holder, or hangs the new one up as soon as it
// is ready, so that it records its own ending; either is answered 409
// moving.
func (s *Server) startHeldAs(r *http.Request, kind string, req *termRequest, cwd string, list func(*termSession) bool, as *heldAs) (*termSession, error) {
	hreq, a, err := s.prepareHeld(r, kind, req, cwd, as)
	if err != nil {
		return nil, err
	}
	// On its way from here: a sweep finding its record before this has
	// linked to it must not link to it as well. A stopped session taken up
	// again was marked so already (heldChangeClaim), and that mark is
	// heldChangeDone's alone to let go of.
	if as == nil {
		s.pend(hreq.ID, true)
		defer s.unpend(hreq.ID)
	}
	if as != nil {
		if err := s.heldChangeCancelled(hreq.ID, nil); err != nil {
			return nil, err
		}
	}
	h, w, ready, err := s.spawnLinked(hreq)
	if err != nil {
		return nil, err
	}
	if as != nil {
		// On its conversation from the start, as adopt seeds a session
		// from its record: a CLI slow to say so still says it.
		h.mu.Lock()
		h.conv, h.convCwd = as.conversation, as.convCwd
		h.reg = holdwire.Registry{SessionID: as.conversation, Cwd: as.convCwd}
		h.mu.Unlock()
		if err := s.heldChangeCancelled(hreq.ID, h); err != nil {
			return nil, err
		}
	}
	if a != nil {
		// What its record keeps of its arguments, as its holder keeps them,
		// for whether it can be resumed once it stops.
		kept := hreq.Keep
		if kept == nil {
			kept = hreq.Args
		}
		h.args = holdwire.StoredArgs(a.Provider, kept)
	}
	ts := s.heldSession(hreq, cwd, a, ready, w, h)
	s.recordTerminalFrom(ts, as != nil)
	if as != nil {
		heldChangeListing(hreq.ID)
	}
	if !list(ts) {
		// Stop has begun and let go of every held session it found. This
		// one is let go of too, still running, as Stop would have: the next
		// daemon takes it up.
		h.detach()
		if ts.rec != nil {
			ts.rec.close(ts.view())
		}
		return nil, refuse(http.StatusServiceUnavailable,
			"this server is stopping; session "+ts.id+" was started and goes on running, for the next rota daemon to take up")
	}
	if as != nil {
		// A stop that came in after the last look and before the listing
		// (cancelPending refuses once the session is listed): stopped by
		// that person now, as listed, and said as nothing, since it was
		// never said to have started.
		if by, cancelled := s.heldChangeCancelledBy(hreq.ID); cancelled {
			ts.mu.Lock()
			ts.unsaid = true
			ts.mu.Unlock()
			go ts.run()
			ts.kill(by)
			return nil, heldChangeStopped(by)
		}
	}
	if as == nil {
		ts.audit("terminal created", "kind", kind, "account", hreq.Account, "by", who(r).Name, "pid", h.pid)
	}
	s.sessionStarted(ts, who(r).Name, req.why, "")
	go ts.run()
	return ts, nil
}

// prepareHeld is the request a holder is handed: the session's id (as.id,
// or a new one), what it runs, where and at what size, and for an account
// the one chooseTerminal chose and the arguments argsFor gave it, so
// Remote Control and its guard are decided in that one place for the
// account the session lands on. a is nil for a shell. The store is let go
// of before this returns, since a holder opens it next.
func (s *Server) prepareHeld(r *http.Request, kind string, req *termRequest, cwd string, as *heldAs) (hreq *holdwire.Request, a *rota.Account, err error) {
	hreq = &holdwire.Request{ID: runID(), Kind: kind, Args: req.Args, Cwd: cwd, Env: req.Env,
		Name: strings.TrimSpace(req.Label), Scrollback: s.opts.Terminal.Scrollback}
	hreq.Conversation = req.Resume // a new terminal on a conversation is on it from the start
	if as != nil {
		hreq.ID = as.id
		hreq.Conversation, hreq.ConversationCwd, hreq.Offset = as.conversation, as.convCwd, as.offset
	}
	if r.Header.Get(holdwire.CallerHeader) == holdwire.CallerDetach {
		hreq.Caller = holdwire.CallerDetach
	}
	hreq.Cols, hreq.Rows = boundSize(req.Cols, req.Rows)
	st, a, err := s.chooseTerminal(r, kind, req.Account)
	if err != nil {
		return nil, nil, err
	}
	if a != nil {
		var guard []byte
		hreq.Args, hreq.Keep, guard, err = s.argsFor(r, st, a, req, cwd, holdwire.GuardFile(holdwire.Dir(s.terminals, hreq.ID)))
		hreq.Guard = string(guard)
		// The store is let go of before a holder opens it.
		st.Close()
		if err != nil {
			return nil, nil, err
		}
		hreq.Account = a.ID
		// A claude session whose arguments name its conversation is on it
		// from the start too (startTerminal).
		if as == nil && hreq.Conversation == "" && rota.Flavor(a.Provider) == "claude" {
			hreq.Conversation = req.conv
		}
	}
	return hreq, a, nil
}

// spawnLinked starts the holder of hreq and links to it: its far end, its
// welcome and its ready line. A holder that answers with a failure is that
// failure as a terminal this server ran itself would have answered it, and
// one that cannot be linked to is told to stop.
func (s *Server) spawnLinked(hreq *holdwire.Request) (*heldTerm, *holdwire.WelcomeMsg, *holdwire.Ready, error) {
	cmd, ready, err := s.spawnHolder(hreq)
	if err != nil {
		return nil, nil, nil, err
	}
	if !ready.OK {
		return nil, nil, nil, s.heldRefusal(ready, hreq.Account)
	}
	h := &heldTerm{s: s, dir: holdwire.Dir(s.terminals, hreq.ID), pid: ready.PID,
		state: heldLive, lastOut: s.now(), asks: map[uint64]chan *heldScreen{}, left: make(chan struct{})}
	if cmd.Process.Pid == ready.PID {
		h.proc = cmd.Process
	}
	if m, err := holdwire.ReadMeta(h.dir); err == nil && m.HolderPID == ready.PID {
		h.start, h.ticks, h.boot = m.HolderStart, m.HolderStartTicks, m.BootID
	}
	conn, w, err := linkHolder(h.dir, s.linkBeat(), func(w *holdwire.WelcomeMsg) int64 { return w.Oldest })
	if err != nil {
		// Nothing can be served from it, so it is told to stop rather than
		// left holding the account for nobody.
		h.signal(syscall.SIGTERM)
		return nil, nil, nil, fmt.Errorf("linking to the holder of %s: %w", hreq.ID, err)
	}
	h.conn, h.features = conn, w.Features
	return h, w, ready, nil
}

// heldSession is the session for the holder h of hreq, once it has answered
// ready and welcomed its link w: on account a, as chosen, or none for a
// shell. What its credential is comes from a as it was chosen, before its
// holder prepared it, and from how long ready says it lasts (runsOn).
func (s *Server) heldSession(hreq *holdwire.Request, cwd string, a *rota.Account, ready *holdwire.Ready, w *holdwire.WelcomeMsg, h *heldTerm) *termSession {
	var label, provider string
	if a != nil {
		label, provider = a.Label(), a.Provider
	}
	cols, rows := boundSize(w.Cols, w.Rows)
	ts := &termSession{
		s: s, id: hreq.ID, log: s.log.Info,
		kind: hreq.Kind, account: hreq.Account, label: label, provider: provider,
		name: hreq.Name, cwd: cwd, started: s.now(),
		back: h, cols: cols, rows: rows, ring: ring.NewAt(s.opts.Terminal.Scrollback, w.Oldest),
	}
	ts.runsOn(credOf(a), ready.TokenUntil)
	ts.idleAt = ts.started
	h.ts = ts
	return ts
}

// spawnHolder starts one holder, in a session of its own and pointed at this
// server's store, hands it the request on its standard input and reads its
// one line of answer. The holder is reaped whenever it ends.
func (s *Server) spawnHolder(req *holdwire.Request) (*exec.Cmd, *holdwire.Ready, error) {
	cmd := s.opts.HoldCommand()
	if cmd == nil {
		return nil, nil, errors.New("HoldCommand gave no command")
	}
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = termenv.Set(env, "ROTA_HOME", filepath.Dir(s.terminals))
	detachHolder(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	raw, err := rota.Encode(req)
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	go func() {
		_, _ = stdin.Write(append(raw, '\n'))
		_ = stdin.Close()
	}()
	type answer struct {
		r   holdwire.Ready
		err error
	}
	got := make(chan answer, 1)
	go func() {
		var a answer
		a.err = json.NewDecoder(io.LimitReader(stdout, 1<<16)).Decode(&a.r)
		got <- a
	}()
	select {
	case a := <-got:
		go func() { _ = cmd.Wait() }()
		if a.err != nil {
			return nil, nil, fmt.Errorf("the holder of %s gave no answer: %w", req.ID, a.err)
		}
		return cmd, &a.r, nil
	case <-holdDeadline():
		s.giveUpOnHolder(cmd, req.ID)
		return nil, nil, fmt.Errorf("the holder of %s did not answer within %s", req.ID, holdReady)
	}
}

// holdDeadline is what waiting for a holder's answer ends with. A variable so
// that a test can give up on a holder at the moment it chooses.
var holdDeadline = func() <-chan time.Time { return time.After(holdReady) }

// holdKillAfter is how long a holder that has not answered has, once it is told
// to stop, before it is killed if it has not become a session: all a refresh
// under way may take, and a margin for its save. A variable so that a test need
// not wait for it.
var holdKillAfter = func() time.Duration { return store.RefreshTimeout() + stopMargin }

// giveUpOnHolder tells a holder that has not answered in time to stop, and kills
// it only once it has had all the time a refresh under way can take, and only
// if it has not become a session. It may be preparing its account, with the
// provider's answer still to come: a SIGTERM lets that finish, the save and the
// write into the home included, and starts nothing else, where a SIGKILL would
// lose the new token with the one it replaced already spent. The holder is this
// server's child until it is reaped here, so its pid can be nobody else's while
// it is signalled.
//
// One that goes on regardless, having lost the signal as an older holder could
// when it came just as its prepare ended, may become a session, which a sweep
// links to and lists and somebody may be at work in by then. A holder writes
// its record only once its prepare is over and its CLI has started, so one
// with a record has no refresh under way, and it is left to live as any
// session does. One that writes it between the look and the kill is killed
// with a CLI that started a moment before, which nobody had been told of.
func (s *Server) giveUpOnHolder(cmd *exec.Cmd, id string) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	go func() {
		select {
		case <-exited:
		case <-time.After(s.killHolderAfter):
			if m, err := holdwire.ReadMeta(holdwire.Dir(s.terminals, id)); err != nil || m.HolderPID != cmd.Process.Pid {
				_ = cmd.Process.Kill()
			}
		}
	}()
}

// heldRefusal is a holder's failure as the answer a terminal this server ran
// itself would have given: the same status for the same kind of failure,
// and for a busy account the session that holds it.
func (s *Server) heldRefusal(r *holdwire.Ready, account int) error {
	code := http.StatusInternalServerError
	switch r.Kind {
	case holdwire.KindBusy, holdwire.KindReauth:
		code = http.StatusConflict
	case holdwire.KindNoAccount:
		code = http.StatusNotFound
	case holdwire.KindUnsupported:
		code = http.StatusBadGateway
	case holdwire.KindOutside:
		code = http.StatusBadRequest
	default:
		s.log.Error("a holder could not start", "err", r.Error)
		return refuse(code, "internal error")
	}
	msg := r.Error
	if r.Kind == holdwire.KindBusy && account != 0 {
		msg += holdwire.HeldBy(s.terminals, account)
	}
	return refuse(code, msg)
}
