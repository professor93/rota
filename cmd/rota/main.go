// Command rota runs several AI coding CLIs across several accounts.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/professor93/rota/api"
	"github.com/professor93/rota/cmd/rota/sshd"
	"github.com/professor93/rota/internal/askmodel"
	"github.com/professor93/rota/internal/claudecode"
	"github.com/professor93/rota/internal/logins"
	"github.com/professor93/rota/internal/owner"
	"github.com/professor93/rota/internal/pty"
	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/message"
	"github.com/professor93/rota/rotation"
	"github.com/professor93/rota/sessions"
	"github.com/professor93/rota/store"
	"github.com/professor93/rota/wire"
)

const usage = `rota — run several AI coding CLIs across several accounts

Usage:
  rota "<prompt>"               ask, with no verb at all — the usual thing
  rota <id> "<prompt>"          ask that account instead

  rota login [provider]         start a new account: prints a URL and, on a
                                terminal, waits for the code from it
  rota login --long             ...ask instead for a token that lasts a year
  rota login --key [--label name]   an account on a Claude Console API key,
                                read hidden from the terminal or one line of
                                stdin; it starts out of the rotation
  rota login <account-id> --token   a token from ` + "`claude setup-token`" + `,
                                read the same way, as that account's long one
  rota login <login-id> [code]  finish a login later, or one begun off a
                                terminal or with --json (no code for device flows)
  rota login <account-id>       sign that account in again: a login only its
                                approval finishes, or its own CLI's if that
                                keeps its credentials
  rota login ... --web [addr]   take the code, key or token from a one-time
                                page on addr instead of the terminal
  rota list [provider] [-r]     accounts with usage (-r forces a quota refresh)
  rota list --sessions          ...and what the CLIs are running or could resume
  rota run [id] <prompt>        ask an account and print the answer
  rota run [id]                 open that account's CLI instead
  rota run [id] -- <args...>    hand the CLI these arguments untouched
  rota run [id] <prompt> --input   keep the run open for more messages
  rota run [id] --share         open the CLI here, and let a rota server on
                                this machine show it on its terminal page
  rota run [id] --remote-control[=name]   open Claude Code with its own
                                Remote Control on, as this account
  rota run [id] --detach        hand the CLI to a session the daemon holds,
                                which runs on with no terminal open
  rota run --attach <session>   look at and type into a held session here
  rota send <run-or-session> "..."   send into a --input run, or type into
                                a held session
  rota set <id> [flags]         where an account sits and what it reads:
                                --order, --threshold, --cwd, --config,
                                --sessions, --remote-control, --long forget,
                                --clear
  rota remove <id>...           forget accounts and their staged credentials
  rota serve [addr] --token=T   serve the HTTP API and its playground
  rota serve --config FILE      ...configured by one file instead of flags
  rota serve --print-config     what it would serve with, and where each value
                                came from; prints nothing secret
  rota serve passwd|token|invite   a person, a token or a watcher's link for
                                that file; rota serve -h describes the three
  rota serve start|stop|status  this store's daemon, which keeps sessions
                                running with no terminal open; see serve -h
  rota serve install|uninstall  run that daemon under systemd or launchd
  rota version                  which rota this is

The id is optional: leave it out and rota takes the first account in the
rotation that is still under its threshold — order 1, then 2, and so on.
Order 0 keeps an account out of that queue without removing it; it can still
be run by naming its id.

serve takes a bare port as 0.0.0.0:port, or a full host:port; it listens on
127.0.0.1:8787 by default. The token may come from ROTA_TOKEN instead of the
command line, which keeps it out of the process table. Everything else about
a server — TLS, which groups of routes it answers, who may sign in and what
they may do — lives in $ROTA_HOME/server.toml, which nothing writes but you.
The terminal page is one of those groups, and is off until that file says so.

A first word that is not a command is taken as a prompt, but only when it
could not be a mistyped one: it has to contain a space, or follow -p. So
"rota lst" stays an error rather than becoming a question you pay for.

Add --json to any command for machine-readable output. After a bare -- it
belongs to the vendor CLI instead, along with everything else.
Default provider is claude. Accounts live in $ROTA_HOME or ~/.rota (0600).
A claude account runs on a login of its own, kept in Claude Code's own
credential store inside the account's home, where Claude Code refreshes it:
rota reads back what Claude Code rotated, and writes or refreshes the login
only while nothing runs in that home. An account given a directory with
--config runs on a token there, as before, without Remote Control, and rota
reads, writes and removes no login in it. Your own login — ~/.claude or your
CLAUDE_CONFIG_DIR, and its keychain item — is never read or written.`

const shortUsage = "rota " + wire.Version + ` — several AI coding CLIs, several accounts, one rotation

Usage:
  rota "<prompt>"          ask; the rotation picks the account
  rota <id> "<prompt>"     ask that account
  rota login [provider]    add an account, or finish signing one in
  rota list                accounts, usage, health
  rota run [id] [flags]    ask with flags — or open the CLI itself
  rota send <run-or-session> "..."
                           send into a --input run, or type into a held session
  rota set <id> [flags]    order, threshold, cwd, config, sessions, long token
  rota remove <id>...      forget accounts
  rota serve [addr]        the HTTP API and its playground

` + "`rota --help`" + ` for the full story; ` + "`rota <command> -h`" + ` for its flags.`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// identify guards the one package variable this command sets.
var identify sync.Once

type cli struct {
	json     bool
	out, err io.Writer
	// in is where a run that stays open reads its further messages. It is
	// taken once, at the start, so the goroutine reading it and a caller
	// replacing it cannot be doing both at the same moment.
	in io.Reader
	// cols is the width a listing fits, when it is known without asking;
	// 0 asks out whether it is a terminal and how wide (see termWidth).
	cols int
	// web is `rota login --web`: what finishes the login comes from a
	// one-time page rather than the terminal (see login_web.go).
	web *webAsk
}

// width is how wide a terminal the listing is drawn on, or 0 for none.
func (c *cli) width() int {
	if c.cols != 0 {
		return c.cols
	}
	return termWidth(c.out)
}

// usageError exits with status 2; exitCode carries a vendor CLI's own status.
type (
	usageError string
	exitCode   int
)

func (e usageError) Error() string { return string(e) }
func (e exitCode) Error() string   { return "exit " + strconv.Itoa(int(e)) }

func usageErr(format string, a ...any) error { return usageError(fmt.Sprintf(format, a...)) }

// run is the whole program: 0 on success, 1 on failure, 2 on misuse.
func run(argv []string, stdout, stderr io.Writer) int {
	// This program, not the SDK, is what providers see. Set once: `rota send`
	// runs while the run it sends into is still going, and two commands in one
	// process must not both be writing a package variable.
	identify.Do(func() { rota.UserAgent = "rota/" + wire.Version })
	c := &cli{out: stdout, err: stderr, in: stdin}
	for len(argv) > 0 && argv[0] == "--json" {
		c.json, argv = true, argv[1:]
	}
	if len(argv) == 0 {
		// On a terminal, the TUI; anywhere else, and for --json, the short
		// usage exactly as before.
		if !c.json && tuiTerminal(c.in, stdout) {
			return c.report(c.openTUI())
		}
		fmt.Fprintln(stdout, shortUsage)
		return 0
	}
	cmd, args := argv[0], argv[1:]
	if cmd != "run" { // run forwards everything after the id verbatim
		args = c.stripJSON(args)
	}
	var err error
	switch cmd {
	case "list", "ls":
		err = c.list(args)
	case "run":
		err = c.run(args)
	case "send":
		err = c.send(args)
	case "set":
		err = c.set(args)
	case "remove", "rm":
		err = c.remove(args)
	case "serve":
		err = c.serve(args)
	case "login":
		err = c.login(args)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, usage)
	case "version", "--version":
		fmt.Fprintln(stdout, "rota "+wire.Version)
	default:
		// The thing people do most often needs no verb. A first word that is
		// not a command may still be a question, and the whole argv is it.
		//
		// This lives in the default arm rather than in front of the switch so
		// there is no second list of command names to keep in step: whatever
		// the switch answers to is a command, and nothing else is.
		switch {
		case looksLikePrompt(argv):
			err = c.run(argv)
		case keyInArgs(cmd) != nil:
			err = keyInArgs(cmd)
		default:
			err = usageErr("unknown command %q", cmd)
		}
	}
	return c.report(err)
}

func (c *cli) report(err error) int {
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	if err == nil {
		return 0
	}
	status := 1
	var ue usageError
	if errors.As(err, &ue) {
		status = 2
	}
	if c.json {
		_ = c.emit(map[string]string{"error": unsecret(err.Error())})
	} else {
		// Through say, as every warning is: the error may carry a
		// provider's reply or an account's label. JSON carries it as it is.
		say(c.err, 0, "error: "+unsecret(err.Error())+"\n")
		if hint := remediation(err); hint != "" {
			fmt.Fprintln(c.err, "try:", hint)
		}
		if status == 2 {
			fmt.Fprintln(c.err, "see `rota help` for usage")
		}
	}
	return status
}

// remediation is this command's own advice for a condition the SDK stated.
// lib says what is wrong in its own vocabulary — it does not know this
// program's name or verbs — and the one place every error passes through is
// where the `rota ...` sentence belongs. JSON output never carries it: a
// machine wants the condition, not terminal prose.
func remediation(err error) string {
	switch {
	case errors.Is(err, rota.ErrReauth):
		return "`rota login <id>` to sign it in again, or `rota run <id> -i` to use the CLI's own session (ids: `rota list`)"
	case errors.Is(err, rotation.ErrNone):
		return "`rota set <id> --order 1` to give an account a place in the rotation"
	case errors.Is(err, rota.ErrUnsupported):
		return "`rota run <id> -- <flags>` to hand the CLI its own arguments untouched"
	}
	return ""
}

func (c *cli) stripJSON(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--json" {
			c.json = true
		} else {
			out = append(out, a)
		}
	}
	return out
}

// emit writes one JSON document, indented, with a trailing newline.
// encoding/json/v2 does not escape HTML, so an authorize URL stays readable
// instead of arriving as a run of \u0026.
func (c *cli) emit(v any) error {
	raw, err := rota.EncodeIndent(v)
	if err != nil {
		return err
	}
	_, err = c.out.Write(append(raw, '\n'))
	return err
}

// takeProvider pulls a provider name (bare, --provider X, --provider=X) out
// of arguments that belong to rota and are never forwarded. Anything else
// starting with "-" is returned for the caller to accept or reject.
func takeProvider(args []string) (name string, rest []string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--provider" && i+1 < len(args):
			name, i = args[i+1], i+1
		case strings.HasPrefix(a, "--provider="):
			name = strings.TrimPrefix(a, "--provider=")
		case slices.Contains(rota.Providers(), a):
			name = a
		default:
			rest = append(rest, a)
		}
	}
	return name, rest
}

// splitFlags separates positional arguments from the allowed flags; any
// other "-" argument is a usage error rather than something to ignore.
func splitFlags(rest []string, allowed ...string) (args []string, flags map[string]bool, err error) {
	flags = map[string]bool{}
	for _, a := range rest {
		switch {
		case !strings.HasPrefix(a, "-"):
			args = append(args, a)
		case slices.Contains(allowed, a):
			flags[a] = true
		default:
			if err := keyInArgs(a); err != nil {
				return nil, nil, err
			}
			return nil, nil, usageErr("unknown flag %q", a)
		}
	}
	return args, flags, nil
}

func parseID(s string) (int, error) {
	id, err := strconv.Atoi(s)
	if err != nil || id < 1 {
		if kerr := keyInArgs(s); kerr != nil {
			return 0, kerr
		}
		return 0, usageErr("%q is not an account id; see `rota list`", s)
	}
	return id, nil
}

// looksLikeLoginID reports whether s has the shape of a login id — six hex
// characters — so a mistyped provider name gets a better message than "no
// pending login".
func looksLikeLoginID(s string) bool {
	return len(s) == 6 && strings.Trim(s, "0123456789abcdef") == ""
}

