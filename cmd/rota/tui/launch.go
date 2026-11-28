package tui

// ⏎ on an account runs its CLI on this terminal, as `rota run <id>` does,
// and the TUI comes back when it ends (R28). With Options.Attach, and a
// daemon running or over SSH, it opens a held session instead and attaches
// to it, and the TUI comes back when the person leaves it or it ends.

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"

	tea "charm.land/bubbletea/v2"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/wire"
)

// ErrNoDaemon is what an Options.Attach answers, wrapped or not, when no
// daemon runs after all: one that stopped since the header last looked. ⏎
// then runs the CLI here, through Exec, as with no daemon.
var ErrNoDaemon = errors.New("no rota daemon is running")

// launchedMsg ends a launch: the terminal handed over has come back, or
// nothing was handed over. Until it comes the Accounts tab takes no other
// ⏎, so two read together open one session, or run the CLI once.
type launchedMsg struct{}

func launched() tea.Msg { return launchedMsg{} }

// launchDone is what a launch says as it ends: launchedMsg, and then cmds.
func launchDone(cmds ...tea.Cmd) tea.Msg {
	return tea.BatchMsg(append([]tea.Cmd{launched}, cmds...))
}

// launch runs acct's CLI here, or in a held session it attaches to. A dead
// account is not run: only a sign-in helps it.
func (a *accountsTab) launch(acct wire.Account) tea.Cmd {
	switch {
	case acct.Status == rota.StatusReauth:
		return toast(levelWarn, "account %d is dead: l signs it in again", acct.ID)
	case a.e.o.Attach != nil && (a.e.daemon.Running || a.e.o.Remote):
		return a.launchHeld(acct)
	}
	return a.launchHere(acct)
}

// launchHeld opens a held session on acct through Options.Attach and hands
// it the terminal. The session is the daemon's, so leaving it (the chord's
// d) comes back to the TUI with the session still running, and the toast
// says which way it ended. A refusal, such as an account another session
// runs, is said in the daemon's own words, which name that session. A
// daemon gone meanwhile is no daemon: the CLI runs here.
//
// The window is the shell's (env.window): its size when ⏎ was pressed, and
// over SSH every later one while the attach holds the terminal. It is let
// go of once the attach has ended, or never began.
func (a *accountsTab) launchHeld(acct wire.Account) tea.Cmd {
	open, ctx, start, id := a.e.o.Attach, a.e.ctx, a.e.o.Exec, acct.ID
	size, resized, release := a.e.window()
	a.launching, a.opening, a.launchID = true, id, id
	// The daemon may take a while to start the session: say it is under
	// way, since ⏎ is not taken again meanwhile.
	said := toast(levelInfo, "opening a session on account %d…", id)
	return tea.Batch(said, func() tea.Msg {
		x, err, failed := launchOpen(func() (Attached, error) { return open(ctx, id, size, resized) })
		switch {
		case failed != nil:
			release()
			return launchDone(toast(levelErr, "account %d: the attach failed: %v", id, failed))
		case errors.Is(err, ErrNoDaemon) && start != nil:
			release()
			return runHere(start, id)
		case err != nil:
			release()
			return launchDone(toast(levelErr, "%v", err))
		case x == nil:
			release()
			return launchDone(toast(levelErr, "account %d: there was no session to attach to", id))
		}
		return handOffMsg{Cmd: x, Done: func(err error) tea.Msg {
			release()
			return heldEnded(x, err)
		}}
	})
}

// launchWaits is a ⏎ while one is out: not taken, and said once, so a
// person pressing it again knows why nothing happens.
func (a *accountsTab) launchWaits() tea.Cmd {
	if a.waitSaid {
		return nil
	}
	a.waitSaid = true
	if a.opening != 0 {
		return toast(levelInfo, "the session on account %d is still opening; ⏎ waits until it is back", a.opening)
	}
	return toast(levelInfo, "rota run %d is starting; ⏎ waits until it is back", a.launchID)
}

// launchOpen calls open, and says in failed what it panicked with, if it
// did: an Attach that panics ends the launch with a toast, never the TUI.
func launchOpen(open func() (Attached, error)) (x Attached, err error, failed any) {
	defer func() {
		if r := recover(); r != nil {
			x, err, failed = nil, nil, r
		}
	}()
	x, err = open()
	return x, err, nil
}

