// Package claudecode is what rota does to a Claude Code configuration
// directory that is not reading or writing a file in it: finding and
// removing the macOS keychain item that holds its login — and the sealed
// overflow items Claude Code may keep beside it — and stopping its daemon.
//
// Both are other programs — /usr/bin/security and claude itself — so both
// are reached through a function variable, and every test in the module
// that could reach them replaces it. The real runners also run nothing
// inside a test binary — the keychain answers that it holds no item, and
// stopping a daemon fails — so a test that forgot to stand in for them, or a
// test of a program built on rota, which cannot reach this package at all,
// never reads a real keychain or stops a real daemon: those are a person's
// login and a person's background work, and no test is worth either.
package claudecode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Security runs /usr/bin/security with these arguments and reports what it
// printed and how it exited. A variable so tests stand in for the keychain.
var Security = runSecurity

// StopDaemon stops the Claude Code daemon of one configuration directory,
// and with it the background sessions it hosts, by running
// `claude daemon stop --any` with the given environment. It is bounded by
// ctx. A variable so tests stand in for Claude Code.
var StopDaemon = runDaemonStop

// Unreachable is an address no request reaches: what a test binary points
// the provider's endpoints at until a test installs a fake, so a call nobody
// stood in for fails here instead of reaching the real service with a test's
// made-up token.
const Unreachable = "http://127.0.0.1:1/unreachable"

// StandIn replaces both runners with ones that touch nothing: the keychain
// holds no item, and stopping a daemon fails. Every TestMain that can reach
// a claude launch calls it, and a test that wants more installs its own.
func StandIn() {
	Security = func(context.Context, ...string) ([]byte, int, error) { return nil, Absent, nil }
	StopDaemon = func(context.Context, string, []string) error {
		return errors.New("this test did not stand in for stopping a daemon")
	}
}

// errInTest is what the real runners answer inside a test binary.
var errInTest = errors.New("refusing to run a real program against real state from a test binary; replace the runner")

func inTest() bool { return testing.Testing() }

// Absent is the exit status security gives when no such item exists.
const Absent = 44

// ServicePrefix begins every keychain item Claude Code keeps a login in.
const ServicePrefix = "Claude Code-credentials-"