// login is every way an account is signed in, because from outside they are
// one thing:
//
//	rota login                   start a new account on the default provider
//	rota login codex             start one there instead
//	rota login --long            ask for a year-long token for an account already here
//	rota login 4f2a1b [code]     finish the login with that id
//	rota login 2                 sign account 2 in again, approved as account 2
//	rota login 6 [options]       hand delegated account 6 to its own CLI's login
//
// This used to be two commands, auth and login, divided by something that is
// rota's business rather than the person's: whether rota holds the account's
// credential or the vendor CLI keeps its own. rota already knows which, so
// it decides, and nobody has to remember which verb a provider wants.
func (c *cli) login(args []string) error {
	// A pasted credential's flags come out before anything else reads the
	// arguments: --label's value could be a provider's name. See paste.go.
	args, paste, err := takePasted(args)
	if err != nil {
		return err
	}
	// --web next, so that its address is never read as anything else; the
	// word after it is the address only when it reads as one (takeWeb).
	if args, c.web, err = takeWeb(args); err != nil {
		return err
	}
	if c.web != nil && c.json {
		return usageError(webUsage)
	}
	// A provider name is taken out first because it can also be written
	// --provider=x, and because naming one always means "start a new one".
	name, rest := takeProvider(args)
	if wire.Hidden(name) {
		return usageErr("%s is not offered for login yet; providers: %s", name, strings.Join(wire.LoginProviders(), ", "))
	}
	// --long is taken out first because it decides which login is started,
	// not which account is named: `rota login --long` with nothing else is
	// still a beginning, and would otherwise read as a login id.
	rest, long := takeLong(rest)
	switch {
	case paste.key:
		return c.loginKey(name, long, rest, paste.label)
	case paste.labelled:
		return usageErr("--label names an account an API key makes: rota login --key --label <name>")
	case paste.token:
		return c.loginToken(name, long, rest)
	}
	if name != "" || long || len(rest) == 0 {
		if rest, _, err := splitFlags(rest); err != nil {
			return err
		} else if len(rest) > 0 {
			return usageError(loginUsage)
		}
		if c.web != nil {
			if err := c.readyWeb(); err != nil {
				return err
			}
		}
		s, err := c.openStore()
		if err != nil {
			return err
		}
		defer s.Close()
		return c.begin(s, name, long)
	}

	// Otherwise the first argument names something that already exists. An
	// account id wins over a login id when both could read it — six random
	// hex characters are all digits often enough to matter — because an
	// account is a thing someone can see in `rota list`.
	//
	// None of them is ever a key: `rota login sk-ant-…` is --key forgotten,
	// and is refused before anything could repeat what was typed.
	if err := keyInArgs(rest[0]); err != nil {
		return err
	}
	id, numeric := 0, false
	if n, err := strconv.Atoi(rest[0]); err == nil && n >= 1 {
		id, numeric = n, true
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	if a := s.Find(id); numeric && a != nil {
		// --web needs a login rota begins: an account whose own CLI signs
		// it in has none, and is refused before anything is asked. Its
		// address is settled as the login begins (beginFor), after the
		// question a sealed keychain item asks and before anything is
		// parked; where signIn refuses anyway, words after the id or an
		// account on a key, nothing is asked.
		_, delegated := rota.LoginPlanFor(a, s.Home(a))
		if c.web != nil && delegated {
			s.Close()
			return usageErr("account %d signs in through its own CLI, which takes nothing from a page; `rota login %d` runs that CLI's login", id, id)
		}
		// The delegated flow runs a vendor CLI a person will sit in front
		// of, and takes the lock again afterwards, so signIn owns its own
		// store, whichever kind of account this turns out to be.
		s.Close()
		return c.signIn(id, rest[1:])
	}
	defer s.Close()
	if looksLikeLoginID(rest[0]) {
		if rest, _, err := splitFlags(rest[1:]); err != nil {
			return err
		} else if len(rest) > 1 {
			return usageError(loginUsage)
		}
		if c.web != nil {
			// The page brings the code, so none is written here.
			if len(rest) > 1 {
				return usageError(webUsage)
			}
			l, err := s.PendingLogin(rest[0])
			if err != nil {
				return err
			}
			if l == nil {
				return rota.WrapNoLogin(rest[0])
			}
			// Account 0: which account a parked login was begun for is the
			// store's own record, which it does not export, and the SDK
			// gains nothing here. The store still holds the login to that
			// account; only the page's "approve as" and the line that
			// begins it again name no account.
			return c.webWait(s, l, 0)
		}
		return c.finish(s, rest[0], strings.Join(rest[1:], ""))
	}
	if numeric {
		return fmt.Errorf("%w; see `rota list`", rota.WrapNoAccount(id))
	}
	return fmt.Errorf("%q is not a known provider, account id or login id; providers: %s",
		rest[0], strings.Join(wire.LoginProviders(), ", "))
}

const loginUsage = `usage: rota login [provider]             start a new account there
       rota login --long                 a year-long token for an account already here
       rota login --key [--label name]   an account on a Claude Console API key, read from stdin
       rota login <account-id> --token   a token from ` + "`claude setup-token`" + `, as its long-lived one
       rota login <login-id> [code]      finish a login later, or one begun off a terminal or with --json
       rota login <account-id> [--yes]   sign it in again; only that account's approval finishes it
       rota login <account-id> [options] one whose CLI keeps its own credentials, through that CLI
       rota login ... --web [addr]       the code, key or token from a one-time page on addr instead

At a terminal, a login started here waits for the code from the page.
After --web, an address is an IP address, localhost or :port, so --web 12 is account 12.

`

// takeYes pulls --yes out of what follows an account id: the person's word, given
// ahead, that the sign-in may go in over a sealed keychain item (beginFor).
func takeYes(args []string) (rest []string, yes bool) {
	for _, a := range args {
		if a == "--yes" {
			yes = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, yes
}

// takeLong pulls --long out of the arguments, wherever it was written.
func takeLong(args []string) (rest []string, long bool) {
	for _, a := range args {
		if a == "--long" || a == "-long" {
			long = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, long
}

func (c *cli) begin(s *store.Store, provider string, long bool) error {
	beginning := s.BeginLogin
	if long {
		beginning = s.BeginLongLogin
	}
	l, err := beginning(context.Background(), provider)
	if err != nil {
		return err
	}
	if c.json {
		return c.emit(logins.ReplyOf(l, 0))
	}
	if long {
		// Which account is approved is the whole of this flow: the token is
		// attached to the account that approved it and to no other, and a
		// login that is not here yet is refused rather than created.
		fmt.Fprintf(c.out, "Open this and approve as the %s account the token is for — it must already be in `rota list`:\n\n  %s\n\n", l.Provider, l.URL)
		fmt.Fprintf(c.out, "Then: rota login %s <code>\n"+
			"  — stores a token that lasts a year, so a window or a daemon outlives the 8-hour one.\n", l.ID)
		return c.afterBegin(s, l, 0)
	}
	fmt.Fprintf(c.out, "Open this and approve access as your %s account:\n\n  %s\n\n", l.Provider, l.URL)
	c.thenFinish(l)
	if l.Delegated {
		fmt.Fprintf(c.out, "Or, without a key: rota login %s\n"+
			"  — registers the account and prints one command that signs %s in itself,\n"+
			"    keeping its own credentials in a directory rota reserves for it.\n", l.ID, l.Provider)
	}
	return c.afterBegin(s, l, 0)
}

// beginFor starts a login that only this account's approval can finish. Which
// account that is goes on the screen, because the browser it is opened in may
// well be signed in as another.
//
// On macOS a home whose keychain item Claude Code has sealed part of its store
// out of loses what is sealed there once rota's login goes in, so before
// anything begins the store is asked to refuse such a sign-in (AskSealed), and
// the person is told the cost and asked, no being the answer that changes
// nothing. Off a terminal, or with --json, nobody can be asked: the refusal
// stands, saying how to go ahead. yes is that word given ahead (--yes). The
// store is let go while the question waits, since every other rota needs it
// meanwhile, and opened again for the sign-in after a yes.
//
// With --web and no address yet, where the page listens is asked after that
// question, so that a no costs nothing more, and before the login begins, so
// that nothing is parked while a person reads the menu (readyWeb): the store
// is asked first only whether it would refuse (claudecode.OnlyAsk), and let go
// while the menu waits.
func (c *cli) beginFor(s *store.Store, a *rota.Account, yes bool) error {
	id := a.ID
	word := claudecode.AskSealed
	if yes {
		word = claudecode.LetSealedGo
	}
	var l *rota.Login
	for {
		ctx := word(context.Background())
		menu := c.web != nil && !c.web.ready
		if menu {
			ctx = claudecode.OnlyAsk(ctx)
		}
		var err error
		l, err = s.BeginLoginFor(ctx, id)
		sealed := (*claudecode.SealedError)(nil)
		switch {
		case errors.As(err, &sealed):
			if c.json || !loginTerminal(c.in) || !loginTerminal(c.err) {
				return fmt.Errorf("%w; at a terminal `rota login %d` asks first, and `rota login %d --yes` goes ahead without asking",
					err, id, id)
			}
			_ = s.Release()
			if !c.confirm(fmt.Sprintf("%s.\nSign account %d in with rota, and let them go? [y/N] ", sealed, id)) {
				fmt.Fprintln(c.err, "rota: nothing was signed in, and nothing was changed")
				return exitCode(1)
			}
			word = claudecode.LetSealedGo
		case menu && errors.Is(err, claudecode.ErrNotBegun):
			_ = s.Release()
			if err := c.readyWeb(); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if l != nil {
			break
		}
		if s, err = c.openStore(); err != nil {
			return err
		}
		defer s.Close() // at most twice: once after the question, once after the menu
		if a = s.Find(id); a == nil {
			return fmt.Errorf("%w; see `rota list`", rota.WrapNoAccount(id))
		}
	}
	if c.json {
		return c.emit(logins.ReplyOf(l, a.ID))
	}
	who := oneLine(a.Email)
	if who == "" {
		who = labelOf(a)
	}
	fmt.Fprintf(c.out, "Open this and approve access as %s, which is %s account %d; no other account's approval will finish it:\n\n  %s\n\n",
		who, oneLine(a.Provider), a.ID, l.URL)
	c.thenFinish(l)
	return c.afterBegin(s, l, a.ID)
}

// thenFinish says how a login of this kind is finished.
func (c *cli) thenFinish(l *rota.Login) {
	switch l.Kind {
	case "device":
		fmt.Fprintf(c.out, "Then, once approved: rota login %s\n", l.ID)
	case "apikey":
		fmt.Fprintf(c.out, "Then: rota login %s <key>\n", l.ID)
	case "delegated":
		fmt.Fprintf(c.out, "Then: rota login %s\n  — registers the account; its CLI signs itself in afterwards.\n", l.ID)
	default:
		fmt.Fprintf(c.out, "Then: rota login %s <code>\n", l.ID)
	}
}

func (c *cli) finish(s *store.Store, id, code string) error {
	waiting, err := c.finishOnce(context.Background(), s, id, code)
	if err != nil || !waiting {
		return err
	}
	if c.json {
		return c.emit(map[string]any{"id": id, "status": "pending"})
	}
	fmt.Fprintln(c.out, "Not approved yet. Approve in the browser, then run this again.")
	return nil
}

// finishOnce asks once whether the login with this id is finished, and says
// what became of the account when it is. waiting reports that the provider
// has not been approved yet, and nothing is printed for that: what to do
// next depends on who asked, a person running the command again or a wait
// asking again by itself.
//
// ctx bounds the provider's answer: a wait at the terminal passes one that
// never ends, the one-time page one that ends with the page.
func (c *cli) finishOnce(ctx context.Context, s *store.Store, id, code string) (waiting bool, err error) {
	// What kind of login this is was settled when it began; the person
	// finishing it says nothing but the code, so the answer they get has to
	// be looked up rather than asked for.
	pending, err := s.PendingLogin(id)
	if err != nil {
		return false, err
	}
	long := pending != nil && pending.Long
	a, added, err := s.FinishLogin(ctx, id, code)
	if errors.Is(err, rota.ErrAuthPending) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, c.finished(s, a, added, long)
}

// finished says what a finished login did to its account.
func (c *cli) finished(s *store.Store, a *rota.Account, added, long bool) error {
	if long {
		if c.json {
			return c.emit(map[string]any{"id": a.ID, "provider": a.Provider, "email": a.Email,
				"uuid": a.UUID, "status": "long", "long_until": a.LongUntil().UTC().Format(time.RFC3339)})
		}
		fmt.Fprintf(c.out, "long-lived token stored for #%d %s, good until %s; a run without the account's home, or on a dead login, uses it from now on.\n",
			a.ID, nameOf(a), a.LongUntil().Format(time.DateOnly))
		return nil
	}
	status, verb := "refreshed", "Refreshed"
	if added {
		status, verb = "added", "Added"
	}
	login := wire.LoginCommand(a, s.Home(a))
	if c.json {
		doc := map[string]any{"id": a.ID, "provider": a.Provider, "email": a.Email, "uuid": a.UUID, "status": status}
		if a.Delegated {
			doc["delegated"] = true
			doc["loginCommand"] = login
		}
		return c.emit(doc)
	}
	fmt.Fprintf(c.out, "%s %s account %d (%s).\n", verb, a.Provider, a.ID, labelOf(a))
	if !added && rota.SharedHome(a.Provider) && s.InUse(a) {
		// The new login is not written under a running Claude Code, which
		// owns the one in the home until it stops.
		fmt.Fprintln(c.out, "Its running sessions keep their present login until they end; /login inside one switches it at once.")
	}
	if login != "" {
		fmt.Fprintf(c.out, "\nrota holds no credential for it. Sign it in once:\n\n  rota login %d\n", a.ID)
	}
	return nil
}

func (c *cli) list(args []string) error {
	filter, rest := takeProvider(args)
	rest, flags, err := splitFlags(rest, "-r", "--refresh", "-s", "--short", "--sessions", "--all")
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return usageErr("usage: list [provider] [-r] [--short] [--sessions [--all]]")
	}
	// --sessions asks what the CLIs are doing: which are running, and which
	// conversations could be picked up again. It is off by default because
	// it reads directories another program owns, and nobody wants that on
	// every list.
	withSessions := flags["--sessions"]
	recent := 5
	if flags["--all"] {
		// --all lifts the per-account limit on a listing that is not being
		// asked for otherwise. Accepting it silently would look like it did
		// something.
		if !withSessions {
			return usageErr("--all belongs with --sessions: it is how many conversations to list")
		}
		recent = 0
	}
	force := flags["-r"] || flags["--refresh"]
	// --short is the listing that costs nothing: what is already known, in
	// rotation order, and no provider asked anything unless a home needs
	// rescuing, which no choice of output may put off.
	short := flags["-s"] || flags["--short"]
	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()

	var shown []*rota.Account
	for _, a := range s.Accounts {
		if filter == "" || a.Provider == filter {
			shown = append(shown, a)
		}
	}
	// Rotation order is the listing's order: the queue reads top to bottom
	// in the sequence rota will actually spend it, and whatever was left
	// out of the queue comes after.
	rotation.Sort(shown)
	if len(shown) == 0 {
		if c.json {
			return c.emit(map[string]any{"accounts": []wire.Account{}})
		}
		if filter != "" {
			fmt.Fprintf(c.out, "No %[1]s accounts. Run `rota login %[1]s`.\n", oneLine(filter))
		} else {
			fmt.Fprintf(c.out, "No accounts yet. Run `rota login [provider]`.\nProviders: %s\n", strings.Join(wire.LoginProviders(), ", "))
		}
		return nil
	}
	var errs []error
	if interruptedDuring(func(ctx context.Context) {
		if short {
			errs = s.Rescue(ctx, shown...)
		} else {
			errs = s.Refresh(store.WithCaller(ctx, "list"), force, shown...)
		}
	}) {
		return c.interrupted(errs...)
	}

	if c.json {
		out := make([]wire.Account, 0, len(shown))
		for _, a := range shown {
			view := wire.Describe(a)
			view.Threshold = rotation.Cutoff(a)
			out = append(out, view)
		}
		doc := map[string]any{"accounts": out}
		if pick, err := rotation.Pick(shown); err == nil {
			// Which account a request with no id would run on, from the
			// readings just taken.
			doc["default"] = pick.ID
		}
		if len(errs) > 0 {
			warnings := make([]string, 0, len(errs))
			for _, e := range errs {
				warnings = append(warnings, e.Error())
			}
			doc["warnings"] = warnings
		}
		if withSessions {
			rep := scanSessions(s, recent)
			doc["instances"] = rep.Instances
			doc["sessions"] = rep.Sessions
			if rep.Shared != nil {
				doc["shared"] = rep.Shared
			}
			held, note := listHeld(s)
			if note != "" {
				rep.Notes = append(rep.Notes, note)
			}
			if len(rep.Notes) > 0 {
				doc["notes"] = rep.Notes
			}
			if len(held) > 0 {
				doc["held"] = held
			}
		}
		return c.emit(doc)
	}

	width := c.width()
	if short {
		g := shortListing(width)
		for _, a := range shown {
			g.add(place(a), strconv.Itoa(a.ID), a.Provider, a.Label(), headline(a), checkedAgo(a))
		}
		c.sayLeftOut(g.render(c.out), width)
		c.sayLongNotes(shown, width)
		if withSessions {
			c.showSessions(scanSessions(s, recent), width)
			held, note := listHeld(s)
			c.showHeld(held, note, width)
		}
		for _, e := range errs {
			warn(c.err, "%v", e)
		}
		return nil
	}
	g := listing(width)
	for _, a := range shown {
		status := string(a.Status())
		if a.Status() == rota.StatusReauth {
			status = "re-auth needed"
			// Why it died, beside the verdict: otherwise a reused refresh
			// token, a lost reply and a revoked credential all read alike.
			status += " (" + a.WhyDead() + ")"
		} else if credit := wire.CreditStatus(a); credit != "" {
			// A key has no window, so limited can only mean this, and says
			// how long the rotation still passes it by.
			status = credit
		}
		if note := wire.LoginStatus(a); note != "" {
			status += " (" + note + ")"
		}
		// One window per line, all of them in the USAGE cell.
		g.add(place(a), strconv.Itoa(a.ID), a.Provider, a.Label(), strings.Join(usageLines(a), "\n"),
			strconv.Itoa(rotation.Cutoff(a))+"%", checkedAgo(a), status)
	}
	c.sayLeftOut(g.render(c.out), width)
	// UNTIL is the threshold, so say what it decides rather than leaving a
	// column of percentages to be guessed at.
	if pick, perr := rotation.Pick(shown); perr == nil {
		say(c.out, width, fmt.Sprintf("\n`rota run` without an id uses %s, and moves on at %d%% usage.\n", nameOf(pick), rotation.Cutoff(pick)))
	} else {
		say(c.out, width, fmt.Sprintf("\n%v\n", perr))
	}
	for _, a := range shown {
		if a.Quota != nil && a.Quota.Note != "" {
			say(c.out, width, fmt.Sprintf("\n%s: %s\n", nameOf(a), a.Quota.Note))
		}
	}
	c.sayLongNotes(shown, width)
	if withSessions {
		c.showSessions(scanSessions(s, recent), width)
		held, note := listHeld(s)
		c.showHeld(held, note, width)
	}
	for _, e := range errs {
		warn(c.err, "%v", e)
	}
	return nil
}

// listing is the table rota list draws, with no rows yet, for a terminal
// width wide (0 for none). The headers give their room to the numbers: "#"
// is the account's place in the rotation, and CLI is which one it drives.
//
// On a terminal narrower than the table, the free text gives way first,
// but only so far: STATUS wraps to 24 columns, a reason in four or five
// lines, and then ACCOUNT to 16, an address on two, its name and its
// domain. Past that CHECKED and UNTIL are left out whole, and CLI only
// once STATUS is down to 16 too, since it is all that tells a claude
// account from a codex one with the same address. Then the text wraps on,
// and USAGE, what the listing is for, is cut last. Anywhere else the table
// is drawn as it always was.
func listing(width int) *grid {
	return &grid{header: []string{"#", "ID", "CLI", "ACCOUNT", "USAGE", "UNTIL", "CHECKED", "STATUS"}, width: width,
		give: []wrap{{7, 24}, {3, 16}}, drop: []leave{{6, 0}, {5, 0}, {2, 16}}, cut: []int{4}}
}

// shortListing is the table rota list --short draws, the same way. The
// reading's age belongs beside it here more than anywhere else: --short
// reads no usage, so what it shows may be hours old and nothing else on the
// line would say so, and so CHECKED is the last column left out.
func shortListing(width int) *grid {
	return &grid{header: []string{"#", "ID", "CLI", "ACCOUNT", "USAGE", "CHECKED"}, width: width,
		give: []wrap{{3, 16}}, drop: []leave{{2, 16}, {5, 0}}, cut: []int{4}}
}

// sayLeftOut is the note under a table that left columns out to fit the
// terminal, naming them, so a listing never shows less than it has without
// saying so and where the rest is. It is nothing when nothing was left out,
// which off a terminal is always.
func (c *cli) sayLeftOut(left []string, width int) {
	if len(left) == 0 {
		return
	}
	names, are, them := left[0], "is", "it"
	if n := len(left); n > 1 {
		names, are, them = strings.Join(left[:n-1], ", ")+" and "+left[n-1], "are", "them"
	}
	say(c.out, width, fmt.Sprintf("\n%s %s left out to fit this terminal; a wider one or `rota list --json` shows %s.\n", names, are, them))
}

// sayLongNotes is what a listing has to add about long-lived tokens: nothing
// at all for most of a year, and then one line for an account whose token is
// nearly over or already gone.
//
// Both listings say it, the short one included. --short is the listing that
// asks no provider anything, and this asks nothing either — while the day a
// year-long credential lapses is the last day anybody wants to be told about
// by a run that stopped working.
//
// width is the terminal's, which the notes wrap to at their spaces, or 0.
func (c *cli) sayLongNotes(shown []*rota.Account, width int) {
	for _, a := range shown {
		if note := wire.LongNote(a); note != "" {
			say(c.out, width, fmt.Sprintf("\n%s: %s\n", nameOf(a), note))
		}
		if note := loginNote(a); note != "" {
			say(c.out, width, fmt.Sprintf("\n%s: %s\n", nameOf(a), note))
		}
		// Here too, because --short has no STATUS to say it in.
		if note := wire.CreditNote(a); note != "" {
			say(c.out, width, fmt.Sprintf("\n%s: %s\n", nameOf(a), note))
		}
	}
}

// loginNoteLead is how close to its end a login has to be before rota list's
// note says so: a week, not the three days of wire.LoginSoon. With several
// accounts there is a login to make again every few days, and three days'
// notice is too little to plan them. The STATUS cell keeps its three days,
// when Claude Code's own warning starts.
const loginNoteLead = 7 * 24 * time.Hour

// loginNote is what rota list says under its table about when an account's
// login ends, or "" when that is more than loginNoteLead away or unknown: in
// whole days and hours, "5d 12h", and in hours alone in its last day, never
// fewer than one. The date is UTC's, as wire.LoginNote gives it, and a login
// that is over is said as wire says it.
func loginNote(a *rota.Account) string {
	t := a.LoginUntil()
	if t.IsZero() || a.Dead {
		return ""
	}
	// The clock the end is kept by, as wire's note and STATUS cell read it.
	left := t.Sub(rota.Now())
	if left <= 0 {
		return wire.LoginNote(a)
	}
	if left >= loginNoteLead {
		return ""
	}
	in := fmt.Sprintf("%dh", max(int(left.Hours()), 1))
	if h := int(left.Hours()); h >= 24 {
		in = fmt.Sprintf("%dd %dh", h/24, h%24)
	}
	return fmt.Sprintf("login ends in %s (%s); rota login %d before then", in, t.UTC().Format(time.DateOnly), a.ID)
}

// showSessions prints what the CLIs are doing: what is running now, and what
// could be resumed. Both sections say when nothing was found, because an
// empty section and an absent one mean different things.
//
// width is the terminal's, or 0. On a terminal narrower than a section, its
// rows stay one line each and the free text is cut to fit, the wider of the
// name and the directory first: the name keeps its start, the way a title is
// read, and the directory its end, the part that tells one path from the
// next. Each keeps cutSoft columns until the account is cut as far. The
// account, cut at its end, goes second to last and the session id last of
// all — they are what a row is for, and an id cut short resumes nothing. The
// lines under the sections wrap at their spaces, two spaces in. Anywhere
// else nothing changes.
func (c *cli) showSessions(rep sessions.Report, width int) {
	fmt.Fprintln(c.out, "\nRunning instances:")
	if len(rep.Instances) == 0 {
		fmt.Fprintln(c.out, "  none")
	}
	// The note keeps its end, as the directory does: the session id is last
	// in it, and is cut no sooner than the account. Before the account is
	// touched the note goes to "…session af7fda4d", and before the account
	// is down to its "…" to "…af7fda4d".
	const sessionNote, idNote = 17, 9 // "…session af7fda4d", "…af7fda4d"
	g := grid{plain: true, width: width,
		cutBy: map[int]func(string, int) string{2: cut, 3: cutStart, 4: cutStart},
		steps: []stage{{[]int{3}, cutSoft}, {[]int{4}, sessionNote}, {[]int{2}, cutSoft},
			{[]int{3}, cutHard}, {[]int{4}, idNote}, {[]int{2}, cutHard}, {[]int{1}, cutHard}, {[]int{4}, cutHard}}}
	for _, in := range rep.Instances {
		who := "-"
		if in.Account != 0 {
			who = fmt.Sprintf("#%d %s", in.Account, in.Label)
		}
		g.add("●", what(in), who, orDash(in.Dir), instanceNote(in))
	}
	g.render(c.out)

	fmt.Fprintln(c.out, "\nSessions:")
	if len(rep.Sessions) == 0 && rep.Shared == nil {
		fmt.Fprintln(c.out, "  none")
	}
	g = grid{plain: true, width: width,
		cutBy: map[int]func(string, int) string{0: cut, 4: cutStart},
		steps: []stage{{[]int{3, 4}, cutSoft}, {[]int{0}, cutSoft},
			{[]int{3, 4}, cutHard}, {[]int{0}, cutHard}, {[]int{1}, cutHard}, {[]int{2}, cutHard}}}
	for _, x := range rep.Sessions {
		who := "shared"
		if x.Account != 0 {
			who = fmt.Sprintf("#%d %s", x.Account, x.Label)
		}
		// The name is what a person recognises a conversation by; the id is
		// what they resume it with. Both, and neither allowed to push the
		// row onto a second line.
		g.add(who, x.Provider, short(x.ID), clip(x.Name, 44), orDash(x.Dir))
	}
	g.render(c.out)
	if sh := rep.Shared; sh != nil {
		sayIn(c.out, width, fmt.Sprintf("%s holds %d conversations across %d projects, shared by every account with no --config of its own.",
			sh.Dir, sh.Sessions, sh.Projects))
	}
	for _, n := range rep.Notes {
		sayIn(c.out, width, "note: "+n)
	}
}

// sayIn prints a line two spaces in, and on a terminal wraps it at its
// spaces with every line it wraps onto two spaces in as well. A control
// character in it, which a directory or an error may carry, is a space
// (see printable), and so is a newline, which would start a line that is
// not two spaces in.
func sayIn(out io.Writer, width int, line string) {
	line = oneLine(line)
	if width <= 2 {
		fmt.Fprintf(out, "  %s\n", line)
		return
	}
	for _, l := range wrapLine(line, width-2) {
		fmt.Fprintf(out, "  %s\n", l)
	}
}

// what an instance is: the CLI's own name when it is one, and the editor's
// when an editor is holding it open. "cli" alone would be the one thing the
// row already implies.
func what(in sessions.Instance) string {
	if in.Kind == "cli" && in.Provider != "" {
		return in.Provider
	}
	return in.Kind
}

// instanceNote is the short right-hand column: how long a run rota started
// has been going, and the conversation it is in.
func instanceNote(in sessions.Instance) string {
	switch {
	case in.Session != "" && !in.Since.IsZero():
		return fmt.Sprintf("%s, session %s", wire.Since(in.Since), short(in.Session))
	case !in.Since.IsZero():
		return wire.Since(in.Since)
	case in.PID != 0:
		return fmt.Sprintf("pid %d", in.PID)
	}
	return ""
}

// short is the leading part of a session id, which is enough to recognise one
// and short enough to sit in a column. The whole id is in --json.
func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// clip is a cell of a table: a dash when there is nothing to say, and never
// wider than n, so one long name cannot push every other column across the
// terminal. The whole of it is in --json.
func clip(s string, n int) string {
	if s == "" {
		return "-"
	}
	return cut(s, n)
}

const runUsage = `rota run [id] <prompt> [flags]

Asks one account for one answer and prints it. The id is optional: without
one, rota takes the first account in the rotation still under its threshold
(see ` + "`rota set`" + `). With no prompt either, it opens
that account's own CLI instead of asking it anything.
A claude account opened that way on its own login leaves a watcher behind
(` + "`rota serve watch`" + `) that rescues that login while the CLI runs.

rota speaks its own vocabulary here — --model, --effort, --resume — and
builds the right headless command for whichever CLI the account belongs to,
so the same request works against every provider.

Asking a question is never interactive: a CLI that would otherwise stop over
the directory or a permission is given the flags that make it answer instead.

In text mode the answer is the only thing printed. -v adds which account ran
and how to resume; rota's own --json replaces it with the full result — cost,
usage, session id and exit status.

--stream prints the run as it happens rather than at the end, in whichever
form was asked for: prose in text mode, and with --json one complete JSON
object per line — the same events the HTTP API sends, opening with rota's own
saying which account, model and effort the run resolved to.

--input keeps the run open after its first answer and reads more messages
from rota's own stdin, one per line, while the answers stream out. It implies
--stream. A line beginning with / is a command rather than a message:
/interrupt stops the tool the agent is running, /steer <text> interrupts and
then sends, so the message starts the next turn, and /close says there is
nothing more — as does the end of stdin. The run prints an id when it starts,
and ` + "`rota send <id> \"...\"`" + ` sends into it from another terminal. Only Claude
Code has a streaming input; every other CLI refuses --input by name.

The reply is the answer as the CLI gave it, and nothing read out of it or
added to it unless asked. --with names what to add beside it — a comma
list, or the flag repeated, or both. Readings that only exist as JSON imply
--json; deltas implies --stream.
  blocks       the answer split at fences into prose and code, on the reply
               and on every whole text event
  ask          the question the answer ends with, with its options when they
               were written as a list
  raw          the provider's own line on each streamed event, or every line
               it printed in a buffered reply
  deltas       each fragment as the model writes it, marked "delta", before
               the whole piece; in text mode printed as they come
  code         the fenced code alone, in order
  files        the paths the agent's tools read and wrote
  timing       "at" on each event; first text, first tool and total
  quota        the account's usage windows after the run (one usage call)
  tools        a tally of tool calls, and of the ones refused
  stats        event counts, fragments, bytes read
  argv         the command line rota ran, and the names of the variables set
  plain        the answer with markdown flattened
  links        the URLs in the answer
  account      the account's label, place in the rotation and threshold
  hooks        the CLI's hook lifecycle as events (claude)
  subagents    what delegated subagents say, marked "subagent" (claude)
  suggestions  ask the CLI for a predicted follow-up (claude)
  stderr       on a failed run with no answer, stderr copied into result

--share opens the account's CLI here, as a run with no prompt does, and also
offers this terminal to a rota server on this machine, so the same session can be
watched — or typed into — from its terminal page. rota stays above the CLI
instead of being replaced by it, and nothing about the server can slow the
terminal you are sitting at: output the server cannot keep up with is dropped
for the server alone and announced as a gap. --share=watch offers it to be
read and never typed into, whatever role the person on the page has. --label
names it in the listing; without one it is the folder's name. linux and macOS.

--remote-control opens a claude account's own Claude Code, as a run with no
prompt does, with Claude Code's Remote Control on — --remote-control=name
names the session. It turns the account's remote control setting on first
(see ` + "`rota set`" + `), because Remote Control acts as whoever the account's
.claude.json names, and refuses to start a session whose Remote Control
could not work: one on a token rather than the account's own login, or one
whose home still runs Claude Code from before the setting was on.

--detach hands the CLI to a session this store's daemon holds instead of to
this terminal, and returns: it starts in this folder, at this terminal's
size, with this environment, and runs on with no terminal open. A daemon is
started, on its control socket alone, when none runs. The CLI's arguments go
after -- or -i, and it takes no prompt. --label names the session; rota list
--sessions lists it and rota send types into it. linux and macOS.

Conversations carry on: every run has a session id, and --resume <id>
continues from it. On its own, --resume picks up the most recent
conversation, which every provider can find without being told its id, and
--fork branches off one instead of adding to it.

  rota run "summarize this repo"     whichever account the rotation picks
  rota run 2 "summarize this repo"   that account
  rota run 2 "and the tests?" --resume 30040947-e103-4d58-8b0d-46417297cb1b
  rota run 2 "explain the tests" --with deltas   each fragment as it is written
  rota run 2 "fix the typo" --with files,code    what it touched, the code it wrote
  rota run 2 "start here" --input    keep it open; type more lines, /interrupt, /close
  rota run                           open the CLI itself, as it comes
  rota run 2 -i                      the same, for a named account
  rota run 2 -- --some-vendor-flag   hand it these arguments untouched
  rota run 2 --share                 the same, watchable on this machine's page
  rota run --share=watch --label api offered to be read, under that name
  rota run 2 --remote-control=laptop open it, controllable from claude.ai
  rota run 2 --detach --label api    held by the daemon, with no terminal open
  rota run --attach api              show held session api here; Ctrl-\ d leaves

Flags:
`

// run asks one account a question, or opens its CLI.
//
// The account is named by its numeric id and carries its own provider, so a
// question needs nothing else: rota knows that Claude Code wants -p, Codex
// wants its exec subcommand and Grok Build wants a prompt file, and asking
// should not require knowing which. Two escape hatches remain for when
// rota's vocabulary is not what you want: -i opens the CLI as it comes, and
// -- hands it whatever follows, untouched.
func (c *cli) run(args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		return c.answer(0, args)
	}
	// A leading number is the account; without one the rotation chooses.
	// Only a bare number counts, so a prompt is never mistaken for an id —
	// except a prompt that is nothing but digits, which -p still spells.
	id := 0
	rest := args
	if len(rest) > 0 && isNumber(rest[0]) {
		var err error
		if id, err = parseID(rest[0]); err != nil {
			return err
		}
		rest = rest[1:]
	}

	// --share, --detach, --attach and --label are rota's own and belong to
	// the handover, so they are taken out here rather than in the flag set a
	// question is parsed with: two of the three ways to open a CLI never
	// reach one.
	rest, ask, err := takeShareFlags(rest)
	if err != nil {
		return err
	}
	rest, remote, err := takeRemoteControl(rest)
	if err != nil {
		return err
	}
	if ask.attach != "" {
		return c.attachTo(id, rest, ask, remote)
	}
	if ask.detach {
		return c.detach(id, rest, ask, remote)
	}

	// Two ways to say "not rota's vocabulary": -- for the arguments that
	// follow, -i for the CLI's own session.
	if len(rest) > 0 && rest[0] == "--" {
		return c.handOver(id, rest[1:], ask, remote)
	}
	if i := slices.IndexFunc(rest, func(a string) bool { return a == "-i" || a == "--interactive" }); i >= 0 {
		return c.handOver(id, slices.Delete(slices.Clone(rest), i, i+1), ask, remote)
	}
	// Nothing left to say is a request for the CLI itself, not a mistake:
	// `rota run` and `rota run 2` open a session.
	if len(rest) == 0 {
		return c.handOver(id, nil, ask, remote)
	}
	if ask.on {
		// Sharing is about a terminal, and a question has none: it is asked
		// and answered without anybody sitting in front of it.
		return usageErr("%s", shareWithPrompt)
	}
	if remote.on {
		return usageErr("%s", remoteWithPrompt)
	}
	return c.answer(id, rest)
}

// account resolves what the command line named — an id, or nothing at all,
// which means the rotation's choice — and adds the one hint that only a
// terminal can act on. model is the one the request named with --model, or
// "": the rotation passes by an account that has spent that model's own
// window.
func account(s *store.Store, id int, model string) (*rota.Account, error) {
	var (
		a   *rota.Account
		err error
	)
	if interruptedDuring(func(ctx context.Context) { a, err = rotation.Choose(askmodel.With(ctx, model), s, id) }) {
		return nil, errInterrupted
	}
	if errors.Is(err, rota.ErrNoAccount) {
		return nil, fmt.Errorf("%w; see `rota list`", err)
	}
	return a, err
}

// looksLikePrompt reports whether argv reads as a question rather than as a
// mistyped command.
//
// The cost of the two mistakes is not the same. Reading `rota lst` as a
// question sends it to a provider and charges for the answer; refusing a
// question costs one retry. So only an argument that could not be a command
// counts: one with whitespace in it, which no command has, or -p, which is
// how a one-word prompt is spelled. A bare account id may come first.
func looksLikePrompt(argv []string) bool {
	for i, a := range argv {
		if a == "--" {
			return false // everything after belongs to a CLI, not to rota
		}
		if a == "-p" || a == "--print" {
			return true
		}
		if strings.ContainsAny(a, " \t\n") {
			return i == 0 || (i == 1 && isNumber(argv[0]))
		}
	}
	return false
}

// isNumber reports whether s is a bare decimal number, which is how an
// account id is told apart from a prompt.
func isNumber(s string) bool {
	if s == "" {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

// execProcess replaces rota with the vendor CLI, and is a variable only so a
// test can watch the handover instead of being replaced by it. syscall.Exec
// swaps the running binary, so a test that reached the real one would become
// the CLI: everything it had already reported would be discarded and
// everything after it would never run, while `go test` reported the CLI's own
// exit status as the package's.
var execProcess = execCLI

// handOver gives the account's CLI the terminal, arguments and all.
//
// Two ways to do that, and the same preparation before either. Without
// --share rota replaces itself with the CLI, which is the right answer when
// nothing else wants the terminal: the CLI's exit status, signals and
// terminal become its own and there is no rota left. With --share rota stays
// as the parent, because something does want it — a server on this machine,
// so that the terminal can also be watched from the page.
func (c *cli) handOver(id int, args []string, ask shareAsk, remote remoteAsk) (err error) {
	if ask.on {
		// Before the account is prepared rather than after: a refusal is
		// worth having before a token has been refreshed and a credential
		// staged for a terminal that is not going to happen.
		if err := shareStat(os.Stdin); err != nil {
			return err
		}
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	a, err := account(s, id, "")
	if err != nil {
		return err
	}
	// An account another run has is named with the held session that has
	// it, when that is what does.
	defer func() { err = heldBusy(s, a, err) }()
	if rota.Flavor(a.Provider) == "claude" {
		if err := remoteOwnArgs(s, args); err != nil {
			return err
		}
	}
	more, err := c.remoteControl(s, a, remote)
	if err != nil {
		return err
	}
	args = append(slices.Clone(args), more...)
	// The claim on the account is not released here: this process is about
	// to become the CLI, and the CLI is what must hold it. It goes only if
	// the handover does not happen — or, when the terminal is shared, when
	// the CLI this process is holding has ended.
	var (
		path    string
		env     []string
		release func()
	)
	if interruptedDuring(func(ctx context.Context) { path, env, release, err = s.Prepare(ctx, a) }) {
		if err == nil {
			release()
		}
		return c.interrupted(err)
	}
	if err != nil {
		return err
	}
	// Let go of on every way out — an error, a panic, an exec that failed —
	// except the one that never returns: the exec that worked, which passes
	// the claim to the CLI.
	defer release()
	bin := filepath.Base(path)
	reg := sessions.RegistryFor(s)
	cwd, _ := os.Getwd() // where the CLI will start, which is where rota is
	sock := ""
	if ask.on {
		if sock, err = shareSock(s); err != nil {
			return err
		}
	}
	_ = s.Close() // everything is on disk; release the lock before handing over
	c.watchLogin(s, a)

	// This process is about to become the CLI, or to sit above it: either
	// way the entry written here describes what is running. Nothing else
	// can say whose it is — by default every Claude Code account reads the
	// same ~/.claude, so a process list shows the work without showing
	// whose quota pays for it.
	started, rerr := reg.Add(sessions.Instance{
		Account: a.ID, Label: a.Label(), Provider: a.Provider, Dir: cwd,
	})
	if rerr != nil {
		warn(c.err, "could not record this run: %v", rerr)
	}
	if ask.on {
		if ask.label == "" {
			ask.label = shareLabel(cwd)
		}
		code, serr := c.startShare(sharePlan{
			who: nameOf(a), bin: bin, path: path, args: args, env: env, cwd: cwd,
			sock: sock, ask: ask,
			account: a.ID, label: a.Label(), provider: a.Provider,
		})
		// The account is this process's to let go of, because this process
		// held it for the whole life of the CLI rather than becoming it.
		release()
		_ = started.End()
		if serr != nil {
			return serr
		}
		if code != 0 {
			return exitCode(code)
		}
		return nil
	}
	// Status goes to stderr so a redirected stdout carries only the CLI's
	// own output.
	fmt.Fprintf(c.err, "rota: %s via %s\n", nameOf(a), bin)
	// execve keeps the process id, so the entry above goes on describing
	// what is running and is cleaned up by the liveness check rather than
	// by anything rota runs afterwards -- there is no afterwards. The claim
	// on the account goes with it: the CLI is the run now. A codex account's
	// is lent to a holder that lets go of it when this process, the CLI by
	// then, exits, so nothing the CLI leaves running is the run; every other
	// account's is kept across the exec (see holdClaims).
	held := c.holdClaims(a)
	// Run before the release deferred above, so a holder has let go by the
	// time this process does: on every way out but the exec that worked.
	defer held.letGo()
	err = execProcess(path, append([]string{bin}, args...), env)
	// Only reached when the handover did not happen, and the deferred
	// calls let go of the claim.
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitCode(ee.ExitCode())
	}
	return err
}

// explain turns "rota cannot build a command line for this provider" into
// the fact that is actually actionable.
//
// There are two reasons a provider cannot be asked a question, and they need
// different answers: rota may not model that CLI's headless flags, or the
// CLI may simply not be installed. The second is far more common and the
// message for the first is misleading when it applies — it sends someone
// looking for an escape hatch that would fail the same way.
func (c *cli) explain(a *rota.Account, s *store.Store, err error) error {
	if !errors.Is(err, rota.ErrUnsupported) || rota.Flavor(a.Provider) != "" {
		return err
	}
	cmd, serr := rota.Stage(a, s.Home(a))
	if serr != nil {
		return err
	}
	if _, lerr := exec.LookPath(cmd.Bin); lerr != nil {
		return rota.WrapNoBinary(cmd.Bin, lerr)
	}
	return fmt.Errorf("%w; rota does not model %s's headless flags, so pass its own: rota run %d -- <flags>",
		err, a.Provider, a.ID)
}

// answer asks one question and prints the reply.
func (c *cli) answer(id int, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		flagPrompt = fs.String("p", "", "the prompt, for anyone used to typing it as a flag")
		model      = fs.String("model", "", "model to use; the provider's default when empty")
		effort     = fs.String("effort", "", "reasoning effort, for providers that have one")
		stream     = fs.Bool("stream", false, "print events as they happen: text, or one JSON object per line with --json")
		input      = fs.Bool("input", false, "keep the run open and read more messages from stdin; implies --stream")
		withNames  names
		cwd        = fs.String("cwd", "", "working directory for the run")
		timeout    = fs.Duration("timeout", 0, "give up after this long")
		mode       = fs.String("permission-mode", "", "how the agent asks before acting")
		sandbox    = fs.String("sandbox", "", "sandbox profile, for providers that have one")
		system     = fs.String("system-prompt", "", "instructions added before the prompt")
		resume     = fs.String("resume", "", "continue an earlier conversation by session id; on its own, the most recent one")
		cont       = fs.Bool("continue", false, "continue the most recent conversation in this directory")
		session    = fs.String("session", "", "name a new conversation with this id, so it can be resumed later")
		fork       = fs.Bool("fork", false, "with --resume: branch into a new conversation instead of continuing it")
		schema     = fs.String("json-schema", "", "constrain the answer to this JSON Schema")
		stateless  = fs.Bool("stateless", false, "answer from nothing: no session saved, no settings, memory or rules read")
		verbose    = fs.Bool("v", false, "also report which account ran and how to resume the conversation")
		asJSON     = fs.Bool("json", false, "print the whole result — cost, usage, session id, exit status")
		altPrompt  = fs.String("print", "", "an alias for -p")
	)
	fs.Var(&withNames, "with", "readings to add beside the answer: "+strings.Join(message.Names, ", ")+"; a comma list or repeated; implies --json")
	// One-letter forms for the everyday flags.
	fs.StringVar(model, "m", "", "= --model")
	fs.StringVar(effort, "e", "", "= --effort")
	fs.BoolVar(stream, "s", false, "= --stream")
	fs.BoolVar(cont, "c", false, "= --continue")
	fs.StringVar(resume, "r", "", "= --resume")
	fs.DurationVar(timeout, "t", 0, "= --timeout")
	fs.BoolVar(stateless, "S", false, "= --stateless")
	words, err := parseFlags(fs, bareResume(args))
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(c.out, runUsage)
			fs.SetOutput(c.out)
			fs.PrintDefaults()
			return nil
		}
		return usageErr("%v", err)
	}
	text := strings.TrimSpace(strings.Join(words, " "))
	if text == "" {
		text = *flagPrompt
	}
	if text == "" {
		text = *altPrompt
	}
	if *input && text == "" {
		// A run that reads its messages from stdin takes the first one from
		// there too, which is what `echo ... | rota run 1 --input` means.
		first, err := firstLine(c.in)
		if err != nil {
			return err
		}
		text = first
	}
	// A prompt that is nothing but an Anthropic credential is a key typed or
	// piped in the wrong place, and sending it would hand it to the model, its
	// transcript and the conversation history. It is refused instead.
	if t := strings.TrimSpace(text); !strings.ContainsAny(t, " \t\n") && wire.HoldsSecret(t) {
		return errKeyArg
	}

	// A fragment is a piece of a stream, so asking for fragments is asking
	// for the stream they are pieces of; and the provider's own events and
	// a reading of the answer are machine output, with nowhere to go but
	// JSON. A reading nobody knows is refused before anything is spent.
	with, err := message.ParseWith(withNames...)
	if err != nil {
		return usageErr("%v", err)
	}
	*stream = *stream || with.NeedsStream()
	*asJSON = *asJSON || with.NeedsJSON()
	// A run that stays open has events to report while it is open, and the
	// CLI's streaming input goes with its streaming output.
	*stream = *stream || *input

	spec := rota.Spec{
		Prompt: text, Model: *model, Effort: *effort, Stream: *stream, Cwd: *cwd,
		PermissionMode: *mode, Sandbox: *sandbox, SystemPrompt: *system,
		Resume: *resume, Continue: *cont, SessionID: *session,
		TimeoutSeconds: int(timeout.Seconds()), OneShot: true,
	}
	spec.ForkSession = *fork
	spec.Input = *input
	with.Apply(&spec)
	// Readings made from events need the CLI to print them, whether or not
	// the reply is printed as they come: the CLI streams, rota reads, and
	// --stream alone decides what reaches the terminal.
	spec.Stream = spec.Stream || with.NeedsEvents()
	if *schema != "" {
		spec.JSONSchema = json.RawMessage(*schema)
	}

	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	a, err := account(s, id, spec.Model)
	if err != nil {
		return err
	}
	// What the account already knows and the request did not say — its own
	// project directory, most of all.
	spec = spec.For(a)
	if *stateless {
		// Per provider, because each CLI spells statelessness its own way —
		// and one that cannot spell it gets a refusal, not a half-promise.
		switch rota.Flavor(a.Provider) {
		case "claude":
			spec.Ephemeral = true
			spec.SettingSources = []string{}
			spec.Hermetic = true
		case "codex":
			spec.Ephemeral = true
			spec.IgnoreUserConfig = true
			spec.IgnoreRules = true
		default:
			return usageErr("--stateless is not available for %s: its CLI has no flags to skip its own state", a.Provider)
		}
	}
	if spec.Resume != "" && spec.Resume != "last" {
		// The conversation may live in a sibling account's home; copy it in
		// so the rotation's promise — continue where the quota ran out —
		// holds across accounts.
		if err := sessions.CopyForResume(s, a, spec.Resume); err != nil {
			return err
		}
	}
	// Asked after the account is known, so a wrong id says so rather than
	// complaining about a prompt for an account that does not exist. Only
	// flags with no prompt reach this: bare `rota run [id]` opens the CLI.
	if text == "" {
		return usageErr("usage: run [id] <prompt> [flags]   (or `run [id]` for the CLI itself)")
	}

	// Streaming means rota renders the events, not that the vendor's own
	// lines are handed through: text mode prints prose, JSON mode prints one
	// object per line. rota speaks first, so a reader knows which account,
	// model and effort the run resolved to before any of it has happened.
	// Write down whose run this is before it starts. Nothing else can say:
	// by default every Claude Code account reads the same ~/.claude, so a
	// process list shows the work without showing whose quota pays for it.
	started, rerr := sessions.RegistryFor(s).Add(sessions.Instance{
		Account: a.ID, Label: a.Label(), Provider: a.Provider,
		Dir: spec.Cwd, Session: spec.Resume,
	})
	if rerr != nil {
		// Not being able to record a run is no reason not to make it.
		warn(c.err, "could not record this run: %v", rerr)
	}

	// The events are read whether or not they are printed. Printing them is
	// what --stream asks for; reading them is how the conversation id reaches
	// the entry above — while the run is going for a streamed one, and only
	// at the end for a buffered one, whose CLI prints a single document when
	// it has finished.
	tally := &message.Tally{}
	watch := newEventStream(c.out, c.json || *asJSON, a.ID, a.Provider, with, tally)
	watch.quiet = !*stream
	watch.learn = started.Learned
	// A run that stays open is addressable while it runs, so it needs a name
	// of its own: the conversation id is the CLI's to decide and arrives too
	// late to send into.
	runID := ""
	var reach *sends
	if *input {
		runID = newRunID()
		// Opened before the id is said, so the first `rota send` after it
		// appears has something to connect to. A run nobody can reach is
		// still a run: the warning is all that happens.
		var lerr error
		if reach, lerr = listenForSends(s, runID); lerr != nil {
			fmt.Fprintf(c.err, "rota: send is not available: %s\n", printable(lerr.Error()))
		}
		defer reach.close()
	}
	var live *eventStream
	if *stream {
		model, effort, _ := rota.Resolved(a, s.Home(a), spec)
		live = watch
		_ = live.emit(message.Event{
			Type: "init", Model: model, Effort: effort, Cwd: spec.Cwd, SessionID: spec.Resume, RunID: runID,
		})
	}
	if *verbose {
		fmt.Fprintf(c.err, "rota: %s\n", nameOf(a))
	}
	if runID != "" {
		// On stderr whether or not -v was asked for: without the id nobody
		// can send into this run, and stdout belongs to the answer.
		fmt.Fprintf(c.err, "rota: run %s — send more with: rota send %s \"…\"\n", runID, runID)
	}
	// The launch and the run are both made under the signals. An interrupt
	// while the login is refreshed finishes that refresh and starts nothing.
	// One during the run stops the CLI, which nothing else would: it has a
	// process group of its own, so a terminal's Ctrl-C reaches rota alone,
	// and a rota that only died would leave it working, and spending, with
	// the account's claim let go.
	cut := false
	s.Preparing = func(prepare func(context.Context)) bool {
		cut = interruptedDuring(prepare)
		return cut
	}
	var res *rota.Result
	stopped := interruptedDuring(func(ctx context.Context) {
		if *input {
			res, err = c.session(ctx, s, a, spec, reach, watch, live, *verbose)
		} else {
			res, err = s.Run(ctx, a, spec, nil, watch)
		}
	})
	err = heldBusy(s, a, err)
	_ = started.End()
	if cut {
		return c.interrupted(err)
	}
	if stopped {
		if live != nil {
			live.end(wire.Ended(nil, errors.New("interrupted"), with, message.Sources{}))
		}
		if errors.Is(err, context.Canceled) {
			err = nil // the run saying it was stopped
		}
		return c.interrupted(err)
	}
	// What the readings are read from, beyond the result: the stream's
	// tally, the account, and a fresh quota reading when one was asked for.
	src := message.Sources{Tally: tally, Account: a, Threshold: rotation.Cutoff(a)}
	if with.Quota {
		for _, e := range s.Refresh(context.Background(), true, a) {
			warn(c.err, "%v", e)
		}
		src.Quota = a.Quota
	}
	if live != nil {
		// A stream says how it ended in the stream, whichever way it ended,
		// so a reader never has to guess whether more is coming.
		live.end(wire.Ended(res, err, with, src))
		if err != nil {
			return c.explain(a, s, err)
		}
		if res.ExitCode != 0 {
			return exitCode(res.ExitCode)
		}
		return nil
	}
	if err != nil {
		return c.explain(a, s, err)
	}
	// --json is rota's own, and works before the command or among its
	// flags. It is not stripped globally for run, because a vendor CLI has
	// one too and `run <id> -- --json` must still reach it.
	if c.json || *asJSON {
		// The same shape the HTTP reply has: the result, and beside it only
		// what --with asked to have read out of it. One JSON document means
		// one thing either way in.
		return c.emit(message.ReplyFor(res, with, src))
	}
	if !*stream && res.Result != "" {
		fmt.Fprintln(c.out, res.Result)
	}
	// Nothing else is printed by default: an answer is what was asked for,
	// and a terminal full of rota's own commentary is noise whether or not
	// it is on stderr.
	if *verbose && res.SessionID != "" {
		id := oneLine(res.SessionID)
		fmt.Fprintf(c.err, "rota: session %s — continue it with `rota run %d <prompt> --resume %s`\n", id, a.ID, id)
	}
	if res.Stderr != "" && (res.IsError || res.ExitCode != 0) {
		fmt.Fprintln(c.err, res.Stderr)
	}
	if res.ExitCode != 0 {
		return exitCode(res.ExitCode)
	}
	return nil
}

// set is everything about an account that is a choice rather than a fact:
// where it sits in the rotation, when the rotation gives up on it, and which
// project it belongs to.
//
// One command because it is one write. These were three — order, threshold
// and project — while the HTTP side did all of it with a single PATCH, which
// left the command line more broken up than its own API. With no flags it
// asks rather than changes.
//
// --cwd and --config stay separate on purpose. A working directory is a
// repository someone will commit; a config directory is where this account's
// credential file is written. Pointing them at the same place puts a live
// token in a commit, which is why Account.CheckProject refuses it.
func (c *cli) set(args []string) error {
	if len(args) == 0 {
		return usageError(setUsage)
	}
	// The flags may be asked for before an account is named, as every
	// other command allows; "-h" is a question, not an id.
	var id int
	var err error
	if args[0] != "-h" && args[0] != "--help" {
		if id, err = parseID(args[0]); err != nil {
			return err
		}
		args = args[1:]
	}
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		order     = fs.String("order", "", "place in the rotation: a number, first, last, up, down, before:<id>, after:<id>; 0 or out leaves it")
		threshold = fs.Int("threshold", 0, "usage percent at which the rotation moves on")
		cwd       = fs.String("cwd", "", "where runs on this account start")
		config    = fs.String("config", "", "this account's own CLI configuration and credentials")
		sessions  = fs.String("sessions", "", "where this account's conversations live: shared (default), own, or a directory")
		long      = fs.String("long", "", "forget: throw away this account's long-lived token")
		remoteCtl = fs.String("remote-control", "", "on or off: a claude account's own .claude.json, which Claude Code's Remote Control needs")
		clear     = fs.Bool("clear", false, "forget cwd, config, sessions and remote control, so the account goes back to the defaults")
	)
	if _, err := parseFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(c.out, setUsage)
			fs.SetOutput(c.out)
			fs.PrintDefaults()
			return nil
		}
		return usageErr("%v", err)
	}
	// Which flags were actually written, not which have a non-zero value:
	// --order 0 is a real choice, and means the opposite of leaving it out.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	var place rotation.Place
	if given["order"] {
		if place, err = rotation.ParsePlace(*order); err != nil {
			return usageErr("%v", err)
		}
	}
	if given["threshold"] && (*threshold < 1 || *threshold > 100) {
		return usageErr("threshold must be a number from 1 to 100, not %d", *threshold)
	}
	// forget is the only thing that can be said about a long-lived token
	// here: one is obtained by approving in a browser, never by typing it.
	if given["long"] && *long != "forget" {
		return usageErr("--long takes forget and nothing else; `rota login --long` is how one is obtained")
	}
	if given["remote-control"] && *remoteCtl != "on" && *remoteCtl != "off" {
		if err := keyInArgs(*remoteCtl); err != nil {
			return err
		}
		return usageErr("--remote-control takes on or off, not %q", *remoteCtl)
	}
	// A directory is kept and shown again, so a key typed as one would be
	// saved as a path and printed back by every listing.
	if err := keyInValues(*cwd, *config, *sessions); err != nil {
		return err
	}

	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	a := s.Find(id)
	if a == nil {
		return fmt.Errorf("%w; see `rota list`", rota.WrapNoAccount(id))
	}

	// Nothing to set is a question, not a change.
	if len(given) == 0 {
		return c.show(a, s.Home(a))
	}

	// The project half is checked on a copy, so a refusal leaves the stored
	// account exactly as it was rather than half-applied.
	want := *a
	if *clear {
		want.Cwd, want.ConfigDir, want.Sessions, want.RemoteControl = "", "", "", false
	}
	if given["remote-control"] {
		want.RemoteControl = *remoteCtl == "on"
	}
	if *cwd != "" {
		if want.Cwd, err = filepath.Abs(*cwd); err != nil {
			return err
		}
	}
	if *config != "" {
		if want.ConfigDir, err = filepath.Abs(*config); err != nil {
			return err
		}
	}
	if given["sessions"] {
		// shared and own are words; anything else is a directory, resolved
		// from where the person is standing exactly as --config is.
		want.Sessions = wire.Sessions(*sessions)
		if dir := want.SessionsDir(); dir != "" {
			if want.Sessions, err = filepath.Abs(dir); err != nil {
				return err
			}
		}
	}
	if err := want.CheckProject(); err != nil {
		return err
	}
	// Nor may it be rota's own: a sibling's home is where that account's
	// credential is staged, and the store is where every token is kept.
	if err := s.CheckHome(&want); err != nil {
		return usageErr("%v", err)
	}
	// Remote Control needs the home rota keeps for an account.
	if err := s.CheckRemoteControl(&want); err != nil {
		if a.RemoteControl && !given["remote-control"] {
			return usageErr("%v; `--remote-control off` with it turns Remote Control off", err)
		}
		return usageErr("%v", err)
	}
	// So may the move — up from outside the queue, before an id that is not
	// in it — asked before anything is changed.
	if given["order"] {
		if err := rotation.CheckMove(s.Accounts, a, place); err != nil {
			return err
		}
	}
	// A claude account's login lives in its home, so a new home means
	// taking it out of the old one first — and not while anything runs
	// there. It goes before every other change, because it saves the store
	// on its way: whatever it saves must be nothing else of this command.
	if err := s.MoveHome(context.Background(), a, want.ConfigDir); err != nil {
		return err
	}
	var moved rotation.Moved
	if given["order"] {
		if moved, err = rotation.Move(s.Accounts, a, place); err != nil {
			return err
		}
	}
	a.Cwd, a.ConfigDir, a.Sessions, a.RemoteControl = want.Cwd, want.ConfigDir, want.Sessions, want.RemoteControl
	if given["threshold"] {
		a.Threshold = *threshold
	}
	// Not part of --clear: that forgets directories, which can be named
	// again in a second. A credential is approved in a browser, and throwing
	// one away has to be asked for on its own.
	if given["long"] {
		a.Long = nil
	}
	if given["order"] || given["threshold"] {
		// Any deliberate choice about the rotation settles it for this store,
		// so a later load never renumbers what was chosen here.
		s.Ordered = true
	}
	if err := s.Save(); err != nil {
		return err
	}
	// Said at once rather than at the next launch: the person who just
	// changed it is the one who wants to know it has not taken effect.
	if err := s.RemoteControlNow(a); err != nil {
		warn(c.err, "%v", err)
	}
	if given["order"] && !c.json {
		// A move changes the neighbours too, so the answer is the queue, not
		// one account's number. Anything else set at the same time still
		// gets the usual block.
		c.sayMoved(a, moved, s.Accounts)
		if len(given) == 1 {
			return nil
		}
	}
	return c.show(a, s.Home(a))
}

