package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/professor93/rota/cmd/rota/attach"
	rotaclient "github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/internal/signals"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/pty"
)

// rota run --attach <session>: this terminal on a session the store's
// daemon holds, by its name, label, folder or id, as rota send finds one.
// What the session shows is drawn here, what is typed goes to it, and
// Ctrl-\ then d leaves it running; the rest of the chord is package
// attach's. Nothing is started: a session held by --detach, the web page or
// SSH is joined as it is, at its own size, and a window of another size is
// shown a crop until z fits it.

// The refusals --attach answers with before it looks for a daemon, each a
// usage error.
const (
	attachWithAccount  = "--attach takes a session, not an account: rota run --attach <session>"
	attachWithArgs     = "--attach takes no prompt or CLI arguments"
	attachWithOthers   = "--attach joins a session that is running; it takes no --detach, --share, --label or --remote-control"
	attachNoSession    = "--attach takes the session to show here: rota run --attach <session>"
	attachTwice        = "--attach takes one session; it was given more than once"
	attachOffATerminal = `--attach needs a terminal; rota send <session> "text" types into one from a script`
)

// errAttachSignalled is what a lost attach says when a signal to this rota
// ended it, rather than the context's own words.
var errAttachSignalled = errors.New("rota was signalled to stop")

// attachRun is attach.Run, and a variable only so that a test can panic in
// its place, which nothing outside can make the attach do.
var attachRun = attach.Run

// attachTo is `rota run --attach <session>`. It takes no account, no
// prompt or arguments, and none of the flags that start a terminal; it
// needs this terminal, standard input and output alike, and a daemon that
// lists the session live, and it is refused the held session it runs
// inside, which n and p then pass over too. The attach then runs until the person leaves,
// the session ends, or it is lost; SIGTERM, SIGHUP or an interrupt sent to
// this rota ends it as lost. The terminal is given back as it was, a panic
// included, and the one line saying why it ended goes to stderr, as text
// whether or not --json was given. The exit code is the attach's: 0 for a
// leave, the CLI's own for an end, and 1 otherwise.
func (c *cli) attachTo(id int, rest []string, ask shareAsk, remote remoteAsk) error {
	// --json before -- is rota's, as for --detach: it makes the refusals
	// JSON.
	if i := slices.Index(rest, "--json"); i >= 0 && !slices.Contains(rest[:i], "--") {
		c.json = true
		rest = slices.Delete(slices.Clone(rest), i, i+1)
	}
	switch {
	case id != 0:
		return usageErr("%s", attachWithAccount)
	case len(rest) > 0:
		return usageErr("%s", attachWithArgs)
	case ask.detach || ask.on || ask.label != "" || remote.on:
		return usageErr("%s", attachWithOthers)
	}
	if !pty.Supported {
		return holdwire.ErrPlatform
	}
	in, inOK := c.in.(*os.File)
	out, outOK := c.out.(*os.File)
	if !inOK || !outOK || !isTerminal(in) || !isTerminal(out) {
		return usageErr("%s", attachOffATerminal)
	}

	home, terminals, err := daemonStore()
	if err != nil {
		return err
	}
	cl, err := rotaclient.Dial(terminals)
	if errors.Is(err, rotaclient.ErrNoDaemon) {
		return c.sendFailed("no rota daemon is running for %s, so there is no session to attach to; rota run <id> --detach starts one", oneLine(home))
	}
	if err != nil {
		return c.sendFailed("%v", err)
	}
	s, err := cl.Resolve(ask.attach)
	if err != nil {
		return c.sendFailed("%v", err)
	}
	name := s.Name
	if name == "" {
		name = s.ID
	}
	if s.State != "live" {
		return c.sendFailed("session %s has ended; rota list --sessions shows it", heldCell(name))
	}
	// Shown inside itself, a session would be shown its own output, which
	// it prints again, without end. A process that cannot be placed is let
	// through: this is a guard against a mistake, not a rule.
	inside, err := heldSessionOf(os.Getpid(), terminals)
	if err != nil {
		inside = ""
	}
	if inside == s.ID {
		return c.sendFailed("you are inside %s; attaching to it would feed it its own output", heldCell(name))
	}

	signals.During(interrupts(), func(ctx context.Context) {
		err = c.attachUnder(ctx, in, out, cl, s.ID, terminals, inside)
	})
	return err
}

// attachUnder is attachTo's attach itself, once the session is found, under
// the context its signals cancel.
func (c *cli) attachUnder(ctx context.Context, in, out *os.File, cl *rotaclient.Client, id, terminals, inside string) error {
	t, restore, err := attach.Local(in, out)
	if err != nil {
		return err
	}
	defer restore()
	defer attachRescue(t, out, restore)
	res := attachRun(ctx, t, cl, id, attach.Options{
		Key:    attach.DaemonKey(terminals),
		Teach:  attach.TaughtFile(terminals),
		Redial: func() (*rotaclient.Client, error) { return rotaclient.Dial(terminals) },
		Inside: inside,
	})
	// At once: a key typed before the terminal is handed back is dropped.
	restore()
	if res.Why == attach.Lost && ctx.Err() != nil {
		res.Err = errAttachSignalled
	}
	// The attach left the cursor on the window's last row, under the
	// session's own last line: the line goes below it.
	fmt.Fprint(out, "\r\n")
	fmt.Fprintln(c.err, res.Line(attach.Options{}))
	if code := res.ExitCode(); code != 0 {
		return exitCode(code)
	}
	return nil
}

// attachRescue, deferred while the attach has this terminal, gives it back
// from a panic before the panic goes on: every mode the session set off,
// the pen and the scroll region reset and the cursor below the window's
// last row, then the terminal's own settings. A panic on the attach's
// other goroutines never gets here; package attach ends the attach on it
// instead, and the usual way back runs.
func attachRescue(t attach.Terminal, out io.Writer, restore func()) {
	p := recover()
	if p == nil {
		return
	}
	_, rows := t.Size()
	_, _ = out.Write(append(attach.PutBack(rows), "\r\n"...))
	restore()
	panic(p)
}