// heldEnded is what the TUI does once an attach gives the terminal back: it
// reads what is stale, as after a run, and says how the attach ended. Over
// SSH the attach's own last line went to the daemon's stderr, so this toast
// is the only word of it the person reads. err is the hand-off's: an
// attach that failed says so in its Ended, once; one that went well, whose
// terminal then did not come back, is said beside it.
func heldEnded(x Attached, err error) tea.Msg {
	refresh := func() tea.Msg { return refreshMsg{How: RefreshStale} }
	end := x.Ended()
	name := end.Session
	var said tea.Cmd
	switch {
	case end.Err != nil:
		said, err = toast(levelErr, "%v", end.Err), nil
	case end.Detached:
		said = toast(levelInfo, "left session %s; it keeps running", name)
	case end.Code < 0:
		said = toast(levelWarn, "session %s ended with no exit code", name)
	case end.Code > 0:
		said = toast(levelWarn, "session %s ended (exit %d)", name, end.Code)
	default:
		said = toast(levelInfo, "session %s ended (exit 0)", name)
	}
	if err != nil {
		return launchDone(refresh, said, toast(levelErr, "session %s: %v", name, err))
	}
	return launchDone(refresh, said)
}

// launchHere hands the terminal to `rota run <id>`, made by Options.Exec,
// which is nil where this process's terminal is not the person's. It is a
// foreground run at this machine's own terminal, natural by default: rota
// adds no argument, setting or guard of its own to it. The command is made
// in the command launch returns, not in Update. Where there is no Exec the
// toast says so, whole within 80 columns, the toasts' room there.
func (a *accountsTab) launchHere(acct wire.Account) tea.Cmd {
	start := a.e.o.Exec
	if start == nil {
		return toast(levelWarn, "no terminal here to hand over; Sessions (a later beta) attaches over SSH")
	}
	id := acct.ID
	a.launching, a.launchID = true, id
	return func() tea.Msg { return runHere(start, id) }
}

// runHere makes `rota run <id>` with start and hands it the terminal.
func runHere(start func(args ...string) *exec.Cmd, id int) tea.Msg {
	c := start("run", strconv.Itoa(id))
	if c == nil {
		return launchDone(toast(levelErr, "rota run %d could not be started", id))
	}
	// execTail keeps what the CLI says last on stderr, which the alternate
	// screen hides once it comes back, and waits 2 s at most for a process
	// the CLI leaves holding that stderr.
	t := execTail(c)
	return handOffMsg{Cmd: t, Done: func(err error) tea.Msg { return launchEnded(id, t, err) }}
}

// launchEnded is what the TUI does once `rota run <id>` gives the terminal
// back: it reads what is stale, since the run may have rotated, refreshed or
// spent an account, and says why a run that failed did, in the last line it
// wrote to stderr. The toast is cleaned where it is drawn.
func launchEnded(id int, t *tailed, err error) tea.Msg {
	refresh := func() tea.Msg { return refreshMsg{How: RefreshStale} }
	if err == nil {
		return launchDone(refresh)
	}
	// Not an exit: it never started, or the terminal did not come back.
	text := fmt.Sprintf("rota run %d: %v", id, err)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			text = fmt.Sprintf("rota run %d exited %d", id, code)
		} else {
			text = fmt.Sprintf("rota run %d ended (%v)", id, exit)
		}
		if last := t.Last(); last != "" {
			text += ": " + last
		}
	}
	return launchDone(refresh, toast(levelErr, "%s", text))
}

// launchHolder is an input shared by the TUI and an attach, as the SSH
// server's pump is (sshd.TUISession.In): Hold ends a Read waiting on it and
// refuses Reads until Resume, so the attach has every key meanwhile.
type launchHolder interface {
	Hold()
	Resume()
}

// heldInput is an attach c handed the terminal whose input in is shared
// with the TUI: in is held now, which the shell does in Update, right
// before it returns the tea.Exec, while Bubble Tea's Read may still be
// waiting on in; and it is resumed at the end of c's own Run, once the
// attach has stopped receiving. Not at Run's start, which would hand the
// attach's keys back to Bubble Tea, nor in the hand-off's Done, which comes
// after Bubble Tea has begun reading again and would leave its first Read
// ended, and the TUI deaf. An in that cannot be held is left as it is, and
// c with it.
func heldInput(in io.Reader, c tea.ExecCommand) tea.ExecCommand {
	h, ok := in.(launchHolder)
	if !ok {
		return c
	}
	h.Hold()
	return &launchResumed{ExecCommand: c, resume: h.Resume}
}

// launchResumed is an attach that resumes its shared input as its Run
// returns, a panic included.
type launchResumed struct {
	tea.ExecCommand
	resume func()
}

func (r *launchResumed) Run() error {
	defer r.resume()
	return r.ExecCommand.Run()
}