// sayMoved is what a move did, in two lines: what moved and who made room,
// then the rotation as it now stands.
func (c *cli) sayMoved(a *rota.Account, m rotation.Moved, all []*rota.Account) {
	name := func(x *rota.Account) string { return fmt.Sprintf("#%d %s", x.ID, labelOf(x)) }
	var did string
	switch {
	case m.Was == 0 && m.Now == 0:
		did = "is already out of the rotation"
	case m.Now == 0:
		did = "left the rotation"
	case m.Was == 0:
		did = "joined the rotation at " + ordinal(m.Now)
	case m.Was == m.Now:
		did = "is already " + ordinal(m.Now) + " in the rotation"
	default:
		did = "moved to " + ordinal(m.Now) + " in the rotation"
	}
	line := name(a) + " " + did
	if len(m.Shifted) > 0 {
		parts := make([]string, len(m.Shifted))
		for i, x := range m.Shifted {
			parts[i] = name(x) + " " + ordinal(x.Order)
		}
		parts[0] = name(m.Shifted[0]) + " is now " + ordinal(m.Shifted[0].Order)
		line += "; " + strings.Join(parts, ", ")
	}
	fmt.Fprintln(c.out, line+".")

	sorted := append([]*rota.Account(nil), all...)
	rotation.Sort(sorted)
	var in, out []string
	for _, x := range sorted {
		if rotation.InQueue(x) {
			in = append(in, name(x))
		} else {
			out = append(out, name(x))
		}
	}
	line = "Rotation: empty"
	if len(in) > 0 {
		line = "Rotation: " + strings.Join(in, ", ")
	}
	line += "."
	if len(out) > 0 {
		line += " Out of it: " + strings.Join(out, ", ") + "."
	}
	fmt.Fprintln(c.out, line)
}