// Service is the keychain item name Claude Code uses for a configuration
// directory: the prefix and the first eight hex digits of the sha256 of the
// directory exactly as CLAUDE_CONFIG_DIR exports it, after Unicode NFC
// normalisation. ok is false for a directory that is not pure ASCII,
// because normalising it would take tables the standard library does not
// have, and a wrong name is worse than none: it would be a different item.
func Service(dir string) (name string, ok bool) {
	for i := 0; i < len(dir); i++ {
		if dir[i] >= 0x80 {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(dir))
	return ServicePrefix + hex.EncodeToString(sum[:])[:8], true
}

var plainUser = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// Account is the keychain account Claude Code files the item under: $USER
// when it is a plain name, else the operating system's name for this user,
// else a fixed word.
func Account() string {
	if u := os.Getenv("USER"); plainUser.MatchString(u) {
		return u
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "claude-code-user"
}

// Read returns the keychain item's content — Claude Code's credential store
// as JSON — and whether there is one.
func Read(ctx context.Context, service string) ([]byte, bool, error) {
	out, code, err := Security(ctx, "find-generic-password", "-a", Account(), "-w", "-s", service)
	switch {
	case err != nil:
		return nil, false, err
	case code == Absent:
		return nil, false, nil
	case code != 0:
		return nil, false, &ExitError{Op: "find-generic-password", Code: code}
	}
	// security prints the secret followed by one newline, which is not part
	// of it.
	if n := len(out); n > 0 && out[n-1] == '\n' {
		out = out[:n-1]
	}
	return out, true, nil
}

// Delete removes the keychain item. An item that is not there is already
// deleted.
func Delete(ctx context.Context, service string) error {
	_, code, err := Security(ctx, "delete-generic-password", "-a", Account(), "-s", service)
	switch {
	case err != nil:
		return err
	case code != 0 && code != Absent:
		return &ExitError{Op: "delete-generic-password", Code: code}
	}
	return nil
}

// Overflow names the two items Claude Code seals sections of a home's item
// into when the item would grow past what one write through security takes,
// alternating between them: the item's own name with -overflow-a and
// -overflow-b after it.
func Overflow(service string) [2]string {
	return [2]string{service + "-overflow-a", service + "-overflow-b"}
}

// DeleteSealed removes the keychain item and then both overflow slots, in the
// order Claude Code's own delete takes: the item first, so nothing is left
// pointing at a slot that has gone. An item or slot that is not there is
// already deleted. When the item would not go, nothing else is tried and the
// error is the item's; when the item went and a slot would not, every slot is
// still tried and the error is an *OverflowError for each slot left, joined.
func DeleteSealed(ctx context.Context, service string) error {
	if err := Delete(ctx, service); err != nil {
		return err
	}
	var left []error
	for _, slot := range Overflow(service) {
		if err := Delete(ctx, slot); err != nil {
			left = append(left, &OverflowError{Service: slot, Err: err})
		}
	}
	return errors.Join(left...)
}

// OverflowError is an overflow slot that could not be deleted once the item
// itself had gone: the login is out of the keychain, and what is left is sealed
// with a key that went with the item.
type OverflowError struct {
	Service string
	Err     error
}

func (e *OverflowError) Error() string {
	return "the sealed keychain item " + strconv.Quote(e.Service) + " could not be removed: " + e.Err.Error()
}

func (e *OverflowError) Unwrap() error { return e.Err }

// A home's keychain item that carries Claude Code's pointer to an overflow slot
// cannot be written over by rota without loss: rota writes no keychain item, so
// its login goes into the file and the item goes, and the slots with it, since
// nothing can open them once the item that holds their key has gone. What was
// sealed there (MCP server sign-ins, plugin secrets) is then for signing in
// again inside Claude Code. Only the person's own word lets that happen, given
// when they begin the sign-in that would: the command that asks them says so on
// the context it begins the sign-in with (AskSealed, LetSealedGo), and the store
// keeps that word with the login it parks.

type sealedWord int

const (
	sealedAsk sealedWord = iota + 1
	sealedYes
)

type sealedKey struct{}

// AskSealed is ctx with the word that a sign-in begun on it for an account
// whose home's item is sealed is to be refused before it begins, with a
// *SealedError, so that the caller can ask the person first.
func AskSealed(ctx context.Context) context.Context {
	return context.WithValue(ctx, sealedKey{}, sealedAsk)
}

// LetSealedGo is ctx with the person's word that the sign-in begun on it may
// take the home's sealed item away, slots and all, once its login is written.
func LetSealedGo(ctx context.Context) context.Context {
	return context.WithValue(ctx, sealedKey{}, sealedYes)
}

// SealedWord reports which of those ctx carries. A context that carries
// neither, a caller that was never asked, never lets a sealed item go.
func SealedWord(ctx context.Context) (ask, yes bool) {
	w, _ := ctx.Value(sealedKey{}).(sealedWord)
	return w == sealedAsk, w == sealedYes
}

type onlyAskKey struct{}

// ErrNotBegun is a sign-in begun on a context from OnlyAsk that would have
// begun: nothing refused it, and nothing was begun or parked.
var ErrNotBegun = errors.New("the sign-in was only asked about, and not begun")

// OnlyAsk is ctx with the word that a sign-in begun on it is to stop just
// before it would begin, once everything that refuses it before it begins
// (the sealed question above all) has had its say: ErrNotBegun when nothing
// did. A command that has more to ask a person (where a page listens) asks
// it after the sealed question, and before anything is parked.
func OnlyAsk(ctx context.Context) context.Context {
	return context.WithValue(ctx, onlyAskKey{}, true)
}

// OnlyAsking reports whether ctx carries OnlyAsk's word.
func OnlyAsking(ctx context.Context) bool {
	only, _ := ctx.Value(onlyAskKey{}).(bool)
	return only
}

// SealedCost is what writing rota's login into account %d's home costs while
// its keychain item is sealed, said before anything is written.
const SealedCost = "Claude Code keeps part of the credential store in account %[1]d's home in a second, sealed keychain item, " +
	"which rota does not open; writing rota's login there takes that item away, and the MCP server sign-ins and " +
	"plugin secrets kept in it must then be signed in again inside Claude Code. " +
	"/login inside Claude Code in that home (`rota run %[1]d`, then /login) signs it in again and keeps them"

// SealedError is a sign-in refused before it began, on a context from
// AskSealed, because writing its login would take a sealed item away.
type SealedError struct {
	// Account is the account the sign-in was for.
	Account int
	// Kind is the verdict errors.Is finds through the error.
	Kind error
}

func (e *SealedError) Error() string { return fmt.Sprintf(SealedCost, e.Account) }

func (e *SealedError) Unwrap() error { return e.Kind }

// ExitError is security refusing in a way that is not "no such item".
type ExitError struct {
	Op   string
	Code int
}

func (e *ExitError) Error() string {
	return "security " + e.Op + " exited with status " + strconv.Itoa(e.Code)
}

// runDaemonStop is StopDaemon for real. Its output is kept only to explain
// a failure: whatever Claude Code printed is the one account of why.
func runDaemonStop(ctx context.Context, home string, env []string) error {
	if inTest() {
		return errInTest
	}
	path, err := exec.LookPath("claude")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, "daemon", "stop", "--any")
	cmd.Env = env
	cmd.Dir = home
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}