// ordinal is 1st, 2nd, 3rd, 4th ... 11th, 12th, 13th ... 21st.
func ordinal(n int) string {
	suffix := "th"
	switch {
	case n%100 >= 11 && n%100 <= 13:
	case n%10 == 1:
		suffix = "st"
	case n%10 == 2:
		suffix = "nd"
	case n%10 == 3:
		suffix = "rd"
	}
	return strconv.Itoa(n) + suffix
}

// show is what an account is set to: one block for the two questions people
// ask about it, where it sits and what it reads.
func (c *cli) show(a *rota.Account, home string) error {
	if c.json {
		view := wire.Describe(a)
		view.Threshold = rotation.Cutoff(a)
		return c.emit(view)
	}
	place := fmt.Sprintf("number %d, until %d%% usage", a.Order, rotation.Cutoff(a))
	if a.Order == 0 {
		place = fmt.Sprintf("out of the rotation; run it by id, or put it back with `rota set %d --order last`", a.ID)
	}
	where := oneLine(a.Cwd)
	if where == "" {
		where = "wherever rota is run from"
	}
	fmt.Fprintf(c.out, "#%d %s\n  rotation    %s\n  runs in     %s\n  configured  %s\n",
		a.ID, labelOf(a), place, where, oneLine(home))
	if rota.Flavor(a.Provider) == "claude" {
		fmt.Fprintf(c.out, "  sessions    %s\n", conversations(a))
	}
	if a.APIKey() {
		fmt.Fprintln(c.out, "  credential  an API key, paid per token; no usage to read and no Remote Control")
	}
	if a.Long != nil {
		fmt.Fprintf(c.out, "  long token  %s\n", longLine(a))
	}
	if a.RemoteControl {
		fmt.Fprintln(c.out, "  remote      on: its own .claude.json, so Claude Code's Remote Control acts as this account")
	}
	if a.ConfigDir == "" && rota.Flavor(a.Provider) == "claude" {
		fmt.Fprintln(c.out, "  memory and skills come from your own ~/.claude until --config names somewhere else")
	}
	return nil
}

// longLine is what the account's long-lived token is worth right now: the
// date it runs out, and whether the runs it is for are still using it.
func longLine(a *rota.Account) string {
	until := a.LongUntil()
	switch {
	case until.IsZero():
		return "stored, with no expiry"
	case a.LongValid():
		return "good until " + until.Format(time.DateOnly) + "; runs without the account's home use it"
	}
	return "expired " + until.Format(time.DateOnly) + "; runs without the account's home are back on the 8-hour token"
}

// conversations is where this account's conversations live, said the way
// somebody would ask it: shared with everything else, the account's alone,
// or a directory it was pointed at.
func conversations(a *rota.Account) string {
	switch {
	case a.SessionsDir() != "":
		return oneLine(a.SessionsDir()) + " (shared with any account pointed at it)"
	case a.Sessions == rota.SessionsOwn:
		return "this account's own, in its home"
	case a.ConfigDir != "":
		return "wherever its own configuration directory keeps them"
	}
	return "shared with your own Claude Code directory"
}

const setUsage = `usage: rota set <id> [--order place] [--threshold pct] [--cwd dir] [--config dir] [--sessions where] [--remote-control on|off] [--long forget] [--clear]

Sets what is a choice about an account rather than a fact about it, in one
write. With no flags it prints what the account is set to.

--order is its place in the rotation. The rotation is a list: putting an
account somewhere moves the ones after it down, and the numbers always read
1, 2, 3. A place is a number (1 goes first; past the end means last), or
first, last, up, down, before:<id> or after:<id>. 0 or out takes it out of
the queue without removing it — it can still be run by naming its id.
--threshold is the usage at which the rotation gives up on it and moves to
the next one.

--cwd is where its runs start when a request names no directory. --config is
the account's own CLI configuration — its memory files, skills and settings —
and the private home its credentials are staged in, which is why it must not
be the project directory itself, nor another account's home. A claude
account given one runs on a token there, as before, without Remote Control,
and rota reads, writes and removes no login in it. Giving one takes the
account's login out of the home rota kept it in, and is refused while Claude
Code runs there; --clear gives the account that home back.

--long forget throws away the account's long-lived token, so the runs that
used it — those without the account's home, and a dead login's — go back to
the ordinary 8-hour one. It is the only value the flag takes: a long-lived
token is obtained by approving one in a browser, with rota login --long, and
never by typing it here.

--remote-control on gives a claude account a .claude.json of its own, which
is what Claude Code's Remote Control needs: it acts as whoever that file
names, and by default the file is your own, shared by every account. The
copy starts from yours and keeps gaining what yours gains, but MCP servers
and trusted folders added inside the account stay its own. off puts the copy
aside and shares yours again. While Claude Code runs in the account's home
the change waits for those sessions to end, and rota says so. An account with
--config cannot have it: it runs on a token, which Remote Control refuses.

--sessions is where a claude account's conversations live. shared is the
default: every account reads the ones in your own Claude Code directory and
can resume any of them. own keeps this account's to itself. A directory puts
them there — give one to several accounts and they share those conversations
and no others.

  rota set 2 --order 1 --threshold 80    first in the queue, moves on at 80%
  rota set 2 --order up                  one place earlier
  rota set 2 --order before:5            right before account 5
  rota set 2 --order out                 out of the rotation
  rota set 2 --cwd ~/src/api --config ~/.rota/api-memory
  rota set 2 --sessions own              its conversations are nobody else's
  rota set 2 --sessions ~/work/threads   and its neighbours' if they say so
  rota set 2 --remote-control on         its own .claude.json, for /remote-control
  rota set 2 --long forget               throw away its long-lived token
  rota set 2                             what account 2 is set to

Flags:
`

// conversationsLost is the transcript directory a remove is about to delete
// along with the account's home, or "" when there is none to lose.
//
// An account keeping its conversations to itself has them as real folders in
// that home rather than as links to the shared ones, and `remove` deletes
// the home. That is the right thing — they are the account's, and nobody
// else can read them — but it is worth saying out loud rather than leaving
// somebody to discover it. A mirror of the shared world loses only links,
// and a directory the person chose is not rota's to delete at all.
func conversationsLost(s *store.Store, a *rota.Account) string {
	home := s.Home(a)
	if a.ConfigDir != "" || a.SessionsDir() != "" {
		return ""
	}
	dir := filepath.Join(home, "projects")
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() { // a link is the shared world, not the account's
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return ""
	}
	return dir
}

func (c *cli) remove(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: remove <id>...")
	}
	ids := make([]int, 0, len(args))
	for _, a := range args {
		id, err := parseID(a)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	// The whole set is checked before any of it is deleted. Remove takes the
	// home with it, and for a delegated account that directory is the
	// credential — so failing partway through would leave the accounts before
	// the failure destroyed on disk, still listed, and already reported as
	// removed. Whatever can be known in advance is settled here instead.
	for _, id := range ids {
		a := s.Find(id)
		if a == nil {
			return rota.WrapNoAccount(id)
		}
		if err := s.Removable(a); err != nil {
			return err
		}
	}
	var removed []map[string]any
	for _, id := range ids {
		a := s.Find(id)
		// Asked before the home is gone, because afterwards there is nothing
		// left to count.
		lost := conversationsLost(s, a)
		if err := s.Remove(id); err != nil {
			// Something no check could have foreseen — an account claimed in
			// the moment since, a home that will not delete. What already
			// happened is written down anyway: an account whose credentials
			// are gone must not be left in the store looking usable.
			return errors.Join(err, s.Save())
		}
		removed = append(removed, map[string]any{"id": a.ID, "provider": a.Provider, "email": a.Email})
		if !c.json {
			fmt.Fprintf(c.out, "Removed %s account %d (%s).\n", oneLine(a.Provider), a.ID, labelOf(a))
			if lost != "" {
				fmt.Fprintf(c.out, "Its own conversations went with it: the transcripts in %s.\n", oneLine(lost))
			}
		}
	}
	if err := s.Save(); err != nil {
		return err
	}
	if c.json {
		return c.emit(map[string]any{"removed": removed})
	}
	return nil
}

const serveUsage = `rota serve [address] --token=T

Serves the HTTP API and its playground. The address may be a bare port,
which listens on every interface, or a full host:port; it defaults to
127.0.0.1:8787. The token is mandatory and may come from ROTA_TOKEN
instead of the command line, which keeps it out of the process table:
--token is visible to every process on this machine, the agents this
server starts included.

The server logs to stderr. --log-file PATH sends every line it writes to
that file instead, so it can run with nothing on the terminal; a server
that cannot start, or stops on its own, still says why on stderr. The path
must be absolute, its directory must exist, and it must be a plain file,
not a link or a FIFO. The file is appended to and its owner's alone — on
unix, one others can read or write is refused — and when it would pass
20 MiB it moves to <name>.1, keeping four old files. One log file belongs
to one server.

Everything below can also be written down once, in $ROTA_HOME/server.toml
(or ~/.rota/server.toml), together with the groups of routes this server
answers; --config reads another file, and --print-config shows what the
server would use and where each value came from, printing nothing secret.
The file must not be readable or writable by anyone but its owner, because
it may hold the token. A flag beats the environment, the environment beats
the file, and the file beats the default.

Some of the file has no flag here at all: how long a sign-in lasts, where
the store is, the three settings a run that stays open is governed by, and
[routes] and [terminal]. [routes] terminal serves a page at /terminal where
an account's CLI runs on this machine and can be watched, or typed into, by
whoever signs in. It is off until that file turns it on, it runs on linux
and macOS only, and off the loopback address it will not start without a
certificate — a control sign-in on it runs commands here, as this user.
docs/server.toml in the repository is the whole schema at its defaults.

That file can also name people who may sign in on the page and tokens with
a role of their own. rota never writes it; these three print what to paste,
or ask a running server for a link:

  rota serve passwd <name> [--role control|watch]   a [[users]] block
  rota serve token  <name> [--role control|watch]   a token and its [[tokens]] block
  rota serve invite [--ttl 10m]                     a single-use watcher's link

` + daemonUsage + `
Flags:
`

// parseFlags allows flags before or after the positional arguments, which is
// what people actually type.
// bareResume rewrites a --resume with nothing after it into --resume=last,
// which every provider now understands as the most recent session.
//
// The flag package has no optional value: --resume would have to be either a
// string, which swallows whatever follows, or a bool, which then cannot take
// a session id. Rewriting keeps both spellings, and the rule is narrow — a
// --resume is bare only when the next word is another flag or there is no
// next word, so `--resume s-1` still names a session.
func bareResume(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// Everything after this belongs to the vendor's CLI.
			return append(out, args[i:]...)
		}
		if a == "--resume" || a == "-resume" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				out = append(out, "--resume=last")
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// openStore opens the account store, settles its rotation order and gives it
// somewhere to put a warning.
//
// Numbering a store written before rotation existed is the rotation
// package's rule, not the store's, so it happens here — at the one door
// every command goes through — rather than inside the store on load. The
// same goes for where a warning lands: stderr, so a redirected stdout
// carries only what was asked for.
func (c *cli) openStore() (*store.Store, error) {
	s, err := store.Open("")
	if err != nil {
		return nil, err
	}
	s.Warn = func(msg string) { warn(c.err, "%s", msg) }
	rotation.Backfill(s)
	return s, nil
}

// names is a flag given more than once, or once with a comma list: both are
// one list, and whoever reads it splits the commas.
type names []string

func (n *names) String() string     { return strings.Join(*n, ",") }
func (n *names) Set(v string) error { *n = append(*n, v); return nil }

func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return nil, keyInFlagErr(err, rest)
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		positional = append(positional, rest[0])
		rest = rest[1:]
	}
	return positional, nil
}

// signIn signs an existing account in again, and how depends on who keeps its
// credential. When rota does, this starts an ordinary login that only that
// account's approval finishes (beginFor), which is how a dead one comes back
// by the id rota's own messages give. What has no sign-in to start, an API key
// above all, is refused in words that say what to do instead. When the vendor
// CLI keeps it, the account goes to that CLI's own login.
//
// rota runs the CLI's own login rather than printing it, because the part
// that must not go wrong — pointing it at this account's private directory
// instead of the person's own — is exactly the part they would have to
// retype.
//
// The CLI runs as a child rather than replacing rota, which costs nothing —
// it still has the terminal it needs to show a URL and wait — and buys the
// one thing that must happen afterwards: reading back who it signed in as,
// so the account has a name instead of a random handle.
func (c *cli) signIn(id int, extra []string) error {
	// extra belongs to the vendor's login, which has options rota has no
	// business knowing about — which region to sign in to, say. Without a
	// vendor's login it belongs to nobody.
	s, err := c.openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	a := s.Find(id)
	if a == nil {
		return fmt.Errorf("%w; see `rota list`", rota.WrapNoAccount(id))
	}
	plan, ok := rota.LoginPlanFor(a, s.Home(a))
	if !ok {
		extra, yes := takeYes(extra)
		if len(extra) > 0 {
			// Not repeated: it may be a credential typed in the wrong place.
			return usageErr("usage: rota login <account-id> [--yes] — account %d signs in through rota, so there is no vendor CLI to pass anything after the id to", id)
		}
		return c.beginFor(s, a, yes)
	}
	// The same claim a run takes. This hands the home to the vendor's own
	// login, which writes a new credential file over whatever is there — so of
	// everything that touches that directory, this is the one certain to
	// destroy what a running CLI is using. Held until the login is over and
	// what it signed in as has been read back.
	release, idle := s.Hold(a)
	if !idle {
		return fmt.Errorf("%w: %s is running; its login would replace the credential file that CLI is using",
			rota.ErrBusy, a)
	}
	defer release()
	if err := os.MkdirAll(s.Home(a), 0o700); err != nil {
		return err
	}
	path, err := exec.LookPath(plan.Bin)
	if err != nil {
		return rota.WrapNoBinary(plan.Bin, err)
	}
	home := s.Home(a)
	// The lock is not rota's to hold while a person reads a browser page.
	_ = s.Release()

	fmt.Fprintf(c.err, "rota: signing %s in, in %s\n", nameOf(a), oneLine(home))
	login := exec.Command(path, append(plan.Args, extra...)...)
	login.Env = rota.Environ(store.HostEnv(), &rota.Command{Env: plan.Env, Drop: plan.Drop})
	login.Stdin, login.Stdout, login.Stderr = os.Stdin, c.out, c.err
	if err := login.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return exitCode(ee.ExitCode())
		}
		return err
	}

	// Take the lock again to write down whose account this now is.
	s2, err := c.openStore()
	if err != nil {
		return err
	}
	defer s2.Close()
	again := s2.Find(id)
	if again == nil {
		return nil // removed while the browser was open; nothing to record
	}
	if err := rota.Adopt(again, home); err != nil {
		return err
	}
	if err := s2.Save(); err != nil {
		return fmt.Errorf("signed in, but the account could not be updated: %w", err)
	}
	fmt.Fprintf(c.err, "rota: %s is signed in\n", nameOf(again))
	return nil
}

// ROTA_TOKEN is this command's variable, so this command is what says an
// agent must not see it: it authorizes running every account on the machine,
// and the child of a run is a coding agent with a shell. Declared here beside
// the flag that reads it, rather than in the SDK, which has no way to know
// what an application calls its own secrets.
func init() { store.HideFromAgents("ROTA_TOKEN") }

// serveUntil is what ends a server: the first interrupt or SIGTERM. A test
// replaces it with a context it cancels itself.
var serveUntil = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// serveGrace is how much longer than one run a shutdown waits for the runs
// in flight. A variable so a test can watch a shutdown run out of time.
var serveGrace = 10 * time.Second

// serve runs the HTTP API and its playground. The token is mandatory: an
// account runner anyone can reach is not something to start by accident.
func (c *cli) serve(args []string) (err error) {
	// Some of serve's words are not a server at all: two print a block to
	// paste into its file, one asks a server already running for a link,
	// three are processes rota starts for itself, three start, stop and ask
	// after the store's daemon, and two hand it to the system's supervisor
	// and take it back. They live under serve because that is
	// what they are about, and they are matched before the flags because
	// none of them is an address.
	if len(args) > 0 {
		switch args[0] {
		case "passwd":
			return c.servePasswd(args[1:])
		case "token":
			return c.serveToken(args[1:])
		case "invite":
			return c.serveInvite(args[1:])
		case "watch":
			return c.serveWatch(args[1:])
		case "claim":
			return c.serveClaim(args[1:])
		case "hold":
			return c.serveHold(args[1:])
		case "start":
			return c.serveStart(args[1:])
		case "stop":
			return c.serveStop(args[1:])
		case "status":
			return c.serveStatus(args[1:])
		case "install":
			return c.serveInstall(args[1:])
		case "uninstall":
			return c.serveUninstall(args[1:])
		}
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		roots multiFlag
		// The token's default is empty rather than ROTA_TOKEN's value: the
		// environment is read below, with everything else, and a default
		// taken from it here would be printed by --help.
		conf      = fs.String("config", "", "the file to read the rest of this from (default: <store dir>/server.toml)")
		prConf    = fs.Bool("print-config", false, "print the configuration this would serve with, and where each value came from, then exit")
		token     = fs.String("token", "", "bearer token every request must carry (default: ROTA_TOKEN)")
		dangerous = fs.Bool("allow-dangerous", false, "permit permission-bypass and full-access options")
		rawFlags  = fs.Bool("allow-raw-flags", false, "let callers pass flags straight to the vendor CLI (this undoes every other gate)")
		timeout   = fs.Duration("timeout", 10*time.Minute, "hard cap on one run")
		conc      = fs.Int("max-concurrent", 8, "how many CLIs may run at once")
		keep      = fs.Duration("refresh-every", 2*time.Minute, "how often to rotate expiring tokens and re-read usage in the background (0 or less turns it off)")
		certFile  = fs.String("tls-cert", "", "TLS certificate; without it the token travels in clear text")
		keyFile   = fs.String("tls-key", "", "TLS private key")
		quiet     = fs.Bool("quiet", false, "log only warnings and errors")
		logFile   = fs.String("log-file", "", "write the log to this absolute path instead of stderr, rotated at 20 MiB")
	)
	fs.Var(&roots, "root", "confine cwd, uploads and extra directories here (repeatable)")

	// The address is positional, so flags may come before or after it.
	var addr string
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprint(c.out, serveUsage)
				fs.SetOutput(c.out)
				fs.PrintDefaults()
				return nil
			}
			return usageErr("%v", keyInFlagErr(err, rest))
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		if addr != "" {
			if err := keyInArgs(addr, rest[0]); err != nil {
				return err
			}
			return usageErr("serve takes one address, got %q and %q", addr, rest[0])
		}
		addr, rest = rest[0], rest[1:]
	}
	// Which flags were written, not which have a value: a flag beats the
	// file only when somebody typed it, and a flag's own default is just
	// another way of saying the default.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })

	cfg, err := serverConfig(*conf)
	if err != nil {
		return err
	}
	if addr != "" {
		cfg.Server.Listen, cfg.From["server.listen"] = addr, "argument"
	}
	set := func(name, key string, apply func()) {
		if !given[name] {
			return
		}
		apply()
		cfg.From[key] = "flag --" + name
	}
	set("quiet", "server.quiet", func() { cfg.Server.Quiet = *quiet })
	set("log-file", "server.log_file", func() { cfg.Server.LogFile = *logFile })
	set("tls-cert", "tls.cert", func() { cfg.TLS.Cert = *certFile })
	set("tls-key", "tls.key", func() { cfg.TLS.Key = *keyFile })
	set("allow-dangerous", "runs.allow_dangerous", func() { cfg.Runs.AllowDangerous = *dangerous })
	set("allow-raw-flags", "runs.allow_raw_flags", func() { cfg.Runs.AllowRawFlags = *rawFlags })
	set("timeout", "runs.timeout", func() { cfg.Runs.Timeout = *timeout })
	set("max-concurrent", "runs.max_concurrent", func() { cfg.Runs.MaxConcurrent = *conc })
	set("refresh-every", "runs.refresh_every", func() { cfg.Runs.RefreshEvery = *keep })
	set("root", "runs.roots", func() { cfg.Runs.Roots = roots })

	// The environment and the file are the configuration's to read; only
	// this command knows what was typed, so only it can let a flag win.
	tok, from, err := cfg.Token()
	if err != nil {
		return usageErr("%v", err)
	}
	if given["token"] {
		tok, from = *token, "flag --token"
	}
	if tok != "" {
		cfg.From["auth.token"] = from
	}
	if *prConf {
		return cfg.Print(c.out, tok)
	}
	if tok == "" {
		return usageErr("serve needs --token=... (or ROTA_TOKEN in the environment)")
	}
	// A pair half given on the command line is the mistake it always was,
	// and is still refused in the words that were typed; a pair the file
	// half gives is refused below, in the file's words.
	if (cfg.TLS.Cert == "" || cfg.TLS.Key == "") && given["tls-cert"] != given["tls-key"] {
		return usageErr("--tls-cert and --tls-key go together")
	}
	// Where there is no SSH server that is the one thing to say, before
	// what else the file would need for one, and before serving anything.
	if cfg.SSH.Enabled && !pty.Supported {
		return usageErr("%v", sshwireNotHere)
	}
	opts, listener, err := cfg.Serve()
	if err != nil {
		return usageErr("%v", err)
	}
	if cfg.SSH.Enabled && !opts.Routes.Terminal {
		return usageErr("[ssh] enabled needs [routes] terminal in rota serve: SSH reaches the terminals and nothing else; rota serve start serves held sessions without it")
	}
	// Everything the server says from here on goes to out, through say for
	// its own plain lines: stderr, exactly as it always was, or the log
	// file, and then nothing reaches the terminal. In the file each plain
	// line is dated, as slog's are, so a restart in a log that is appended
	// to can be told from the one before it. Everything that went wrong
	// before this point is refused on stderr, there being no log yet to put
	// it in. Either way a control character in a plain line, which the error
	// it ends with may carry from a path or a reply, is a space (see
	// printable).
	var out io.Writer = c.err
	say := func(line string) { fmt.Fprintln(c.err, printable(line)) }
	if path := cfg.Server.LogFile; path != "" {
		// Not err: the deferred write below must see what serve returns.
		lf, openErr := openLogFile(path, c.err)
		if openErr != nil {
			return openErr
		}
		defer lf.Close()
		out = lf
		say = func(line string) {
			// The blank line before "shutting down" is for a terminal
			// that has just echoed ^C, and a file has none.
			fmt.Fprintf(lf, "%s %s\n", time.Now().Format(time.RFC3339), strings.TrimLeft(printable(line), "\n"))
		}
		// A server that will not start, or stops on its own, is never
		// silent: the reason goes into the log here, and report prints it
		// on stderr as it does for every command — unless the log has had
		// to go to stderr itself, where it would then be said twice.
		defer func() {
			if err != nil && lf.onFile() {
				say("error: " + unsecret(err.Error()))
			}
		}()
	}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level(cfg.Server.Quiet)}))
	opts.Token, opts.Log = tok, logger
	// The pair is read before anything starts, so a server that cannot
	// answer with it is one that did not start.
	var pair tls.Certificate
	if listener.Cert != "" {
		if pair, err = tlsPair(listener.Cert, listener.Key); err != nil {
			return fmt.Errorf("tls: %w", err)
		}
	}
	srv, err := api.New(opts)
	if err != nil {
		return err
	}
	scheme := "http"
	if listener.Cert != "" {
		scheme = "https"
	}
	say(fmt.Sprintf("rota %s serving on %s://%s", wire.Version, scheme, listener.Addr))
	if given["token"] {
		// The process table is readable by every local process, and the
		// agents this server starts are local processes with a shell.
		say("warning: --token is visible to every process on this machine; put it in ROTA_TOKEN instead")
	}
	for _, note := range serveNotes(&opts, listener, false) {
		say(note)
	}
	for _, note := range eventNotes(cfg) {
		say(note)
	}
	// The SSH server, where the file turns it on, reaches this server's own
	// terminals, and goes before them on the way out: each attach over it
	// is told the server is stopping, and says so.
	var sshSrv *sshd.Server
	sshErrs := make(chan error, 1)
	if cfg.SSH.Enabled {
		if sshSrv, err = sshwireServe(cfg, opts.Dir, srv, logger); err != nil {
			srv.Stop()
			return err
		}
		defer sshSrv.Close()
		go func() { sshErrs <- sshSrv.Serve() }()
		say(fmt.Sprintf("rota %s serving ssh on %s (host key %s)", wire.Version, sshSrv.Addr(), sshSrv.Fingerprint()))
	}
	server := newHTTPServer(listener.Addr, srv.Handler(), logger)
	if listener.Cert != "" {
		server.TLSConfig.Certificates = []tls.Certificate{pair}
	}

	// Shut down on the first signal and wait for work in flight; a second
	// signal stops waiting, for whoever is in a hurry.
	ctx, stop := serveUntil()
	defer stop()
	errs := make(chan error, 1)
	go func() {
		if listener.Cert != "" {
			errs <- server.ListenAndServeTLS("", "")
			return
		}
		errs <- server.ListenAndServe()
	}()
	select {
	case err := <-errs:
		if errors.Is(err, nethttp.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-sshErrs:
		// Serve ends by itself only when its listener fails under it. The
		// SSH server is then gone, and so is this server, saying why, as
		// it does for its port. SSH is closed before the server stops, as on
		// every other way out, so an attach still over it ends with its line.
		_ = server.Close()
		sshSrv.Close()
		srv.Stop()
		if err == nil {
			err = errors.New("its listener closed")
		}
		return fmt.Errorf("the SSH server stopped: %w", err)
	case <-ctx.Done():
		stop()
		say("\nrota: shutting down; waiting for runs in flight (interrupt again to stop now)")
		shutdown, cancel := context.WithTimeout(context.Background(), opts.Timeout+serveGrace)
		defer cancel()
		// No sweep starts while the runs in flight are waited for.
		srv.StopRefreshing()
		if sshSrv != nil {
			sshSrv.Close()
		}
		err := server.Shutdown(shutdown)
		// Shutdown waits for handlers but cannot cancel them, and each
		// vendor CLI is in its own process group. Stop ends the runs, so
		// nothing is left behind still spending.
		srv.Stop()
		if err != nil {
			return fmt.Errorf("shutting down: %w", err)
		}
		return nil
	}
}

// serveNotes is what a server says about how it was configured, once, as it
// starts listening on a port: every warning about who can reach it and what
// they may do, and every group of routes that is off. Foreground serve says
// these on stderr, after the --token warning only it can give; a daemon
// that opens a port puts them in its log, naming the file's keys where
// foreground serve names its flags, since a daemon has no such flags.
func serveNotes(opts *api.Options, listener api.Listener, daemon bool) []string {
	named := func(flag, key string) string {
		if daemon {
			return key
		}
		return flag
	}
	var out []string
	if len(opts.Roots) == 0 {
		out = append(out, "warning: no "+named("--root given", "runs.roots set")+", so a caller may name any directory on this machine")
	}
	loopback := strings.HasPrefix(listener.Addr, "127.0.0.1") || strings.HasPrefix(listener.Addr, "localhost")
	if listener.Cert == "" && !loopback {
		out = append(out, "warning: no TLS off the loopback address; the bearer token travels in clear text")
		if len(opts.Users) > 0 {
			// A password is worse than a token in the clear: it is typed
			// again elsewhere, and it is the one credential rota cannot
			// replace for whoever chose it.
			out = append(out, "warning: [[users]] are configured without TLS; every password typed on the page travels in clear text too")
		}
	}
	if opts.AllowDangerous {
		out = append(out, "warning: "+named("--allow-dangerous", "runs.allow_dangerous")+" is on; callers may bypass every permission check")
	}
	if opts.AllowRawFlags {
		out = append(out, "warning: "+named("--allow-raw-flags", "runs.allow_raw_flags")+" is on; a caller can pass any vendor flag, which undoes "+
			named("--root", "runs.roots")+" and "+named("--allow-dangerous", "runs.allow_dangerous"))
	}
	if !opts.Routes.Playground {
		out = append(out, "routes: the playground and the version at / are off")
	}
	if !opts.Routes.WebSocket {
		out = append(out, "routes: the WebSocket routes are off; a run that stays open is reached over the API instead")
	}
	if !opts.Routes.Health {
		out = append(out, "routes: /v1/health is off; nothing here answers without a credential")
	}
	if !opts.Routes.API {
		out = append(out, "routes: the API is off, so this server answers nothing")
	}
	return out
}

// newHTTPServer is an HTTP server with serve's limits, for every listener
// the API is served on: foreground serve's port, a daemon's port and its
// control socket. A slow client must not be able to hold a connection open
// for ever. There is no write deadline: a streamed run legitimately takes as
// long as the run does, and the run has its own timeout. The TLS floor
// matters only where it is served with TLS, which a unix socket never is.
func newHTTPServer(addr string, h nethttp.Handler, log *slog.Logger) *nethttp.Server {
	return &nethttp.Server{
		Addr:              addr,
		Handler:           h,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// tlsFileMax bounds what is read of tls.cert and tls.key: a certificate
// chain and its key are a few kilobytes, and one mebibyte is room for a long
// chain.
const tlsFileMax = 1 << 20

// tlsPair reads the certificate pair a server answers with, each file as
// every file a server's configuration names is read (owner.ReadPlain): a
// FIFO or a device at either path is refused at once, rather than holding
// the start up for ever as tls.LoadX509KeyPair's plain read would.
func tlsPair(cert, key string) (tls.Certificate, error) {
	certPEM, _, err := owner.ReadPlain(cert, tlsFileMax)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM, _, err := owner.ReadPlain(key, tlsFileMax)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// serverConfig reads the file a server is configured by. The default one is
// allowed not to exist — a server with no file is the server rota has always
// been — but a file somebody named has to be there, or naming it was a typo
// nobody would ever be told about.
func serverConfig(named string) (*api.Config, error) {
	if named != "" {
		return api.LoadConfig(named)
	}
	dir, err := store.DefaultDir()
	if err != nil {
		return api.DefaultConfig(), nil
	}
	path := filepath.Join(dir, api.ConfigName)
	if _, err := os.Stat(path); err != nil {
		return api.DefaultConfig(), nil
	}
	return api.LoadConfig(path)
}

// level is how much the server says about itself.
func level(quiet bool) slog.Level {
	if quiet {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// multiFlag collects a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// place renders an account's position in the rotation; an account left out
// of it shows a dash rather than a zero, which would read as "first".
func place(a *rota.Account) string {
	if !rotation.InQueue(a) {
		return "-"
	}
	return strconv.Itoa(a.Order)
}

// nameOf is how a line rota prints names an account, "claude/a@x", with
// each control character in it, the newline too, a space (see oneLine): an
// account with no --label is named by the email its provider gave, which
// may carry anything. JSON, a run's record and what a server is told take
// the label as it is.
func nameOf(a *rota.Account) string { return oneLine(a.String()) }

// labelOf is an account's label alone, cleaned as nameOf cleans it.
func labelOf(a *rota.Account) string { return oneLine(a.Label()) }

// checkedAgo says how old a quota reading is. An unmetered provider has no
// limits to read, so "never checked" would misreport a fact rather than a gap.
func checkedAgo(a *rota.Account) string {
	v := wire.Describe(a)
	v.Threshold = rotation.Cutoff(a)
	switch {
	case !v.Metered:
		return "n/a"
	case v.CheckedAgo == "":
		return "never"
	}
	return v.CheckedAgo
}

// headline renders the one usage number the rotation judges an account by.
func headline(a *rota.Account) string {
	if a.APIKey() {
		return apiKeyUsage
	}
	if !rota.Metered(a.Provider) {
		return "n/a"
	}
	if a.QuotaAt == 0 {
		return "?"
	}
	return fmt.Sprintf("%.0f%%", a.Percent())
}

// apiKeyUsage is what USAGE says of an account on an API key: it is paid per
// token and has no limits to read, so it has no percentage either, and the
// rotation treats it as unmetered.
const apiKeyUsage = "api key"

// usageLines is an account's USAGE cell, one line per window.
func usageLines(a *rota.Account) []string {
	if a.APIKey() {
		return []string{apiKeyUsage}
	}
	return windows(a.Quota)
}

// windows renders a quota one line per window, most important first. A
// quota with nothing in it is one line saying so, so a row always has
// something to put in the column.
func windows(q *rota.Quota) []string {
	if q == nil || len(q.Windows) == 0 {
		return []string{"-"}
	}
	lines := make([]string, 0, len(q.Windows))
	for _, w := range q.Windows {
		s := fmt.Sprintf("%s %.0f%%", w.Name, w.Percent)
		if in := wire.Countdown(w.ResetsAt); in != "" {
			s += " (" + in + ")"
		}
		lines = append(lines, s)
	}
	return lines
}
