package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/professor93/rota/internal/claudecode"
	"github.com/professor93/rota/internal/proc"
	rota "github.com/professor93/rota/lib"
)

// A claude account keeps a login of its own in its home: Claude Code's own
// credential store there holds the access token and the refresh token, and
// Claude Code refreshes it by itself, sharing it between every process it
// runs in that home — each window, its daemon, the background sessions the
// daemon hosts. lib says how (lib/claudehome.go); this file is the part that
// needs to know what is running, which lib cannot see.
//
// The rule it keeps is one owner per login. While any Claude Code process is
// alive in a home, that home owns the login: rota reads the store there and
// launches on what it finds, and does not write the store, refresh the
// login, or rewrite the home's .claude.json. Two refreshers of one login is
// how a lineage dies — the provider revokes a refresh token the moment it
// issues the next one, and may revoke the whole login when one it already
// replaced is presented again — and Claude Code already is one. When nothing
// is alive, rota may refresh, and a refresh is followed at once, after the
// store is saved, by writing the new login into the home, so nothing ever
// starts there on a spent token.
//
// After reading the home rota knows one of four things about it: it holds
// the account's current login (in sync); it holds nothing usable (empty);
// it holds a login the account has since replaced (behind); or it holds
// something rota cannot place — a login somebody made inside Claude Code
// that could not be confirmed yet, a store that could not be read while
// something runs there, or no login at all where the account's own was and
// Claude Code still runs. That last one is the hold, and in it rota
// refreshes nothing, writes nothing and stops nothing: whatever is in the
// home is used as it is, because Claude Code starting there is what makes it
// confirmable again, and presenting the account's own refresh token might
// present one that login already replaced.
//
// Two exceptions to the rule, because the rule alone deadlocks. rota is the
// owner of the login for the length of each one, and holds Claude Code's own
// refresh lock throughout, so one owner at a time still holds (see mend).
//
// The first is a stranded home. Claude Code's daemon refreshes the login every
// eight hours or so, and now and then the refresh fails. When the access token
// has run out by then the daemon writes auth_required into
// daemon-auth-status.json and the sessions it hosts say "Login expired · Please
// run /login". It goes on retrying every thirty seconds, without logging a
// failure, while rota, seeing something alive, waits for it to go away. The login
// is alive all that time. So a home that is stranded (see stranded) may be
// refreshed although it is alive, whatever else runs there: a window has had its
// chance by then, and an open one is exactly what kept such a home stuck for
// days. The login is written into the store under whatever is running. rota
// expects Claude Code to read it from there, as its re-check of the store
// suggests it does; no live daemon has been seen to recover that way yet.
//
// The second is a blanked store. When a refresh of its own comes back refused
// Claude Code empties the login in its store, keeping everything else, and marks
// the token dead in that process. An account whose current login that was, and
// which is not dead and holds its own refresh token, presents that token once
// before it is called dead, whether the home is alive or quiet. Nothing in the
// home is at risk, because the home holds no login any more. On success the
// login is written in and live processes can find it; on a refusal the account
// is dead and says why; on a transient failure it stays alive, says so, and the
// next look tries again. This does not break the rule below. Blanking is Claude
// Code's verdict and not the provider's word to rota, and it has been measured
// not to be final: a daemon reporting "no token found" for days on a login whose
// refresh then worked for rota at once. A blanked login that is not the
// account's current one is no such case: the home simply holds nothing usable.
//
// Both exceptions present rota's own copy of the refresh token, so both present
// it only when a look found the home holding exactly that token a moment before
// the look that first found the home blanked or stranded (see newest), and the
// home shows no later login of the same lineage. Claude Code's daemon refreshes
// on its own around each token's expiry, every eight hours or so, and each
// refresh nobody saw spends rota's copy; presenting a spent one revokes the
// whole lineage, under whoever still holds its newest token. A copy seen that
// recently is current unless such a refresh fell in between, which is the one
// case this lets through. Any other copy is not presented, and the account is
// dead.
//
// A refresh token the provider refused is never presented again. An account
// whose token was refused is dead, and a dead account is never refreshed
// anywhere; it comes back only by a fresh login — `rota login`, or /login
// inside one of its windows, which rota confirms and takes. The process keeps
// the refusal too, until a save gets it to the disk (see spentTokens).
//
// Every write that deletes the keychain item reads it again first and leaves
// it alone if it is not what rota read: /login writes it without the refresh
// lock, and a fresh login is the next look's to take.
//
// From the moment the provider answers a refresh of rota's, the home's login is
// spent, so the write that follows is owed until it is done, and owing it is on
// disk with the token: a write that fails is an error naming the account, and the
// next look finishes it with no other refresh (see owesWrite).
//
// Only the homes rota makes for its accounts hold a login of rota's. An
// account told a configuration directory of the person's choosing runs on a
// token in its environment, as every claude account did before: in that
// directory rota reads no credential store and writes none, stops no daemon
// and removes nothing.

// Names inside a Claude Code configuration directory that rota reads to
// tell whether anything is alive there, and the credential store it writes.
const (
	claudeCredentials = ".credentials.json"
	claudeDaemonLock  = "daemon.lock"
	claudeDaemonAuth  = "daemon-auth-status.json"
	claudeRefreshLock = ".oauth_refresh.lock"
	claudeSessionsDir = "sessions"
)

// routeKey is where an account remembers which route its last launch in its
// home took, so the next launch can tell when the home's daemon was started
// on the other one. seedOwedKey is where it remembers that its home is owed the
// login rota refreshed (see owesWrite). homeSyncedKey is when a look last found
// the home's credential store holding exactly the account's refresh token, and
// homeSyncedFPKey that token's fingerprint; homeLostKey is when a look first
// found the account's current login gone from the home since — blanked there,
// or behind a blanked keychain item — the times in decimal milliseconds (see
// newest). seedFPKey is the fingerprint of the login rota last wrote into the
// home's file on a platform with a keychain (see dropSeed). inItemKey is where
// it remembers that the home's login was last found in its macOS keychain item
// (see adopt), and refusedGrantKey is lib's record of a login in the home the
// provider said is somebody else's (rota.NewLogin.Refuse). All of them belong
// to the home, and are forgotten when the account is given another (MoveHome).
const (
	routeKey        = "route"
	routeStored     = "stored"
	routeEnv        = "env"
	seedOwedKey     = "seed_owed"
	homeSyncedKey   = "home_synced_at"
	homeSyncedFPKey = "home_synced_fp"
	homeLostKey     = "home_lost_at"
	seedFPKey       = "seed_fp"
	inItemKey       = "login_in_item"
	refusedGrantKey = "refused_grant"
)

// leadMissedKey is where an account keeps the fingerprint of the refresh token of
// a lead that got no answer, or could not be sent — a provider that does not
// answer or answers with an error instead of a token, a network that is down (see
// lead) — so that no later launch leads on that token again. It
// belongs to the token, not the home, and means nothing once the token is
// another.
const leadMissedKey = "lead_missed"

// syncedAgain is how old the record of the last look in sync may grow before a
// look in sync writes it again: so the store is not saved at every look, at the
// cost of counting from up to this long before.
const syncedAgain = time.Minute

// olderCopy is why an account is dead whose home was blanked or stranded while
// rota could not show its own copy of the login is the newest the home held.
const olderCopy = "Claude Code's refresh was refused and rota's copy is older than the home's last look, " +
	"so rota did not present it; rota login %d makes a new login"

// How long the things this file waits for may take. Variables so a test
// need not wait for real.
var (
	daemonStopTimeout = 15 * time.Second
	keychainTimeout   = 10 * time.Second
	removalWait       = 5 * time.Second
	removalPoll       = 200 * time.Millisecond
	// unreadablePause is how long a quiet home's unreadable store is given
	// before it is read once more and, still unreadable, taken for empty: a
	// writer that was just finishing has finished.
	unreadablePause = 300 * time.Millisecond
	// strandedGrace is how long past its real expiry a token must be before a
	// daemon that gave up on it is taken at its word: long enough that a
	// daemon still able to refresh has done so.
	strandedGrace = 10 * time.Minute
	// tokenLife is how long an access token lasts, about: a status file older
	// than that, counted back from the expiry, was written about an earlier
	// token and says nothing about this one.
	tokenLife = 8 * time.Hour
	// refreshLockStale is how long Claude Code's refresh lock may go untouched
	// before Claude Code itself takes it for a dead holder's, and
	// refreshLockBeat how often a holder touches it to say it is not: the
	// numbers Claude Code gives its own lock.
	refreshLockStale = time.Minute
	refreshLockBeat  = 5 * time.Second
	// seedTries is how many times one write of a login into a home is tried, and
	// seedPause how long it gives the disk between tries. Once the keychain item
	// is gone there is no other copy of what stood beside the login.
	seedTries = 3
	seedPause = 100 * time.Millisecond
	// launchLead is how long before its access token expires a launch into a
	// quiet home refreshes the login first (see lead); 0 is never. Half an
	// hour: six times Claude Code's own five-minute window, so a run started
	// inside it — a burst of headless runs above all — does not meet that
	// window before it ends, and a sixteenth of the eight hours a token lasts,
	// which is all a lead can give up of one.
	launchLead = 30 * time.Minute
)

// lockTaken, when a test sets it, runs once lockAndRead holds Claude Code's
// refresh lock and before it reads the home under it: whatever Claude Code may do
// in that moment, in a home on the file as much as on the keychain. nil otherwise.
var lockTaken func(home string)

// errKeychain marks a keychain that could not be read, which is not the
// same as one that holds no item.
var errKeychain = errors.New("the keychain could not be read")

// errItemChanged marks a keychain item that changed between rota reading it and
// deleting it to write the login: /login writes the item without Claude Code's
// refresh lock, and a fresh login there is not rota's to delete.
var errItemChanged = errors.New("the keychain item changed while rota was writing the login, so it was left alone and nothing was written")

// errLockHeld marks Claude Code's refresh lock held by somebody else, which is
// Claude Code refreshing the login in the home right now. To a look that is
// nothing to report and says nothing about the account, and the next look tries
// again (unlessHeld); a run that needed the refreshed token is told to try again
// in a moment (lockHeldBusy).
var errLockHeld = errors.New("Claude Code is refreshing the login in its home right now")

// unlessHeld is err, except that a lock somebody holds is nothing to report.
func unlessHeld(err error) error {
	if errors.Is(err, errLockHeld) {
		return nil
	}
	return err
}

// lockHeldBusy is what a run that needs the account's token refreshed is told
// while Claude Code holds the refresh lock in the home.
func lockHeldBusy(a *rota.Account) error {
	return fmt.Errorf("%w: %s's token has expired, and %w; try again in a moment", rota.ErrBusy, a, errLockHeld)
}

// dropItemAsJudged deletes the home's keychain item, after reading it once more
// and finding it is still what rota judged; an item that has gone needs no delete.
// Once rota has deleted it, the home's login lives in the file (forgetItem).
func (h *claudeHome) dropItemAsJudged(svc string, judged []byte) error {
	ctx, cancel := keychainContext()
	defer cancel()
	now, found, err := readItem(ctx, svc, true)
	switch {
	case err != nil:
		return fmt.Errorf("%w: the item %q: %v", errKeychain, svc, err)
	case !found:
		return nil
	case !bytes.Equal(now, judged):
		return errItemChanged
	}
	if err := h.dropItem(ctx, svc, sealed(now), true); err != nil {
		return err
	}
	h.forgetItem()
	return nil
}

/* ---------------------------------------------------------- the sealed item --- */

// On macOS Claude Code may keep part of a home's credential store out of the
// keychain item rota reads. When the item would grow past what one write
// through security takes, it moves the largest sections — MCP server sign-ins
// and their configuration, plugin secrets, other grants of its own, and the
// login itself when the store holds a section scoped to an organisation — into
// a second item (claudecode.Overflow), sealed with a key only the first item
// holds, and leaves a pointer to it there under keychainOverflow. rota does
// not open that second item.
//
// So an item carrying the pointer is sealed, and rota keeps to what it can see:
//   - With no login in it, the login is sealed away, and the home is in the
//     hold (sealedHold): rota refreshes, writes and deletes nothing there, and a
//     launch joins the home as it is, where Claude Code signs the account in
//     itself.
//   - With the login in it, rota refreshes nothing on routine work (renewable,
//     leading): a listing and the server's sweeps keep the last reading, and a
//     run joins the home, where Claude Code refreshes under its own lock.
//   - Anything that would write a login into the file there or take the item
//     away — a sign-in owed, a rescue, a write left owed, a file in front of the
//     item, a blanked item — would take the slots too, since rota writes no
//     keychain item and nothing opens a slot once the item holding its key has
//     gone; what Claude Code sealed there would be lost. So it is not done: the
//     home is in the hold (sealedKept, keepSealed), and the launch says why,
//     naming /login inside Claude Code there, which keeps everything. Where
//     the item holds nothing to sign in with, the launch runs on the account's
//     own token (refreshBesideSealed).
//     Only the person's word lets it go (sealedAgreed): `rota login <id>` says
//     the cost and asks before the sign-in begins, and the word is kept with
//     the login it parks. That login is then written as any login owed is,
//     with no pointer in the file, the item and both overflow slots deleted as
//     Claude Code's own delete takes them, and a line saying they went
//     (dropItem). Nothing else deletes a sealed item while the account stays.
//
// Claude Code's own read (2.1.332) would keep the MCP server sign-ins and
// plugin secrets of a sealed item whose login alone changed, pointer kept byte
// for byte; but that is a write of the keychain item, which rota never makes.
//
// An item without the pointer is none of this, and is handled byte for byte as
// before; so is everything on a platform without a keychain.

// overflowKey is where Claude Code's credential store points at its sealed
// overflow item.
const overflowKey = "keychainOverflow"

// sealed reports whether a credential store carries Claude Code's pointer to a
// sealed overflow item.
func sealed(raw []byte) bool {
	if raw == nil {
		return false
	}
	var store struct {
		Overflow jsontext.Value `json:"keychainOverflow"`
	}
	return rota.UnmarshalLenient(raw, &store) == nil && len(store.Overflow) > 0 && string(store.Overflow) != "null"
}

// sealedAway reports whether a keychain item is sealed and holds no login
// rota can read: Claude Code has sealed the login itself into the overflow.
func sealedAway(item []byte) bool {
	if !sealed(item) {
		return false
	}
	_, ok := storedLogin(item)
	return !ok
}

// signedInKey is where an account keeps the fingerprint of the login rota
// itself signed it in on, or gave it with a new home, until that login is
// written into the home (seed): what owedLogin asks for. It is the store's own.
const signedInKey = "signed_in"

// signedIn records that rota has just signed the account in on its current
// login, or given it a new home: the home holds none of it (Staged "-"), and
// the next write puts it in, over a sealed item too (see sealed). Only a home
// with a keychain item can be sealed, so only such a home is marked.
func (s *Store) signedIn(a *rota.Account) {
	a.StagedSuperseded()
	delete(a.Extra, sealedAgreedKey) // a word given for another sign-in, or another home
	if keychainKept && s.loginInHome(a) {
		setExtra(a, signedInKey, fingerprint(a.Token.Refresh))
	}
}

// owedLogin reports whether the home is owed the very login rota signed the
// account in on (signedIn), and has not got it yet. Staged "-" alone is not
// enough: adoption records it too, for a store it found no login in, which is
// how a home whose login Claude Code sealed away reads to a rota from before
// this one, and that is no reason to write over it.
func owedLogin(a *rota.Account) bool {
	var none rota.Account
	none.StagedSuperseded() // lib's own mark, so this never drifts from it
	fp := a.Extra[signedInKey]
	return a.Staged == none.Staged && fp != "" && fp == fingerprint(a.Token.Refresh)
}

// sealedAgreedKey is where an account keeps the person's word that the login
// rota signed it in on may be written over its home's sealed keychain item,
// taking the item's overflow slots with it: the fingerprint of that login, as
// signedInKey holds it. Only a sign-in begun on that word sets it (FinishLogin),
// and it goes with the write it allowed (seed), or with any later sign-in or
// home (signedIn). It is the store's own.
const sealedAgreedKey = "sealed_agreed"

// sealedAgreed reports whether the person agreed that the login the home is
// owed may go in over its sealed item (see sealed): the home is owed the login
// rota signed the account in on (owedLogin), and the word was given for that
// very sign-in.
func sealedAgreed(a *rota.Account) bool {
	return owedLogin(a) && a.Extra[sealedAgreedKey] == a.Extra[signedInKey]
}

// sealedHold is why a home whose login Claude Code sealed away is in the hold.
const sealedHold = "Claude Code keeps the login in its home in a second, sealed keychain item, which rota does not open, " +
	"and signs the account in itself; " + sealedWayOut

// sealedKept is why a home whose keychain item is sealed is in the hold when
// rota would otherwise write a login there or take the item away (keepSealed).
const sealedKept = "Claude Code keeps MCP server sign-ins and plugin secrets in its home in a second, sealed keychain item, " +
	"which rota does not open and which would go with the login rota writes there, so rota writes nothing there; " +
	sealedWayOut

// sealedWayOut is how out of either hold, the way that keeps everything first:
// Claude Code signing in in its own home writes its own item, overflow and all.
const sealedWayOut = "/login inside Claude Code in its home (`rota run %[1]d`, then /login) signs it in again and keeps " +
	"what is sealed there, and `rota login %[1]d` gives it rota's login instead, saying what that takes and asking first"

// sealedRefused is a launch refused in a home held over its sealed item
// (sealedKept) because the account's own token has expired and may not be
// presented now. The /login way needs Claude Code started there, which this
// very launch is, so it is named with what makes that launch go.
const sealedRefused = "Claude Code keeps MCP server sign-ins and plugin secrets in its home in a second, sealed keychain item, " +
	"which rota does not open and which would go with the login rota writes there, so rota writes nothing there, " +
	"and the account's own token has expired and may not be presented now; a long-lived token (`rota login --long`) " +
	"lets `rota run %[1]d` start Claude Code in its home, where /login signs it in again and keeps what is sealed there, " +
	"and `rota login %[1]d` gives it rota's login instead, saying what that takes and asking first"

// sealedRefusal is that refusal for this look's account.
func (h *claudeHome) sealedRefusal() error {
	return fmt.Errorf("%w: %s: %s", rota.ErrBusy, h.a, fmt.Sprintf(sealedRefused, h.a.ID))
}

// errSealedKept is a write that would take a sealed item away, refused (see
// sealed): the item and its slots are left as they were, and nothing written.
var errSealedKept = errors.New("Claude Code keeps part of the credential store there in a second, sealed keychain item, " +
	"which would go with it, so it was left alone and nothing was written")

// keepSealed puts a home whose keychain item is sealed (see sealed) in the
// hold when rota would otherwise write a login there or take the item away,
// unless the person agreed (sealedAgreed): the item holds a login other than
// the account's current one or a blanked one, a file stands in front of it, or
// the home is owed a write, holds a login rota refreshed away, or is stranded.
// A sealed item holding the account's current login, with nothing owed, is
// left as it is: Claude Code refreshes it there. adopt ends here, whichever way
// it returns. A blanked login is the hold's to say then, not a rescue's.
//
// Held so, the home is usable only while the item holds a login Claude Code
// can still sign in with: not a blanked one (sealedBlank), not one rota has
// refreshed away (spent), and not when the store read was a file in front of
// the item, which Claude Code does not read. Otherwise a launch runs on the
// account's own token instead (see launch, refreshBesideSealed).
func (h *claudeHome) keepSealed() {
	a := h.a
	h.sealedBlank = false
	if h.hold != "" || !sealed(h.item) || sealedAgreed(a) {
		return
	}
	fromItem := h.blankItem == nil && bytes.Equal(h.seen.raw, h.item)
	// A spent home is never StagedCurrent: it holds the login the account's
	// Staged names, which the account has refreshed past.
	if !h.blanked && fromItem && a.StagedCurrent() && a.Extra[seedOwedKey] == "" && !h.stranded() {
		return
	}
	l, ok := storedLogin(h.item)
	h.sealedBlank = h.blanked || (ok && l.Refresh == "")
	if h.sealedBlank || h.spent || !fromItem {
		h.usable = false
	}
	h.hold, h.blanked, h.keptSealed = fmt.Sprintf(sealedKept, a.ID), false, true
}

// ownRun reports whether a launch in a home held over its sealed item runs on
// the account's own token, refreshed for it when it may be
// (refreshBesideSealed): the item's login is blanked, or is one rota has
// refreshed away (spent). A file standing in front of the item leaves the
// home unusable too, but its login is the account's, and is not presented.
func (h *claudeHome) ownRun() bool { return h.keptSealed && (h.sealedBlank || h.spent) }

// refreshBesideSealed makes the account's own token good for a run on it while
// its home is held over a sealed item whose login is blanked or spent
// (ownRun), and writes nothing into the home. Nothing may be alive there,
// before Claude Code's refresh lock is taken or after: Claude Code there could
// hold the token, and with nothing written it would present it again after
// rota, which would revoke the whole login. The token is presented under
// rescue's rule: a copy the home held only when a look saw it there a moment
// before the blank (newest), never one a later login there shows spent
// (superseded), and never past the login's end; a token the home never held
// (rota refreshed past it, or a sign-in since) is the account's alone. It goes
// under the refresh lock with the home read again, as tokenNow's does. A token
// that may not be presented, the lock somebody holds included, is left, and
// the launch refuses with the hold's reason.
func (h *claudeHome) refreshBesideSealed(ctx context.Context) error {
	a := h.a
	if a.Dead || a.LongValid() || !a.Expired() || !h.quiet() {
		return nil
	}
	lock, _, err := h.lockAndRead(ctx, h.refreshPath(false))
	if lock == nil {
		return unlessHeld(err)
	}
	defer lock.release()
	if !h.ownRun() || !h.quiet() || a.Dead || a.LongValid() || !a.Expired() ||
		a.LoginEnded() || h.superseded || (a.StagedCurrent() && !h.newest()) {
		return nil
	}
	hold := h.hold
	h.hold = "" // the hold is about the home, and nothing goes into it
	changed, err := h.refresh(ctx)
	if h.hold == "" {
		h.hold = hold
	}
	if changed {
		if serr := h.s.saveFirmly(); serr != nil {
			return errors.Join(err, fmt.Errorf("refusing to run: store not saved after a token change: %w", serr))
		}
	}
	return err
}

// sealedHome reports whether the account's home has a keychain item rota keeps
// its login beside, and that item is sealed: what writing the login there would
// take away. An item that cannot be read says nothing; the hold, on the look
// that reads it, is the safe side either way.
func (s *Store) sealedHome(a *rota.Account) bool {
	if !keychainKept || !s.loginInHome(a) {
		return false
	}
	svc, ok := claudecode.Service(s.Home(a))
	if !ok {
		return false
	}
	ctx, cancel := keychainContext()
	defer cancel()
	item, found, err := claudecode.Read(ctx, svc)
	return err == nil && found && sealed(item)
}

// unsealed is a credential store without Claude Code's pointer to its sealed
// overflow item, every other entry kept byte for byte: what rota writes into a
// file, where the pointer would point at an item rota is deleting. A store
// without the pointer comes back as it was.
func unsealed(raw []byte) ([]byte, error) {
	if !sealed(raw) {
		return raw, nil
	}
	return withoutMember(raw, overflowKey)
}

// dropItem deletes the home's keychain item, which rota read a moment ago and
// found sealed or not. A sealed item goes with both overflow slots, as Claude
// Code's own delete takes them. While the account stays in the home (staying)
// that is only on the person's word (sealedAgreed), and otherwise nothing is
// deleted (errSealedKept); with it, the person is told that what Claude Code
// sealed there went with it. A slot that would not go is said and not
// returned: the item, which was the point, has gone, and nothing can open the
// slot without it. An item without the pointer goes alone, as ever.
func (h *claudeHome) dropItem(ctx context.Context, svc string, isSealed, staying bool) error {
	if !isSealed {
		return claudecode.Delete(ctx, svc)
	}
	if staying && !sealedAgreed(h.a) {
		return errSealedKept
	}
	err := claudecode.DeleteSealed(ctx, svc)
	var left *claudecode.OverflowError
	if errors.As(err, &left) {
		h.warn(fmt.Sprintf("%s: %s", h.a, strings.ReplaceAll(err.Error(), "\n", "; ")))
	} else if err != nil {
		return err
	}
	if staying {
		h.warn(fmt.Sprintf("%s: Claude Code had sealed part of the credential store in its home into a second keychain item, "+
			"which rota does not open, and it went with the keychain item rota took away; "+
			"MCP server sign-ins and plugin secrets kept there need signing in again inside Claude Code", h.a))
	}
	return nil
}

// readItem reads the home's keychain item. With again, an answer of "no such
// item" is asked once more before anything is decided on it: a read made while
// Claude Code rewrites the item may find none.
func readItem(ctx context.Context, svc string, again bool) ([]byte, bool, error) {
	raw, found, err := claudecode.Read(ctx, svc)
	if err == nil && !found && again {
		raw, found, err = claudecode.Read(ctx, svc)
	}
	return raw, found, err
}

// claudeHome is one look at a claude account's home, for the length of one
// launch, refresh or removal.
type claudeHome struct {
	s    *Store
	a    *rota.Account
	home string
	// others is whether another rota run held the account's claim when the
	// look began. It is asked before this launch takes a claim of its own,
	// which is the only moment the answer means anything: afterwards this
	// launch's own claim is in the way of asking.
	others bool
	// warn is where this look's remarks go: the store's Warn, unless the look
	// runs beside others and must not call it from more than one goroutine.
	warn func(string)
	// warnedPath keeps a remark about the home's path to once per look.
	warnedPath bool
	// hold says why the home holds something rota cannot place, or is ""
	// when it does not; set by adopt. See the comment at the top.
	hold string
	// keptSealed is whether that hold is only that rota would write over a
	// sealed keychain item (keepSealed), which moving the account out of the
	// home does not wait for: the item goes with the move, as ever.
	keptSealed bool
	// sealedBlank is whether that hold is over a sealed item whose login is
	// blanked: a launch then runs on the account's own token (keepSealed).
	sealedBlank bool
	// usable is whether the home's store holds a login Claude Code can sign
	// a new process in with, as adopt last read it.
	usable bool
	// spent is whether the home held, when adopt read it, the very login
	// rota wrote there and has refreshed away since: certainly spent, its
	// successor in the account's hands.
	spent bool
	// blanked is whether Claude Code blanked the account's current login in the
	// home, which adopt then leaves for mend instead of calling the account dead.
	blanked bool
	// blankItem is the keychain item as readStore last found it, when Claude
	// Code blanked it and a file beside it holds a login.
	blankItem []byte
	// passedOver is whether readStore left that file out, because rota could
	// not show it holds the account's current login (judgeFile): the blanked
	// item is then the store, as Claude Code reads it. superseded is whether the
	// file it left out holds a later login of the account's own lineage, which
	// shows rota's copy spent.
	passedOver, superseded bool
	// item is the keychain item as readStore last found it, nil when there was
	// none: what a write that deletes it has judged, and must find still there.
	item []byte
	// rescuing is whether this look is writing the login under the refresh
	// lock, which goes on deciding for the write that follows: once the refresh
	// has answered, the token is good and the home is no longer stranded.
	rescuing bool
	// copyExpires is when the account's own copy truly expires, kept while a
	// rescue has forced its expiry into the past to present it: what judgeFile
	// measures a file against meanwhile, so a value that is only forced for the
	// length of a refresh changes no verdict. 0 the rest of the time.
	copyExpires int64
	// locked is whether this look holds Claude Code's refresh lock, from
	// lockAndRead until the lock is let go: what it reads under that lock is
	// not taken for a read made while somebody else refreshes (refreshing,
	// read), and what it does under it takes no lock of its own (dropSeed).
	locked bool
	// readBack is whether the next look would read a login rota refreshed and
	// wrote into the home back as a rotation, from what the store says on disk
	// before the refresh: the account's current login is what the home holds.
	// Set before a refresh; a login whose save failed goes into the home only
	// then, and is not written over a login rota cannot place.
	readBack bool
	// via names, for the journal, the look that refreshes through this one:
	// list.renew, serve.renew or token.env; "" is a launch's renew.
	via string
	// seen is what readStore last found, for the journal.
	seen homeSeen
}

func (s *Store) claudeHome(a *rota.Account, others bool) *claudeHome {
	return &claudeHome{s: s, a: a, home: s.Home(a), others: others, warn: s.say}
}

// say passes a remark to Warn, when there is a Warn to pass it to.
func (s *Store) say(msg string) {
	if s.Warn != nil {
		s.Warn(msg)
	}
}

/* ------------------------------------------------------- what is alive --- */

// liveThing is one thing alive in a home. hosted marks the daemon and the
// sessions it runs — kinds bg, daemon and daemon-worker — which stopping the
// daemon ends; a window somebody has open, a record nobody can read, or
// another rota run is not hosted, and outlives any such stop.
type liveThing struct {
	what   string
	hosted bool
}

// hostedKinds are the session records the daemon owns.
var hostedKinds = []string{"bg", "daemon", "daemon-worker"}

// claudeLiveThings is what is alive in a Claude Code home, by the records
// Claude Code keeps there itself: its daemon's lock, which names the daemon's
// pid and is removed when it stops, and one record per live session
// process, removed when that process exits. Both are the account's own,
// never shared with anybody's.
//
// A record naming a pid that is no longer running, or that has since been
// given to a process started after the record's writer (see recycled), is
// a leftover and says nothing. A record that cannot be read could be
// anything, and counts as alive: the two mistakes do not cost the same, and
// a home wrongly thought quiet has its login written over underneath a
// running process.
func claudeLiveThings(home string) []liveThing {
	var live []liveThing
	if what, ok := daemonAlive(home); ok {
		live = append(live, liveThing{what: what, hosted: !strings.HasSuffix(what, "(unreadable)")})
	}
	dir := filepath.Join(home, claudeSessionsDir)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return append(live, liveThing{what: claudeSessionsDir + "/ (unreadable)"})
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue // ended between the listing and now
		}
		rec, ok := readRecord(raw, err)
		switch {
		case !ok:
			live = append(live, liveThing{what: claudeSessionsDir + "/" + e.Name() + " (unreadable)"})
		case rec.running():
			live = append(live, liveThing{what: "session " + strconv.Itoa(rec.pid), hosted: slices.Contains(hostedKinds, rec.kind)})
		}
	}
	return live
}

// claudeLive names what is alive in a home, for saying so.
func claudeLive(home string) []string { return names(claudeLiveThings(home)) }

func names(things []liveThing) []string {
	out := make([]string, len(things))
	for i, t := range things {
		out[i] = t.what
	}
	return out
}

// daemonAlive reports whether a home's daemon is running, and names it.
func daemonAlive(home string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(home, claudeDaemonLock))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	rec, ok := readRecord(raw, err)
	switch {
	case !ok:
		return claudeDaemonLock + " (unreadable)", true
	case rec.running():
		return "daemon " + strconv.Itoa(rec.pid), true
	}
	return "", false
}

// record is what a liveness record says: the pid it names, the kind of
// session, when its writer started as the writer read it, when it made the
// record (milliseconds since the epoch), and the pid space it wrote in.
type record struct {
	pid                        int
	kind, procStart, pidDomain string
	startedAt                  int64
}

// running reports whether the process a Claude Code record names is still
// the one that wrote it: its pid is alive, and was not given to a later
// process (see recycled).
func (r record) running() bool { return proc.Alive(r.pid) && !recycled(r) }

// readRecord reads what a liveness record says.
func readRecord(raw []byte, err error) (record, bool) {
	if err != nil {
		return record{}, false
	}
	var rec struct {
		PID       float64        `json:"pid"`
		Kind      string         `json:"kind"`
		ProcStart jsontext.Value `json:"procStart"`
		StartedAt jsontext.Value `json:"startedAt"`
		PIDDomain jsontext.Value `json:"pidDomain"`
	}
	if rota.UnmarshalLenient(raw, &rec) != nil || rec.PID <= 0 {
		return record{}, false
	}
	// A field that is not what Claude Code writes there is missing, not an
	// unreadable record: the record was read as well as it ever was.
	var startedAt float64
	if len(rec.StartedAt) > 0 && (rota.UnmarshalLenient(rec.StartedAt, &startedAt) != nil || startedAt < 0 || startedAt > 1e15) {
		startedAt = 0
	}
	return record{pid: int(rec.PID), kind: rec.Kind, procStart: jsonString(rec.ProcStart),
		pidDomain: jsonString(rec.PIDDomain), startedAt: int64(startedAt)}, true
}

// jsonString is a JSON string's value, and empty for anything else.
func jsonString(v jsontext.Value) string {
	var s string
	if len(v) == 0 || rota.UnmarshalLenient(v, &s) != nil {
		return ""
	}
	return s
}

// things is everything alive in the home, a rota run holding the account
// included.
func (h *claudeHome) things() []liveThing {
	live := claudeLiveThings(h.home)
	if h.others {
		live = append([]liveThing{{what: "another rota run"}}, live...)
	}
	return live
}

func (h *claudeHome) live() []string { return names(h.things()) }

// quiet reports whether nothing at all is alive in the home.
func (h *claudeHome) quiet() bool { return len(h.things()) == 0 }

// daemonAlone reports whether the daemon is running and nothing outlives
// stopping it: every live thing is the daemon or a session it hosts.
func (h *claudeHome) daemonAlone() bool {
	things := h.things()
	if _, alive := daemonAlive(h.home); !alive || len(things) == 0 {
		return false
	}
	for _, t := range things {
		if !t.hosted {
			return false
		}
	}
	return true
}

// stranded reports whether Claude Code's daemon has given up on the login in
// this home, which is one reason a home with something alive in it may be
// refreshed. All of it has to hold, of a home adopt has just read: rota keeps
// the account's login here, it is alive, and the home holds that very login,
// out of the hold; the store's lock is still held; something is alive here,
// since a quiet home needs no exception; the daemon said auth_required, about
// the token that ran out; and that token truly expired at least strandedGrace
// ago, by its real expiry and not by Expired, which counts a margin before it.
// What else runs there does not matter, a window or a held claim included: by
// then it has had its chance.
//
// It sees only what the status file says. Claude Code keeps that file through a
// state layer of its own, and on its storage-v5 path the file may not be written
// where rota looks, or at all; such a home is not found stranded, and waits for
// its store to be blanked or for nothing to be alive there. A blanked store needs
// no status file (see mend).
//
// An account that is dead and in the hold with a lapsed access token, which is
// how a refresh token the profile cannot vouch for looks, is left to `rota run`
// on purpose: heldDead lets it launch, and starting Claude Code there is what
// makes its login confirmable. Nothing here presents that token.
func (h *claudeHome) stranded() bool {
	a := h.a
	if h.s.released || h.hold != "" || !h.usable || !h.s.keepsLogin(a) || !a.StagedCurrent() || h.quiet() {
		return false
	}
	since, ok := daemonGaveUp(h.home)
	expired := time.UnixMilli(a.Token.ExpiresAt)
	return ok && !rota.Now().Before(expired.Add(strandedGrace)) && since.Add(tokenLife).After(expired)
}

// daemonGaveUp reads when the daemon in a home last gave up on its login, from
// the status file it leaves there. A file that is missing, cannot be read, or
// says anything else says nothing.
func daemonGaveUp(home string) (time.Time, bool) {
	raw, err := os.ReadFile(filepath.Join(home, claudeDaemonAuth))
	if err != nil {
		return time.Time{}, false
	}
	var status struct {
		Status string  `json:"status"`
		Since  float64 `json:"since"`
	}
	if rota.UnmarshalLenient(raw, &status) != nil || status.Status != "auth_required" || status.Since <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(status.Since)), true
}

// wanting reports whether this look owes the home something although something
// may be alive there: a write left unfinished, a store Claude Code blanked, a
// stranded home, or a blanked keychain item standing in front of a good file.
func (h *claudeHome) wanting() bool {
	if h.s.released || !h.s.keepsLogin(h.a) {
		return false
	}
	return h.owesWrite() || h.blanked || h.stranded() || h.covered()
}

// owesWrite reports whether the account's home is owed a login rota refreshed
// and saved but could not write there, and may be given it now. The token is on
// disk, so this takes no refresh. A home where something runs on a login that is
// not one of the account's keeps it until nothing runs there, as ever.
func (h *claudeHome) owesWrite() bool {
	if h.a.Extra[seedOwedKey] == "" || h.hold != "" {
		return false
	}
	return h.spent || !h.usable || h.a.StagedCurrent() || h.quiet()
}

// owe records that the account's home has not got the login rota just
// refreshed, on the account, so it is saved with the token.
func (h *claudeHome) owe() {
	if h.a.Extra == nil {
		h.a.Extra = map[string]string{}
	}
	h.a.Extra[seedOwedKey] = "1"
}

// paid forgets what owe recorded, once the home holds the login.
func (h *claudeHome) paid() {
	delete(h.a.Extra, seedOwedKey)
	h.usable, h.blanked, h.spent, h.blankItem, h.passedOver, h.superseded = true, false, false, nil, false, false
}

// covered reports whether a blanked keychain item stands in front of a file
// holding the account's current login: Claude Code reads the item and never the
// file while an item exists, so the home is signed out whatever the file holds.
// Only a file readStore takes counts (judgeFile); any other is passed over,
// and the home is as blanked as the item says.
func (h *claudeHome) covered() bool {
	return h.blankItem != nil && !h.passedOver && h.usable && h.a.StagedCurrent() && h.hold == ""
}

// newest reports whether a look found the home's store holding exactly the
// account's current refresh token (homeSyncedKey, for the token homeSyncedFPKey
// names) no more than two watcher intervals before the look that first found
// the home blanked or stranded (homeLostKey, or this look). A watcher looks
// every WatchEvery, and Claude Code refreshes on its own only around a token's
// expiry, so a copy seen this recently is current unless that moment fell in
// between: the one case this cannot tell, and lets through. Anything else — no
// such look, one about another token, one too long before, a time rota cannot
// order — shows nothing. A record of the home lost from before its last look in
// sync is about another loss, and says nothing.
func (h *claudeHome) newest() bool {
	synced, ok := extraTime(h.a, homeSyncedKey)
	if !ok || !h.a.StagedCurrent() || h.a.Extra[homeSyncedFPKey] != h.a.Staged {
		return false
	}
	first := time.UnixMilli(rota.NowMS()) // as the records keep it
	if lost, ok := extraTime(h.a, homeLostKey); ok && !lost.Before(synced) && lost.Before(first) {
		first = lost
	}
	d := first.Sub(synced)
	return d >= 0 && d <= 2*WatchEvery
}

// extraTime reads a time the account keeps in Extra as decimal milliseconds.
func extraTime(a *rota.Account, key string) (time.Time, bool) {
	ms, err := strconv.ParseInt(a.Extra[key], 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

// setExtra keeps a value on the account, making its Extra if it has none.
func setExtra(a *rota.Account, key, value string) {
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	a.Extra[key] = value
}

// notThrough marks a rescue the provider did not answer, which changes nothing
// about the login, so whatever asked goes on.
type notThrough struct{ error }

func (e notThrough) Unwrap() error { return e.error }

// mend does what wanting says this look owes the home, as one sequence for this
// account: the lock is taken, the home read again, the login refreshed, saved
// and written, and the lock let go, so that a slow rescue holds nobody else's
// home open. Every look comes through here straight after it reads the home,
// whatever it came for, and one at a time, because a save reads every account,
// so rescues hold the lock one account at a time. (A listing's renews are not
// rescues: each holds its own account's lock from its plan until its login is in
// its home, several at once; see Store.refresh.) changed says something on the
// account changed that the caller has yet to save.
//
// Something in the home may go on trying to refresh by itself all this while:
// the daemon's re-check does, silently, every thirty seconds, and any window
// that starts there will. So the sequence runs under Claude Code's own refresh
// lock, with the home read again once it is held (lockAndRead).
func (h *claudeHome) mend(ctx context.Context) (changed bool, err error) {
	if !h.wanting() {
		return false, nil
	}
	lock, changed, err := h.lockAndRead(ctx, h.mendPath())
	if lock == nil {
		return false, unlessHeld(err)
	}
	defer lock.release()
	switch {
	case !h.wanting():
		return changed, nil
	case h.owesWrite():
		h.rescuing = true
		return true, h.writeAndSave(ctx)
	case h.blanked, h.stranded():
		did, err := h.rescue(ctx)
		return changed || did, err
	}
	before := snapshot(h.a)
	err = h.uncover()
	return changed || before.differs(h.a), err // the item uncover took away is forgotten, and saved so
}

// mendPath names in the journal what mend is about to do, as wanting found it:
// write a login left owed, rescue a blanked or stranded home, or uncover one.
func (h *claudeHome) mendPath() string {
	switch {
	case h.owesWrite():
		return "seed"
	case h.blanked, h.stranded():
		return h.refreshPath(true)
	}
	return "uncover"
}

// lockAndRead takes Claude Code's own refresh lock in the home and reads the
// home again under it. Every refresh of a login kept in a home comes through
// here before it presents the refresh token, and every write that goes with
// one: mend's, renew's, a listing's renews and tokenNow's.
//
// Claude Code's processes take the same lock, a directory beside the store,
// around each refresh of theirs, and read the store again once they hold it.
// So with it held nothing of Claude Code's can present the token beside rota's,
// one that starts meanwhile waits and then finds the login rota wrote in, and a
// rotation that finished a moment before is read now and taken, instead of the
// token it replaced being presented again. A refresh whose answer never came — a
// failure on the provider's side, a timeout, a code nobody knows — has spent
// nothing anybody can tell, so the same holds before its token is presented the
// next time: the home is read first.
//
// lock is nil, with errLockHeld, when somebody else holds the lock, which means
// Claude Code is refreshing right now: nothing is read, and the look leaves the
// login to them. That is no error to a look and says nothing about the account
// (unlessHeld); the next look tries again. lock is nil with any other error when
// the lock could not be made at all, in a home rota may not write in, say, or
// the home could not be read, and that is reported as any unreadable home is.
// Either way the journal has a line under path saying so (lockSkipped).
// Otherwise the caller lets go of it (release) once whatever it refreshed is in
// the home; until it is handed over it goes on every path, a panic included,
// or its beat would keep Claude Code out for as long as the process lives.
// changed says the reading changed something on the account. From the moment
// the lock is taken until it is let go the look knows it holds it (locked), so
// what it reads under it is not taken for a read made while somebody else
// refreshes, and what it does under it takes no lock of its own.
func (h *claudeHome) lockAndRead(ctx context.Context, path string) (*refreshLock, bool, error) {
	lock, err := takeRefreshLock(h.home)
	if err != nil {
		h.journalStart(path).finish("skipped:" + lockSkipped(err))
		if !errors.Is(err, errLockHeld) {
			err = fmt.Errorf("%s: %w", h.a, err)
		}
		return nil, false, err
	}
	h.locked = true
	lock.onRelease = func() { h.locked = false }
	handed := false
	defer func() {
		if !handed {
			lock.release()
		}
	}()
	if lockTaken != nil {
		lockTaken(h.home)
	}
	before := snapshot(h.a)
	if err := h.adopt(ctx); err != nil {
		return nil, false, err
	}
	handed = true
	return lock, before.differs(h.a), nil
}

// rescue presents the account's own refresh token for a home mend found stranded
// or blanked, once, saves what came of it, and writes the login in. Claude Code's
// blanking is about a token it was forced to refresh, so a token rota still
// counts as good is presented as well; rota.Refresh asks only for an expired one.
//
// Only a copy seen in the home a moment ago is presented (newest), and never
// one a later login of its own lineage there shows spent (superseded). Any other
// may be one Claude Code has already spent, which would revoke the whole
// lineage: nothing is presented, and the account is dead, on disk at once like
// any death, so no other process makes the same look and decides otherwise.
// A login past its end is never presented either, by anyone (rota.Refresh says
// so): the account is dead for that, the truer reason, whatever its copy.
func (h *claudeHome) rescue(ctx context.Context) (bool, error) {
	a := h.a
	if !a.LoginEnded() && (h.superseded || !h.newest()) {
		j := h.refreshStart(true)
		a.Dead, a.DeadReason = true, fmt.Sprintf(olderCopy, a.ID)
		j.finish("skipped:older-copy")
		if err := h.s.saveFirmly(); err != nil {
			return true, fmt.Errorf("%s: %s, and the store could not be saved: %w", a, a.DeadReason, err)
		}
		return true, rota.WrapReauth(a)
	}
	cleared := h.blanked
	what := "Claude Code's daemon has given up on refreshing the login in its home"
	if cleared {
		what = "Claude Code cleared the login in its home"
	}
	expires, due := a.Token.ExpiresAt, a.Expired()
	if !due {
		a.Token.ExpiresAt = rota.NowMS() - 1
	}
	forced := a.Token.ExpiresAt
	h.rescuing = true
	h.readBack = a.StagedCurrent() // a home is rescued only on the account's current login
	h.copyExpires = expires
	changed, err := h.refresh(ctx)
	h.copyExpires = 0
	if !due && a.Token.ExpiresAt == forced {
		a.Token.ExpiresAt = expires
	}
	if err != nil && !a.Dead {
		// Nothing has changed: the home is as it was, and the next look tries again.
		return changed, notThrough{fmt.Errorf("%s: %s, and rota could not refresh it just now, so the next look tries again: %w", a, what, err)}
	}
	// A login past its end was never presented, and its reason says so whole.
	if cleared && a.Dead && h.hold == "" && !a.LoginEnded() {
		a.DeadReason = fmt.Sprintf("Claude Code cleared the login in its home, and the provider refused rota's own refresh token too (%s)", a.DeadReason)
		h.blameRefusal()
	}
	if !changed {
		return false, err
	}
	if serr := h.s.saveFirmly(); serr != nil {
		// A refusal not saved is still kept by this process (see spentTokens),
		// so no later look of it presents the token again. A login refreshed
		// and not saved still goes into the home, where the next look reads
		// it back, rather than nowhere: the one it replaced is spent.
		serr = fmt.Errorf("%s: refusing to go on: the store could not be saved after a token change: %w", a, serr)
		if err == nil && h.rescuing {
			serr = errors.Join(serr, h.writeRefreshed(ctx, false))
		}
		return true, serr
	}
	if err != nil || !h.rescuing {
		return true, err // refused, or a sibling got there first
	}
	if cleared {
		h.warn(fmt.Sprintf("%s: Claude Code had cleared the login in its home, so rota refreshed it", a))
	} else {
		h.warn(fmt.Sprintf("%s: Claude Code's daemon had given up on refreshing the login in its home, so rota refreshed it", a))
	}
	return true, h.writeAndSave(ctx)
}

// writeAndSave writes what the home is owed, and saves that it has it.
func (h *claudeHome) writeAndSave(ctx context.Context) error {
	if err := h.writeRefreshed(ctx, true); err != nil {
		return err
	}
	return h.s.Save()
}

// uncover takes a blanked keychain item out of the way of the login in the file
// beside it, so Claude Code reads the file. What the item kept beside the login
// goes into the file first: the item is what Claude Code has been reading, so
// its secrets are the current ones. As with any write, the new file is whole
// before the item goes. A file readStore passes over (judgeFile) is never put
// in front of Claude Code.
func (h *claudeHome) uncover() error {
	file, _, err := h.readStore()
	if err != nil || h.blankItem == nil || h.passedOver {
		return err
	}
	merged, err := rota.MergeClaudeCredentials(h.blankItem, file)
	if err == nil {
		merged, err = unsealed(merged)
	}
	if err != nil {
		return err
	}
	svc, _ := h.service()
	judged := h.blankItem
	err = writeAtomicThen(filepath.Join(h.home, claudeCredentials), merged, func() error {
		return h.dropItemAsJudged(svc, judged)
	})
	if err != nil {
		return fmt.Errorf("%s: could not take the keychain item Claude Code blanked out of the way of its login: %w", h.a, err)
	}
	h.blankItem = nil
	h.wrote("uncover")
	return nil
}

// refreshLock is Claude Code's own refresh lock, held by rota. Claude Code takes
// a lock for dead when its mtime has not moved for refreshLockStale, so it is
// touched every refreshLockBeat for as long as it is held, as its own holders do.
// With no owner record beside it Claude Code does not try to take it any sooner.
//
// A holder that stalled past that, a laptop going to sleep say, may find
// somebody else has taken it. Ownership is told the way Claude Code's own holders
// tell it, by the directory and the mtime last given it: a lock that is not what
// rota left is not rota's, and from then on is neither touched nor removed (but
// see lockDir for Windows and release for the instant of the removal).
type refreshLock struct {
	path string
	// held is the directory as rota last left it. Only the beat reads and writes
	// it until the beat has ended, and only release after.
	held fs.FileInfo
	// dir is the directory rota made, open from the take until the release on
	// Linux and macOS: what every beat touches and reads back (lockDir).
	dir  lockDir
	stop chan struct{}
	done chan struct{}
	once sync.Once
	// onRelease, when set, runs once the lock is let go: whoever took it no
	// longer holds it.
	onRelease func()
}

// takeRefreshLock takes the lock as Claude Code would: one left behind by a dead
// holder is cleared, and one somebody holds is not rota's to have (errLockHeld).
// Only a lock that is there is somebody's: a lock that cannot be made for any
// other reason — a home rota may not write in, a disk that is full — is that
// error, never taken for a holder, or such a home would go unrefreshed with
// nobody told. A home not made yet has nothing running in it, and is made, as
// the write that follows would make it.
func takeRefreshLock(home string) (*refreshLock, error) {
	path := filepath.Join(home, claudeRefreshLock)
	if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > refreshLockStale {
		_ = os.Remove(path)
	}
	err := os.Mkdir(path, 0o700)
	if errors.Is(err, fs.ErrNotExist) {
		if err = os.MkdirAll(home, 0o700); err == nil {
			err = os.Mkdir(path, 0o700)
		}
	}
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil, errLockHeld
	case err != nil:
		return nil, fmt.Errorf("Claude Code's refresh lock could not be made in its home, so nothing there is refreshed: %w", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		_ = os.Remove(path) // made a moment ago, and not to be left in Claude Code's way
		return nil, fmt.Errorf("Claude Code's refresh lock in its home could not be read back, so nothing there is refreshed: %w", err)
	}
	// On Windows os.SameFile learns a directory's identity by its name the
	// first time it is asked: asked now, that is the directory just made.
	_ = os.SameFile(fi, fi)
	l := &refreshLock{path: path, held: fi, stop: make(chan struct{}), done: make(chan struct{})}
	if l.dir, err = openTakenLock(path, fi); err != nil {
		if l.ours() {
			_ = os.Remove(path) // made a moment ago, and not to be left in Claude Code's way
		}
		return nil, fmt.Errorf("Claude Code's refresh lock in its home could not be opened, so nothing there is refreshed: %w", err)
	}
	heldLocks.Store(path, true)
	go l.beat()
	return l, nil
}

// openTakenLock opens the lock takeRefreshLock has just made. A variable so
// a test can make the open fail, or put something else at the name first.
var openTakenLock = openLockDir

func (l *refreshLock) beat() {
	defer close(l.done)
	tick := time.NewTicker(refreshLockBeat)
	defer tick.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-tick.C:
			if !l.touch() {
				return
			}
		}
	}
}

// refreshLockLooked, when set, hears each beat's look at the lock: whether
// it was still rota's, before any touch. A test waits on it, and makes the
// lock somebody else's there, rather than on the clock.
var refreshLockLooked func(ours bool)

// touch gives the lock a new mtime while it is still rota's, and reports
// whether it is. The touch and the reading back go through the directory
// rota made (lockDir), so a lock somebody made at the name after the look is
// not touched, and is never taken for rota's after: a beat that went by the
// name could touch such a lock, keep what it read back as its own, and
// remove it at release. While that directory is open no other can take its
// identity, so the look by name is not fooled either.
func (l *refreshLock) touch() bool {
	ours := l.ours()
	if refreshLockLooked != nil {
		refreshLockLooked(ours)
	}
	if !ours {
		return false
	}
	_ = l.dir.touch(time.Now()) // a miss is made up for at the next beat
	if fi, err := l.dir.stat(); err == nil && os.SameFile(fi, l.held) {
		l.held = fi
	}
	return true
}

// ours reports whether the lock on disk is still the one rota left there.
func (l *refreshLock) ours() bool {
	fi, err := os.Lstat(l.path)
	return err == nil && os.SameFile(fi, l.held) && fi.ModTime().Equal(l.held.ModTime())
}

// release ends the beat and removes the lock, if it is still rota's. It is safe
// to call more than once.
//
// The look and the removal both go by the name, as there is no removing a
// directory through a handle: a lock somebody makes in its place between the
// two is removed. Only a holder rota's own stall let judge the lock dead can
// do that, at that instant.
func (l *refreshLock) release() {
	l.once.Do(func() {
		heldLocks.Delete(l.path)
		close(l.stop)
		<-l.done
		if l.ours() {
			_ = os.Remove(l.path)
		}
		l.dir.close()
		if l.onRelease != nil {
			l.onRelease()
		}
	})
}

// claimed reports whether a run holds this account's claim, shared or not:
// whether the claim can be taken exclusively right now, without waiting. A
// claim that cannot even be tried counts as held.
func (s *Store) claimed(a *rota.Account) bool {
	if !rota.OwnsCredentials(a.Provider) {
		return false
	}
	// No lock file, no run: every run makes it. Asking is not a reason to
	// leave one in a directory the person chose.
	lock := filepath.Join(s.Home(a), runLock)
	if _, err := os.Lstat(lock); err != nil {
		return false
	}
	f, got, err := tryExclusive(lock)
	if err != nil || !got {
		return true
	}
	_ = f.Close()
	return false
}

// InUse reports whether anything is using an account right now: a rota run
// holding it, or — for a CLI that runs many processes in one home — any of
// them alive there, rota's or not. Like Busy it is a glance.
func (s *Store) InUse(a *rota.Account) bool {
	if s.claimed(a) {
		return true
	}
	return rota.SharedHome(a.Provider) && len(claudeLive(s.Home(a))) > 0
}

/* ---------------------------------------------------- whose login, where --- */

// loginInHome reports whether this account's login is one rota keeps in its
// home at all, whatever state the login is in: the home is one rota made for
// the account — never a directory the person chose, the person's own among
// them — the platform keeps logins in homes (not Windows), and on macOS the
// home's path names a keychain item rota can find. An account for which it
// is false runs on a token in its environment, as every claude account did
// before — or, for an account that runs on an API key, on its key.
func (s *Store) loginInHome(a *rota.Account) bool {
	home := s.Home(a)
	if a.APIKey() || !s.owns(a) || rota.JoinHome(a, home) == nil {
		return false
	}
	if keychainKept {
		if _, ok := claudecode.Service(home); !ok {
			return false
		}
	}
	return true
}

// keepsLogin reports whether a launch keeps this account's login in its home
// now: rota keeps it there at all, and lib takes the stored route for it —
// an access token, a refresh token and an expiry, and not dead.
func (s *Store) keepsLogin(a *rota.Account) bool {
	return s.loginInHome(a) && rota.StoresLogin(a, s.Home(a))
}

// unrefreshed reports whether rota holds a living account's login as a
// refresh token alone: no access token to run on, and so no stored route,
// until a refresh gives it one. Such a login is refreshed the way an expired
// one kept in a home is, by renew in a quiet home, and never past the checks
// that keep rota from presenting a refresh token a live Claude Code may hold.
func unrefreshed(a *rota.Account) bool {
	return !a.Dead && a.Token.Access == "" && a.Token.Refresh != ""
}

// whyNoLogin says why an account does not run on a login of its own in its
// home, in a few words a person can act on; "" when it does.
func (s *Store) whyNoLogin(a *rota.Account) string {
	home := s.Home(a)
	switch {
	case a.APIKey():
		return "it runs on an API key, which Remote Control refuses"
	case !s.owns(a):
		return "it runs on a token because its configuration directory is one you chose"
	case rota.JoinHome(a, home) == nil:
		return "this platform keeps Claude Code on a token in its environment"
	case keychainKept && !nameable(home):
		return "its home " + home + " is not a plain ASCII path, so the keychain item Claude Code would keep its login in cannot be found"
	case a.Dead:
		return "its login is dead"
	case unrefreshed(a):
		return "rota holds its login as a refresh token alone until it is refreshed, which its next run or " +
			"`rota list` does while nothing runs in its home"
	case !rota.StoresLogin(a, home):
		return "its login has no refresh token or no expiry"
	}
	return ""
}

func nameable(home string) bool {
	_, ok := claudecode.Service(home)
	return ok
}

// sharer is another account told the same home as this one, or nil. A home
// holds one account's login: two accounts in one would each read the
// other's as a rotation of their own, and take it.
func (s *Store) sharer(a *rota.Account) *rota.Account {
	home := s.Home(a)
	for _, o := range s.Accounts {
		if o != a && o.ID != a.ID && sameDir(s.Home(o), home) {
			return o
		}
	}
	return nil
}

// oneHomeOneAccount refuses an account whose home another account has too.
func (s *Store) oneHomeOneAccount(a *rota.Account) error {
	o := s.sharer(a)
	if o == nil {
		return nil
	}
	return rota.Invalid("%s and %s are both told their home is %s, and a home holds one account's login; "+
		"neither is launched or written there until one of them is given another (`rota set <id> --config`)",
		a, o, s.Home(a))
}

// service is the keychain item Claude Code keeps this home's login in, on
// the platform that has one.
func (h *claudeHome) service() (string, bool) {
	if !keychainKept {
		return "", false
	}
	return claudecode.Service(h.home)
}

func keychainContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), keychainTimeout)
}

// readStore reads the home's credential store the way Claude Code does: the
// keychain item when there is one, and the file only when there is not —
// except that a login in the file newer than the item's is read instead. When
// the keychain refuses a write Claude Code keeps the login in the file, and an
// item it could not delete is left behind, older, holding a refresh token the
// provider has replaced. inKeychain says an item exists, whichever was read,
// because a write has to get it out of the way either way. A keychain that
// cannot be read is errKeychain; a file that cannot be read is the read's own
// error, which adoption takes for an unreadable store.
//
// Where the home's login was last found in the item, "no such item" is asked
// once more before the file is read in its place (readItem). A read made while
// Claude Code rewrites the item may find none, while the home holds the newest
// login there is and the file beside it an older one. A file read because the
// item was absent twice is still the home's store, as Claude Code reads it, but
// while anything runs there it changes nothing the account recorded (see adopt).
//
// A file beside an item Claude Code blanked is read only when it counts
// (judgeFile). Any other is passed over and the blanked item is the store, as
// it is for Claude Code: an older file there is most likely rota's own earlier
// write, holding a token Claude Code has since spent.
func (h *claudeHome) readStore() (raw []byte, inKeychain bool, err error) {
	defer func() { h.seen = homeSeen{raw: raw, item: h.item, err: err, read: true} }()
	h.blankItem, h.item, h.passedOver, h.superseded = nil, nil, false, false
	if svc, ok := h.service(); ok {
		ctx, cancel := keychainContext()
		defer cancel()
		raw, found, err := readItem(ctx, svc, h.a.Extra[inItemKey] != "")
		if err != nil {
			return nil, false, fmt.Errorf("%w: the item %q that holds its login: %v", errKeychain, svc, err)
		}
		if found {
			h.item = raw
			if file, err := os.ReadFile(filepath.Join(h.home, claudeCredentials)); err == nil && fileIsNewer(file, raw) {
				if l, ok := storedLogin(raw); ok && l.Refresh == "" {
					h.blankItem = raw
					counts, superseded := h.judgeFile(file)
					if !counts {
						h.passedOver, h.superseded = true, superseded
						return raw, true, nil
					}
				}
				return file, true, nil
			}
			return raw, true, nil
		}
	}
	raw, err = os.ReadFile(filepath.Join(h.home, claudeCredentials))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return raw, false, err
}

// judgeFile says whether a login file beside a blanked keychain item is the
// home's login (counts), and when it is not, whether it shows rota's copy spent
// (superseded).
//   - The account's own refresh token counts only when rota saw it in the home a
//     moment ago (newest).
//   - A login of another lineage — its refreshTokenExpiresAt and the account's
//     both known, and more than a minute apart (sameGrant), or Claude Code
//     recording it as another account's, whatever its end (otherAccount) — is
//     somebody's /login there. It counts, and is read as the new login it is
//     (adopt), so it is never written over. Within the minute, and not recorded
//     as anybody else's, it is the account's own grant, whose end Claude Code's
//     refresh may set a second short of rota's.
//   - Another refresh token no later than rota's copy is older than the item
//     Claude Code blanked, or cannot be shown not to be: passed over. "rota's
//     copy" is when it truly expires, not the past a rescue forces on it.
//   - A later one whose lineage is not known on both sides may be a /login, so
//     it counts, as the new login it may be, for confirm to settle, and is never
//     written over.
//   - A later one of the account's own lineage is a rotation rota never saw:
//     rota's copy is spent, and it is passed over with superseded set.
func (h *claudeHome) judgeFile(file []byte) (counts, superseded bool) {
	l, ok := storedLogin(file)
	switch {
	case !ok || l.Refresh == "":
		return false, false
	case l.Refresh == h.a.Token.Refresh:
		return h.newest(), false
	}
	theirs, ours := l.until(), h.a.Extra[refreshUntilKey]
	switch {
	case l.otherAccount(h.a), theirs != "" && ours != "" && !l.ofGrant(h.a):
		return true, false
	case int64(l.Expires) <= max(h.copyExpires, h.a.Token.ExpiresAt):
		return false, false
	case theirs == "" || ours == "":
		return true, false
	}
	return false, true
}

// loginEntry is what this file needs to know of the login in a credential store.
// Until is its refreshTokenExpiresAt, which a refresh carries over, give or take
// the second Claude Code's may take off it, so two logins whose ends are within a
// minute of each other are one lineage (sameGrant).
type loginEntry struct {
	Refresh string  `json:"refreshToken"`
	Expires float64 `json:"expiresAt"`
	Until   float64 `json:"refreshTokenExpiresAt"`
	// Account is whose login Claude Code says this is, when it says: kept as it
	// came, so that a shape nobody expects never makes the login unreadable.
	Account jsontext.Value `json:"tokenAccount"`
}

// until is the login's refreshTokenExpiresAt as an account keeps it: decimal
// milliseconds, or "" when it carries none.
func (l loginEntry) until() string {
	if l.Until <= 0 {
		return ""
	}
	return strconv.FormatInt(int64(l.Until), 10)
}

// otherAccount reports whether Claude Code recorded the login as another
// account's: the uuid it records and the account's are both known, and differ.
// Nothing recorded, or a record of a shape this file does not read, says nothing.
func (l loginEntry) otherAccount(a *rota.Account) bool {
	if len(l.Account) == 0 {
		return false
	}
	var who struct {
		UUID string `json:"uuid"`
	}
	if rota.UnmarshalLenient(l.Account, &who) != nil {
		return false
	}
	return who.UUID != "" && a.UUID != "" && !strings.EqualFold(who.UUID, a.UUID)
}

// ofGrant is lib's rule for whether a login is of the account's own grant
// (AdoptFS), which a test pins this to: its end is within a minute of the
// account's (sameGrant), and Claude Code does not record it as another account's.
func (l loginEntry) ofGrant(a *rota.Account) bool {
	return sameGrant(l.until(), a.Extra[refreshUntilKey]) && !l.otherAccount(a)
}

// grantSlack is how far apart two refreshTokenExpiresAt values may lie and
// still be one grant's, in milliseconds: lib's rule for telling a rotation of
// the account's login from a new login (AdoptFS), which a test pins this to. On
// a refresh Claude Code keeps the earlier of the end it had and now plus the
// reply's refresh_token_expires_in, so its end may land up to a second short of
// the one rota wrote; a sign-in ends a fixed time after it was made, so two ends
// this close were signed in within the same minute.
const grantSlack = 60_000

// sameGrant reports whether two refreshTokenExpiresAt values, as the account
// keeps them, say one grant: neither is known, or both are and lie within
// grantSlack of each other. One known and one not is two grants. No end is ever
// compared exactly: Claude Code's own refresh moves it by a fraction of a
// second.
func sameGrant(a, b string) bool {
	if a == b {
		return true
	}
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	if errA != nil || errB != nil {
		return false
	}
	return x-y <= grantSlack && y-x <= grantSlack
}

// storedLogin reads the login entry out of a credential store, ok being false
// when the store cannot be read or has no such entry.
func storedLogin(raw []byte) (loginEntry, bool) {
	var store struct {
		Login *loginEntry `json:"claudeAiOauth"`
	}
	if rota.UnmarshalLenient(raw, &store) != nil || store.Login == nil {
		return loginEntry{}, false
	}
	return *store.Login, true
}

// fileIsNewer reports whether a credential file holds a later login than the
// keychain item beside it. Only a login can be: a file with no refresh token or
// no expiry has nothing to offer, a blanked one above all. An item Claude Code
// blanked is older than any file that does hold a login: it reads the item and
// never the file while an item exists, so that home is signed out whatever the
// file holds, until the item is out of the way. Whether such a file is the
// home's login is readStore's to decide (judgeFile).
func fileIsNewer(file, item []byte) bool {
	f, ok := storedLogin(file)
	if !ok || f.Refresh == "" || f.Expires <= 0 {
		return false
	}
	i, ok := storedLogin(item)
	if !ok {
		return false
	}
	return i.Refresh == "" || (i.Expires > 0 && f.Expires > i.Expires)
}

// read is the home as adoption sees it: its files, with the store answered
// by readStore. ok is false when the keychain could not be read, or holds the
// home's login sealed away where the person has not agreed to the account's
// going in over it (see sealed), which puts the home in the hold.
//
// itemGone marks a read whose store is the file only because the keychain item
// was not there, twice (readItem), where the home's login was last found in the
// item (inItemKey) and something runs in the home, unless this look holds
// Claude Code's refresh lock: an item being rewritten may read as none, and the
// file beside it then says nothing about what Claude Code holds, so such a read
// records, confirms and settles nothing (see adopt, synced, lost, clearedOwn).
// In a quiet home nothing can be rewriting the item,
// so one that is not there is gone, and the account forgets it (forgetItem);
// that, and rota taking the item away itself, are the only ways the record
// goes. Adoption records it again whenever a read finds the item (noteItem).
func (h *claudeHome) read() (fsys storeFS, ok bool) {
	// Whether anything runs in the home is asked before the keychain is read
	// as well as after, and either answer that something does counts: a
	// Claude Code that rewrote the item during the read and exited before the
	// second question was still running then.
	_, kept := h.service()
	inItem := kept && h.a.Extra[inItemKey] != ""
	alive := inItem && !h.quiet()
	raw, _, err := h.readStore()
	if errors.Is(err, errKeychain) {
		h.hold = fmt.Sprintf("the macOS keychain could not be read (%v); unlock the login keychain for this session, "+
			"or keep a long-lived token for this account (`rota login --long`)", err)
		return storeFS{}, false
	}
	if sealedAway(h.item) && !sealedAgreed(h.a) {
		// Claude Code holds a login there, sealed, and signs new processes in
		// with it: usable, and nothing rota may place. A home owed rota's
		// sign-in is kept so too, until the person agrees to what writing it
		// takes (see sealed).
		h.hold, h.usable, h.keptSealed = fmt.Sprintf(sealedHold, h.a.ID), true, owedLogin(h.a)
		if h.keptSealed {
			h.hold = fmt.Sprintf(sealedKept, h.a.ID)
		}
		return storeFS{}, false
	}
	gone := false
	if inItem && h.item == nil {
		if alive || !h.quiet() {
			// Under rota's own refresh lock nothing of Claude Code's is in the
			// middle of writing the item — it takes the lock to refresh, and
			// updates the item in place — so an item twice not there is not
			// there, for this read.
			gone = !h.locked
		} else {
			h.forgetItem() // nothing runs, so nothing is rewriting it: the item is gone, the login is in the file
		}
	}
	return storeFS{FS: os.DirFS(h.home), store: raw, err: err, itemGone: gone}, true
}

// adopt reads the home's login into the account, and works out what the
// home holds. A new login found there is settled by asking the provider
// whose it is (confirm). A store that cannot be read is the hold while
// anything runs there, and is read once more after a pause in a quiet home
// before it is taken for empty.
//
// The account's own login blanked is left out of adoption, which would call the
// account dead: that is for mend to find out, before anything is saved (see the
// comment at the top).
//
// On macOS a home's login lives in its keychain item from Claude Code's first
// refresh there until rota itself takes the item away, and the account
// remembers which (noteItem, forgetItem). Where it was last found in the item
// and something runs in the home, a file read only because the keychain twice
// said there is no item changes nothing the account recorded about the home,
// and a login there that is not the account's is not settled from it: an item
// being rewritten reads as none, and the file beside it, left from before the
// login moved into the item, then says nothing about what the home holds.
// Taken for the home's word, an older file would have rota write its own login
// over the newest one and present a token Claude Code has replaced. A login of
// the account's own in that file newer than its token is still taken, as from
// any store. In a quiet home nothing can be rewriting the item, so an item
// that is not there is gone — the account forgets it — and the file is the
// home's store; and where the login lives in the file, the file is read as the
// store, as ever.
func (h *claudeHome) adopt(ctx context.Context) error {
	defer h.journalAdopt(h.mark())
	defer h.keepSealed()
	h.hold, h.usable, h.spent, h.blanked, h.keptSealed = "", false, false, false, false
	if err := h.s.oneHomeOneAccount(h.a); err != nil {
		return err
	}
	fsys, ok := h.read()
	if !ok {
		return nil
	}
	h.spent = rota.ClaudeHomeSpent(h.a, fsys)
	h.lost(fsys)
	if h.blanked = h.clearedOwn(fsys); h.blanked {
		return nil
	}
	if l, ok := storedLogin(fsys.store); ok && l.Refresh == "" && fsys.itemGone {
		return nil // nor is the account's login taken for cleared on it: a blank there says nothing of the item
	}
	staged, token := h.a.Staged, h.a.Token.Refresh
	err := rota.AdoptFrom(h.a, fsys)
	if errors.Is(err, rota.ErrUnreadableLogin) {
		if !h.quiet() {
			h.hold = "its credential store cannot be read while Claude Code runs there"
			return nil
		}
		time.Sleep(unreadablePause)
		if fsys, ok = h.read(); !ok {
			return nil
		}
		h.lost(fsys)
		if h.blanked = h.clearedOwn(fsys); h.blanked {
			return nil
		}
		if err = rota.AdoptFrom(h.a, fsys); errors.Is(err, rota.ErrUnreadableLogin) {
			h.a.StagedSuperseded() // empty, then: the next write replaces it
			err = nil
		}
	}
	var nl *rota.NewLogin
	taken := false
	if errors.As(err, &nl) {
		err = nil
	}
	if fsys.itemGone {
		if h.a.Token.Refresh == token {
			h.a.Staged = staged // a file read in place of the item records nothing
		}
		nl = nil // nor is a login in it settled: it may not be the home's
	}
	h.noteItem()
	if nl != nil {
		taken = h.confirm(ctx, nl)
	}
	if err != nil {
		return err
	}
	h.usable = rota.HoldsLogin(h.a, fsys)
	if l, ok := storedLogin(fsys.store); ok && l.Refresh == h.a.Token.Refresh && int64(l.Expires) >= h.a.Token.ExpiresAt {
		delete(h.a.Extra, seedOwedKey) // the home holds it, however it got there
	}
	h.synced(fsys, taken)
	h.dropSeed()
	return nil
}

// clearedOwn reports whether the home's store is blanked where the account's
// current login was, the account being alive and holding its own refresh token.
// A file beside a blanked keychain item is the store only when it counts
// (judgeFile), so a leftover there changes nothing about that; nor does a file
// read only because the item was not there (itemGone). A later rotation of the
// account's own in the file beside a blanked item (superseded) shows rota's copy
// spent whatever the last look recorded about the home, so that is found blanked
// too, for rescue to say so, and neither the file is written over nor the copy
// presented.
func (h *claudeHome) clearedOwn(fsys storeFS) bool {
	a := h.a
	if a.Dead || (!a.StagedCurrent() && !h.superseded) || fsys.itemGone {
		return false
	}
	l, ok := storedLogin(fsys.store)
	return ok && l.Refresh == ""
}

// synced records that this look found the home's store holding exactly the
// account's refresh token — told by its fingerprint, the one Staged records,
// which is kept with the time so the record vouches for that token alone; the
// token itself is kept nowhere new — and so that nothing is lost there any more
// (see newest). A record of the same token less than syncedAgain old is left as
// it is. A file read beside a blanked keychain item is not the store Claude Code
// reads, and shows nothing — unless this look has just taken the new login in it
// (taken), which rota then holds exactly as the home does. Nor does a file read
// only because the item was not there, where the login was last found in it
// (itemGone; never so under rota's own refresh lock, where an item that is not
// there is not there), nor a read made while somebody else holds Claude Code's
// refresh lock (refreshing): between a refresh's request and its write the
// store still shows the token just spent.
//
// What this lets through, knowingly: rota writes its file and removes the item;
// Claude Code then moves the login into a new item rota never sees; a single
// read then finds no item — rota last found the login in its own file, so the
// item is not asked for twice (readItem) — and the home is blanked within the
// window. The file then reads as the home's store, as it was when rota wrote
// it.
func (h *claudeHome) synced(fsys storeFS, taken bool) {
	l, ok := storedLogin(fsys.store)
	if !ok || l.Refresh == "" || (h.blankItem != nil && !taken) || fsys.itemGone || h.hold != "" ||
		!h.a.StagedCurrent() || fingerprint(l.Refresh) != h.a.Staged || h.refreshing() {
		return
	}
	delete(h.a.Extra, homeLostKey)
	if at, ok := extraTime(h.a, homeSyncedKey); ok && h.a.Extra[homeSyncedFPKey] == h.a.Staged {
		if age := time.UnixMilli(rota.NowMS()).Sub(at); age >= 0 && age <= syncedAgain {
			return
		}
	}
	setExtra(h.a, homeSyncedKey, strconv.FormatInt(rota.NowMS(), 10))
	setExtra(h.a, homeSyncedFPKey, h.a.Staged)
}

// refreshing reports whether somebody other than this look holds Claude Code's
// refresh lock in the home: a lock that is there, not this look's own (locked),
// and not one Claude Code itself would take for a dead holder's.
func (h *claudeHome) refreshing() bool {
	if h.locked {
		return false
	}
	fi, err := os.Stat(filepath.Join(h.home, claudeRefreshLock))
	return err == nil && time.Since(fi.ModTime()) <= refreshLockStale
}

// lost records when a look first found the account's current login gone from
// its home since the home was last found holding it: blanked there, or behind a
// keychain item Claude Code blanked. newest counts from that look, so a rescue
// that does not get through is tried again by a later look on the same terms;
// the home holds no login Claude Code could rotate meanwhile. A file read only
// because the item was not there (itemGone) shows nothing lost.
func (h *claudeHome) lost(fsys storeFS) {
	a := h.a
	if a.Dead || !a.StagedCurrent() || fsys.itemGone {
		return
	}
	if at, ok := extraTime(a, homeLostKey); ok {
		if synced, ok := extraTime(a, homeSyncedKey); !ok || !at.Before(synced) {
			return // found lost already, by an earlier look
		}
	}
	if l, ok := storedLogin(fsys.store); (ok && l.Refresh == "") || h.blankItem != nil {
		setExtra(a, homeLostKey, strconv.FormatInt(rota.NowMS(), 10))
	}
}

// dropSeed removes the credential file rota wrote into the home once Claude
// Code has moved the login into its keychain item, whatever is alive there:
// Claude Code reads the item while there is one, so the file is only an older
// copy — one a blanked item would otherwise leave standing behind it. It goes
// only while it holds exactly what rota wrote there (seedFPKey) and the item
// holds a usable, newer login of the same lineage (sameGrant) that the account holds; any
// look that finds that so removes it. It is removed under Claude Code's refresh
// lock, after both are read again and found as they were, so no write of
// Claude Code's can fall between; a lock somebody holds leaves it to a later
// look. Under the lock mend holds it acts at once, and never takes the lock
// again: taking it there could clear mend's own as stale after a long stall.
func (h *claudeHome) dropSeed() {
	seeded := h.a.Extra[seedFPKey]
	item, ok := storedLogin(h.item)
	if seeded == "" || !ok || h.blankItem != nil || h.hold != "" || item.Refresh == "" || item.Expires <= 0 ||
		item.Until <= 0 || !h.a.StagedCurrent() || fingerprint(item.Refresh) != h.a.Staged {
		return
	}
	path := filepath.Join(h.home, claudeCredentials)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		delete(h.a.Extra, seedFPKey) // gone already: nothing of rota's is left there
		return
	}
	file, ok := storedLogin(raw)
	if err != nil || !ok || file.Refresh == "" || fingerprint(file.Refresh) != seeded || file.until() == "" ||
		!sameGrant(file.until(), item.until()) || file.Expires >= item.Expires {
		return
	}
	if !h.locked {
		lock, err := takeRefreshLock(h.home)
		if err != nil {
			return // somebody holds it, or it cannot be made: a later look tries again
		}
		defer lock.release()
	}
	svc, _ := h.service()
	ctx, cancel := keychainContext()
	defer cancel()
	if now, found, err := claudecode.Read(ctx, svc); err != nil || !found || !bytes.Equal(now, h.item) {
		return
	}
	if again, err := os.ReadFile(path); err != nil || !bytes.Equal(again, raw) {
		return
	}
	if os.Remove(path) == nil {
		delete(h.a.Extra, seedFPKey)
	}
}

// noteItem records that the home's login lives in its keychain item, once a
// read has found one (see adopt). Only rota taking the item away says it has
// moved into the file (forgetItem): a read that finds none may have been made
// while Claude Code rewrote it.
func (h *claudeHome) noteItem() {
	if h.item == nil {
		return
	}
	if h.a.Extra == nil {
		h.a.Extra = map[string]string{}
	}
	h.a.Extra[inItemKey] = "1"
}

// forgetItem records that the home's login lives in the file now: rota itself
// took the home's keychain item away, or a look found none in a quiet home,
// where nothing can be rewriting it (see read).
func (h *claudeHome) forgetItem() { delete(h.a.Extra, inItemKey) }

// confirm settles a login found in the home that is not the account's own,
// by asking the provider whose it is with that login's own access token. The
// account's is taken — a dead account is alive again. Somebody else's is not
// taken: it is said so, and replaced when nothing runs there. When the
// provider cannot be asked, for whatever reason, a lapsed access token
// included, the home is in the hold. taken says the login was taken.
func (h *claudeHome) confirm(ctx context.Context, nl *rota.NewLogin) (taken bool) {
	id, err := nl.Identify(ctx)
	switch {
	case err != nil:
		h.hold = fmt.Sprintf("Claude Code in its home holds a login made there that rota has not been able to confirm yet (%v)", err)
	case rota.MatchIdentity([]*rota.Account{h.a}, h.a.Provider, id) != nil:
		nl.Accept(h.a)
		return true
	default:
		h.warn(nl.Refuse(h.a, id).Error())
	}
	return false
}

// sayHold is the one line a launch in the hold owes the person.
func (h *claudeHome) sayHold() {
	h.warn(fmt.Sprintf("%s: %s; it is used as it is, and rota refreshes and writes nothing for this account until it can be",
		h.a, h.hold))
}

// storeFS is a home as Claude Code reads it: its files, with the credential
// store answered by what readStore found — the keychain item on macOS when
// there is one — or by the error reading it gave.
type storeFS struct {
	fs.FS
	store []byte
	err   error
	// itemGone says the store is the file only because the keychain said,
	// twice, that the home has no item, where its login was last found in one
	// and something runs there: a read that records nothing (see adopt).
	itemGone bool
}

func (f storeFS) ReadFile(name string) ([]byte, error) {
	if name != claudeCredentials {
		return fs.ReadFile(f.FS, name)
	}
	switch {
	case f.err != nil:
		return nil, &fs.PathError{Op: "read", Path: name, Err: f.err}
	case f.store == nil:
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return bytes.Clone(f.store), nil
}

func (f storeFS) Open(name string) (fs.File, error) {
	if name != claudeCredentials {
		return f.FS.Open(name)
	}
	switch {
	case f.err != nil:
		return nil, &fs.PathError{Op: "open", Path: name, Err: f.err}
	case f.store == nil:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &memFile{Reader: bytes.NewReader(f.store), size: int64(len(f.store))}, nil
}

type memFile struct {
	*bytes.Reader
	size int64
}

func (m *memFile) Stat() (fs.FileInfo, error) { return memInfo(m.size), nil }
func (m *memFile) Close() error               { return nil }

type memInfo int64

func (memInfo) Name() string       { return claudeCredentials }
func (i memInfo) Size() int64      { return int64(i) }
func (memInfo) Mode() fs.FileMode  { return 0o600 }
func (memInfo) ModTime() time.Time { return time.Time{} }
func (memInfo) IsDir() bool        { return false }
func (memInfo) Sys() any           { return nil }

/* ------------------------------------------------------------- the route --- */

// remember records which route this launch in the home took.
func (h *claudeHome) remember(route string) {
	if h.a.Extra == nil {
		h.a.Extra = map[string]string{}
	}
	h.a.Extra[routeKey] = route
}

// lastRoute is the route the account's last launch in this home took. With
// nothing remembered, the home was last launched by a rota that knew only
// the environment.
func (h *claudeHome) lastRoute() string {
	if r := h.a.Extra[routeKey]; r != "" {
		return r
	}
	return routeEnv
}

// retireFor stops the home's daemon when this launch takes another route
// than the one the daemon was started on, and stopping it leaves the home
// quiet.
//
// A daemon keeps the credential it started with for life and serves it to
// every background session it starts. One started on a token in its
// environment goes on handing out that token after the account has moved to
// its stored login — until it is revoked, and every background session it
// hosts says so. One started on the stored login would go on serving it
// after the account has gone back to a token. But a window somebody has
// open, a record nobody can read, or another rota run is left alone: a stop
// would not make the home quiet, only take its background work away.
func (h *claudeHome) retireFor(route string) {
	last := h.lastRoute()
	if last == route {
		return
	}
	if what, alive := daemonAlive(h.home); alive && !h.daemonAlone() {
		if route == routeStored {
			h.warn(fmt.Sprintf("%s: the Claude Code daemon in its home (%s) was started on a token in its environment and "+
				"stays while other sessions run there; background sessions started meanwhile use that daemon's old "+
				"credential until the home goes quiet", h.a, what))
		}
		return
	}
	if !h.daemonAlone() {
		return
	}
	what, _ := daemonAlive(h.home)
	if err := h.stopDaemon(); err != nil {
		h.warn(fmt.Sprintf("%s: the Claude Code daemon in its home (%s) was started on %s and could not be stopped (%v); "+
			"its background sessions keep that credential until it ends", h.a, what, routeWords(last), err))
		return
	}
	h.warn(fmt.Sprintf("%s: stopped the Claude Code daemon in its home (%s): it was started on %s and would have gone on "+
		"handing that credential to every background session", h.a, what, routeWords(last)))
}

func routeWords(route string) string {
	if route == routeStored {
		return "the account's stored login"
	}
	return "a token in its environment"
}

// stopDaemon stops the home's daemon and the background sessions it hosts,
// with nothing in its environment that authenticates and a bound on how long
// it may take.
func (h *claudeHome) stopDaemon() error {
	ctx, cancel := context.WithTimeout(context.Background(), daemonStopTimeout)
	defer cancel()
	env := rota.Environ(HostEnv(), &rota.Command{
		Env:  []string{"CLAUDE_CONFIG_DIR=" + h.home},
		Drop: rota.ClaudeCredentialVars(),
	})
	return claudecode.StopDaemon(ctx, h.home, env)
}

/* ------------------------------------------------- refreshing and writing --- */

// renew refreshes the account's login when it has expired, the home is not
// in the hold, the account is not dead and nothing is alive there, and puts the
// new login into the home at once, after the store has it on disk, because from
// the moment the provider answers, the refresh token the home holds is spent.
// That spent login is also why the write is made even if something started in
// the home meanwhile (see mayWrite). What is owed a home with something alive in
// it is mend's, and a blanked store's token is presented there and nowhere else.
//
// Before it refreshes, the home holds the login and the store says so on disk,
// as for a codex login (see Maintain): a home that held no usable login, or
// rota's own spent one, is written first (writeDue). A store that cannot be
// saved then spends no token. And when the save after the refresh fails, the
// new login still goes into the home, where the next look reads it back as a
// rotation, rather than nowhere — unless the home holds a login rota cannot
// place, which is left as it is.
//
// All of it happens under Claude Code's refresh lock, with the home read again
// once that is held and the whole question asked again of what it says now
// (lockAndRead): a Claude Code that started or rotated the login since the look
// began is left to, and a lock somebody holds leaves the login to the next look,
// which renew says with errLockHeld: a look drops it, a run that needed the token
// says to try again in a moment.
func (h *claudeHome) renew(ctx context.Context) (bool, error) {
	if !h.renewable() {
		return false, nil
	}
	lock, changed, err := h.lockAndRead(ctx, h.refreshPath(false))
	if lock == nil {
		return changed, err
	}
	defer lock.release()
	if !h.renewable() {
		return changed, nil
	}
	did, err := h.renewHeld(ctx, h.refresh)
	return changed || did, err
}

// renewable reports whether renew may refresh the account's login, as the home
// was last read: it has expired, the account is not dead, the home is out of
// the hold, its store is not blanked, its keychain item is not sealed (Claude
// Code refreshes a login there, see sealed), and nothing at all is alive there.
func (h *claudeHome) renewable() bool {
	a := h.a
	return a.Expired() && !a.Dead && h.hold == "" && !h.blanked && !sealed(h.item) && h.quiet()
}

// renewHeld is renew once the lock is held and the home read under it: the
// login written in, saved, refreshed — by refresh, or by refreshEarly for a
// lead — saved again and written in.
func (h *claudeHome) renewHeld(ctx context.Context, refresh func(context.Context) (bool, error)) (bool, error) {
	a := h.a
	if err := h.writeDue(ctx); err != nil {
		return true, err
	}
	if err := h.s.Save(); err != nil {
		return true, fmt.Errorf("refusing to go on: not refreshed, the store could not be saved: %w", err)
	}
	changed, err := refresh(ctx)
	if err != nil || !changed || a.Dead || h.hold != "" {
		return changed, err
	}
	h.owe()
	if err := h.s.Save(); err != nil {
		err = fmt.Errorf("refusing to go on: the store could not be saved after a token change: %w", err)
		if !h.readBack {
			// Nothing is owed to a home whose login rota cannot place: the
			// write writeRefreshed declines is not made later in this process
			// either, by a sweep paying what it owes.
			delete(a.Extra, seedOwedKey)
		}
		return true, errors.Join(err, h.writeRefreshed(ctx, false))
	}
	return true, h.writeRefreshed(ctx, true)
}

// lead refreshes the login a launch is about to start Claude Code on, before it
// is due, when the home is quiet and its access token expires within launchLead
// (leading). Claude Code refreshes in the last five minutes of a token, and every
// process it runs in a home that reaches that window together, a burst of
// headless runs above all, is one more chance to lose the login; a Claude Code
// started on a fresh token reaches it hours later, if at all. Nothing else
// leads: a listing, a rescue or maintenance refresh only what is due.
//
// It is renew in every other way, made through renewHeld: under Claude Code's
// refresh lock, with the home read again once that is held and the question
// asked again, the store saved before the token goes out and after it, and the
// new login in the home before the lock goes. The journal names it <caller>.lead.
//
// A lead that leaves the account as it was — a lock somebody holds, a lock that
// cannot be made, a store that could not be saved for a moment (the launch's own
// save after it refuses the launch, as ever), a provider that fails or does not
// answer — is the lead's alone, and the launch goes on as it would have, on the
// login the home holds. One that got no answer, or could not be sent, is not made
// again on that token (leadMissedKey): a provider that takes the request and
// never answers costs one launch the HTTP client's whole ceiling, not every launch
// inside the lead, and the refresh comes when it falls due, as before. The
// refresh itself is never cut short once sent: its answer would be the only copy
// of the new token. Only whoever asked going away, and what a refresh that
// answered leaves — a refusal, a login the store or the home could not keep — are
// the launch's, exactly as for a renew.
func (h *claudeHome) lead(ctx context.Context) error {
	a := h.a
	if missed := a.Extra[leadMissedKey]; missed != "" && missed != fingerprint(a.Token.Refresh) {
		delete(a.Extra, leadMissedKey) // about a token the account has moved past
	}
	if !h.leading() {
		return nil
	}
	renewing := h.via
	h.via = callerOr(ctx, "launch") + ".lead"
	defer func() { h.via = renewing }()
	lock, _, _ := h.lockAndRead(ctx, h.via)
	if lock == nil {
		return nil // the lock was not to be had, which the journal says, or the home not read again: nothing went out
	}
	defer lock.release()
	if !h.leading() {
		return nil
	}
	before := h.mark()
	_, err := h.renewHeld(ctx, h.refreshEarly)
	if h.mark() == before && !Left(err) {
		return nil
	}
	return err
}

// leading reports whether a launch leads, as the home was last read: launchLead
// is set, and the account's access token expires within it and has not yet
// come within ExpiryBuffer, where renew takes over; the account is alive, its
// login kept in its home, out of the hold, not blanked, the home holding exactly
// the account's current login in a keychain item that is not sealed (see sealed),
// and nothing at all alive there. The login must
// also end, when its end is known, after the token does: a lead presents only a
// token a refresh due in the last minutes of its access token would present, so
// none past the login's end (rota.Refresh says so too) and none of a login that
// ends first, which no refresh renews before its end. Nor does a launch lead on a
// token a lead already presented and got nothing back for (leadMissedKey).
func (h *claudeHome) leading() bool {
	a := h.a
	if launchLead <= 0 || a.Dead || a.Expired() || a.Token.ExpiresAt == 0 || !rota.StoresLogin(a, h.home) {
		return false
	}
	if missed := a.Extra[leadMissedKey]; missed != "" && missed == fingerprint(a.Token.Refresh) {
		return false
	}
	expires := time.UnixMilli(a.Token.ExpiresAt)
	if rota.Now().Add(launchLead).Before(expires) {
		return false
	}
	if end := a.LoginUntil(); !end.IsZero() && !end.After(expires) {
		return false
	}
	return h.hold == "" && !h.blanked && h.usable && !h.spent && a.StagedCurrent() && !sealed(h.item) && h.quiet()
}

// refreshEarly is refresh for a login that is not due yet, which rota.Refresh
// presents only once it is: its expiry is put in the past for the length of the
// one refresh, as a rescue's is, and put back when the refresh did not replace
// it. Meanwhile what judges a file in the home, and the journal, go by when it
// truly expires (copyExpires). A lead that got no answer, or could not be sent —
// an error in place of a token, but neither a refusal nor a caller who left first
// — is recorded as missed (leadMissedKey), by the token's fingerprint alone.
func (h *claudeHome) refreshEarly(ctx context.Context) (changed bool, err error) {
	a := h.a
	defer func() {
		if err != nil && !changed && !a.Dead && !Left(err) {
			setExtra(a, leadMissedKey, fingerprint(a.Token.Refresh))
		}
	}()
	if a.Expired() {
		return h.refresh(ctx)
	}
	expires := a.Token.ExpiresAt
	a.Token.ExpiresAt = rota.NowMS() - 1
	forced := a.Token.ExpiresAt
	h.copyExpires = expires
	changed, err = h.refresh(ctx)
	h.copyExpires = 0
	if a.Token.ExpiresAt == forced {
		a.Token.ExpiresAt = expires
	}
	return changed, err
}

// writeDue makes the home hold the account's current login, which is due for a
// refresh, before that refresh; the caller saves the store next. Once the store
// on disk says the home holds it, a refreshed login written into the home alone
// is read back by the next look as the rotation it is; a home the store says
// holds an older login, or none, would be passed over. Only while rota may
// write there.
//
// A home holding no login Claude Code can use, or the one rota wrote there and
// has refreshed away since, is written. A usable login rota cannot place is
// left as it is — one made inside Claude Code there, say, which is what the
// account falls back on should the provider refuse its own (see refresh) —
// and then nothing refreshed is written over it either (readBack).
func (h *claudeHome) writeDue(ctx context.Context) error {
	a := h.a
	if !a.StagedCurrent() && (!h.usable || h.spent) {
		_, files, err := rota.StagePlan(ctx, a, h.home)
		if err == nil {
			err = h.seed(files)
		}
		if err != nil {
			return fmt.Errorf("%s: not refreshed, its login could not be written into its home first: %w", a, err)
		}
		// A login held as a refresh token alone has no access token to write,
		// so nothing was planned. A home with no login in it is then recorded
		// as holding it, as a write would have left the record, so a
		// refreshed login written there is read back even if no save after
		// the refresh succeeds. A blanked login is taken out first: recorded
		// against one, the next look would take it for the account's own
		// login blanked. A home holding anything else is left as the record
		// says.
		if len(files) == 0 && a.Token.Access == "" {
			switch h.homeLogin() {
			case homeNoLogin:
				a.StagedWritten()
			case homeBlankLogin:
				if err := h.dropBlank(); err != nil {
					return fmt.Errorf("%s: not refreshed, the blanked login in its home could not be taken out first: %w", a, err)
				}
				a.StagedWritten()
			}
		}
	}
	// A refreshed login written over the one rota wrote there and has
	// refreshed past since is read back too: the record names that login,
	// neither "-" nor the current one.
	h.readBack = a.StagedCurrent() || h.spent
	return nil
}

// What a home's credential store holds, as writeDue asks for a login held as a
// refresh token alone.
const (
	// homeOtherLogin is a usable login, or a store that cannot be read.
	homeOtherLogin = iota
	// homeNoLogin is no store, one with no login entry, or one whose login
	// has no expiry, which Claude Code takes for inference only and adoption
	// for nothing of the account's.
	homeNoLogin
	// homeBlankLogin is a login entry Claude Code blanked: no refresh token.
	homeBlankLogin
)

// homeLogin reads the home's credential store and says which of those it
// holds.
func (h *claudeHome) homeLogin() int {
	raw, _, err := h.readStore()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return homeOtherLogin
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return homeNoLogin
	}
	var doc map[string]any
	if rota.UnmarshalLenient(raw, &doc) != nil {
		return homeOtherLogin
	}
	l, ok := storedLogin(raw)
	switch {
	case !ok:
		return homeNoLogin
	case l.Refresh == "":
		return homeBlankLogin
	case l.Expires <= 0:
		return homeNoLogin
	}
	return homeOtherLogin
}

// dropBlank takes a blanked login entry out of the home's credential store,
// keeping every other entry as it was, the way seed writes one in: the store
// goes to the file, and a keychain item it was read from goes once the file is
// in place. A store that no longer holds a blanked login is left alone.
func (h *claudeHome) dropBlank() error {
	base, inKeychain, err := h.readStore()
	if err != nil {
		return err
	}
	if l, ok := storedLogin(base); !ok || l.Refresh != "" {
		return errors.New("its credential store changed meanwhile")
	}
	stripped, err := withoutLogin(base)
	if err == nil {
		stripped, err = unsealed(stripped)
	}
	if err != nil {
		return err
	}
	svc, named := h.service()
	judged := h.item
	return writeAtomicThen(filepath.Join(h.home, claudeCredentials), stripped, func() error {
		if !named || !inKeychain {
			return nil
		}
		return h.dropItemAsJudged(svc, judged)
	})
}

// withoutLogin is a credential store with its login entry taken out and every
// other entry kept byte for byte, in its place.
func withoutLogin(raw []byte) ([]byte, error) { return withoutMember(raw, "claudeAiOauth") }

// withoutMember is a credential store with one entry taken out and every other
// entry kept byte for byte, in its place.
func withoutMember(raw []byte, member string) ([]byte, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, errors.New("its credential store is not a JSON object")
	}
	out := []byte{'{'}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil || tok.Kind() != '"' {
			return nil, errors.New("its credential store is not a JSON object")
		}
		name := tok.String()
		v, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		if name == member {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		if out, err = jsontext.AppendQuote(out, name); err != nil {
			return nil, err
		}
		out = append(append(out, ':'), v...)
	}
	return append(out, '}'), nil
}

// writeRefreshed puts a login rota has refreshed into the home, when it may.
// From here on the provider has answered and the home's login is spent, so a
// home that cannot be read or written is an error for a person to see. saved
// says whether the store has the login on disk: then the account goes on owing
// the write (see owesWrite), and the next look makes it. A login whose save
// failed is written all the same, as the only copy left that the next look can
// find; when it cannot be, it is held by this process alone, and the error says
// that rather than promising a write nothing will make.
func (h *claudeHome) writeRefreshed(ctx context.Context, saved bool) error {
	a := h.a
	// lost is what is true of the login when it cannot go into the home either.
	lost := "the new login is held by this process alone, and the one it replaced is spent"
	if !saved && !h.readBack {
		if !h.usable {
			return fmt.Errorf("%s: its login was refreshed but could not be saved, and its home holds nothing the next "+
				"look could read it back from: %s", a, lost)
		}
		return fmt.Errorf("%s: its login was refreshed but could not be saved, and its home holds a login rota cannot "+
			"place, which is left as it is: %s", a, lost)
	}
	fsys, ok := h.read()
	if !ok {
		if !saved {
			return fmt.Errorf("%s: its login was refreshed but could not be saved, and its home could not be read "+
				"to write it there either (%s): %s", a, h.hold, lost)
		}
		return fmt.Errorf("%s: its login was refreshed and saved, but its home could not be read to write it there, "+
			"so Claude Code there still holds the one it replaced (%s); the next look writes it", a, h.hold)
	}
	h.spent = rota.ClaudeHomeSpent(a, fsys)
	if !h.mayWrite() {
		if !saved {
			return fmt.Errorf("%s: its login was refreshed but could not be saved, and rota may not write it into "+
				"its home now: %s", a, lost)
		}
		return nil
	}
	_, files, err := rota.StagePlan(ctx, a, h.home)
	if err == nil && len(files) == 0 && h.rescuing {
		// The refresh token did not rotate, so the home reads as current, but
		// the access token did, and that is what a home in trouble is short of.
		a.StagedSuperseded()
		_, files, err = rota.StagePlan(ctx, a, h.home)
	}
	if err == nil {
		err = h.seed(files)
	}
	if err != nil {
		if !saved {
			return fmt.Errorf("%s: its login was refreshed but could not be saved, nor written into its home: %s: %w",
				a, lost, err)
		}
		return fmt.Errorf("%s: its login was refreshed and saved, but could not be written into its home, "+
			"so Claude Code there still holds the one it replaced; the next look writes it: %w", a, err)
	}
	h.paid()
	return nil
}

// mayWrite reports whether rota may write the account's login into the home
// now: never in the hold; when nothing is alive there; and, the two
// exceptions to that, when the home still holds the very login rota itself
// refreshed away, or this look is writing under the refresh lock (mend). The
// first login is certainly spent — the provider issued its successor, which the
// account holds — so every window still on it is signed out at its next refresh
// anyway, and leaving it there only makes sure of that. And a rescue is for
// nothing until the home holds what it was short of.
func (h *claudeHome) mayWrite() bool {
	if h.hold != "" {
		return false
	}
	return h.quiet() || h.spent || h.rescuing
}

// refresh asks the provider for a new token. It is the only way rota
// refreshes a claude account whose login lives in its home, and it never
// refreshes a dead one or one in the hold.
//
// A refusal is not believed until the home has been read again: a sibling
// may have refreshed first, between the last reading and this request. A
// sibling's login that can be confirmed is taken, and the account is alive.
// Otherwise the account is dead — its own refresh token refused for good,
// and never presented again — and if the home holds a login nobody can
// confirm yet, the account is dead and in the hold: still launchable in its
// home on that login, and alive again the moment it is confirmed.
func (h *claudeHome) refresh(ctx context.Context) (changed bool, err error) {
	a := h.a
	if a.Dead || h.hold != "" {
		return false, fmt.Errorf("%w: %s is not refreshed: %s", rota.ErrBusy, a, nonEmpty(h.hold, "its login is dead"))
	}
	presented := spentKey(h.home, a.Token.Refresh)
	if why, ok := spentTokens.Load(presented); ok {
		// Refused earlier in this process, and not on disk yet: it is not
		// presented again.
		a.Dead, a.DeadReason = true, why.(string)
		h.refreshStart(h.rescuing).finish("skipped:refused-before")
		return true, rota.WrapReauth(a)
	}
	if err := beforeRefresh(ctx, a); err != nil {
		h.refreshStart(h.rescuing).finish("skipped:caller-left")
		return false, err
	}
	rescue := h.rescuing
	h.rescuing = false
	j := h.refreshStart(rescue).presenting()
	ended := a.LoginEnded() // then rota.Refresh presents nothing, and nothing is refused
	changed, err = rota.Refresh(ctx, a)
	defer j.finish(refreshOutcome(j, changed, err))
	if rescue && changed && err == nil {
		h.rescuing = true
		h.owe()
	}
	if a.Dead {
		spentTokens.Store(presented, a.DeadReason)
	}
	if err == nil || !a.Dead {
		return changed, err
	}
	refused := a.DeadReason
	// The home is read again with the token's real expiry, not the past a rescue
	// or a lead put on it to present it: an older copy of the account's own login
	// there is told by that expiry, and is passed over as spent (lib's AdoptFS).
	if h.copyExpires != 0 && a.Token.ExpiresAt < h.copyExpires {
		a.Token.ExpiresAt = h.copyExpires
	}
	if aerr := h.adopt(ctx); aerr != nil {
		return true, err
	}
	switch {
	case !a.Dead:
		if !ended {
			h.keepRefusal(j)
		}
		return true, nil
	case h.hold != "" && h.usable:
		// A login past its end was never presented, and its reason says so whole:
		// nothing was refused that a login confirmed later could have covered.
		if !a.LoginEnded() {
			a.DeadReason = fmt.Sprintf("its own refresh token was refused (%s); a login made inside Claude Code in its home "+
				"is waiting to be confirmed", refused)
			h.pendRefusal(j)
		}
		return true, nil
	}
	return true, err
}

// spentTokens are the refresh tokens the provider refused in this process, by
// home and a hash of the token, with why. The account says so on disk once a
// save gets through; until then, and for the rest of the process, this does.
// A failure the provider did not answer is not one: like any refresh of rota's
// that does not get through, it is tried again by the next look.
var spentTokens sync.Map

func spentKey(home, refresh string) string {
	sum := sha256.Sum256([]byte(refresh))
	return home + "\x00" + hex.EncodeToString(sum[:])
}

// fingerprint is the handle lib records in Staged for a refresh token: the
// first eight bytes of its SHA-256, in hex, "" for none. It lets a look compare
// what a home holds with what the account recorded without keeping the token.
func fingerprint(secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}

// saveFirmly saves a change that must reach the disk, trying again a moment
// later when the first save fails.
func (s *Store) saveFirmly() error {
	var err error
	for try := 1; try <= seedTries; try++ {
		if err = s.Save(); err == nil {
			return nil
		}
		time.Sleep(seedPause)
	}
	return err
}

func nonEmpty(s, otherwise string) string {
	if s != "" {
		return s
	}
	return otherwise
}

// seed writes the account's login into its home. It is only ever called
// when rota may write there (mayWrite), and never in the hold.
//
// The login replaces only itself in the store: Claude Code keeps the OAuth
// tokens of MCP servers and secrets of its own beside it. The new file is
// written and synced first; on macOS the keychain item is deleted next, and
// only then is the file renamed into place — Claude Code reads the item
// before the file, and rota never writes an item, because a write through
// security resets who may read it. A delete that fails leaves everything as
// it was. Claude Code moves the login back into the keychain itself on its
// next refresh. Over a sealed item it goes in only on the person's word, its
// pointer to the overflow is not written into the file, and the overflow goes
// with the item (see sealed).
func (h *claudeHome) seed(files []rota.StagedFile) error {
	if h.hold != "" {
		return nil
	}
	for _, f := range files {
		base, inKeychain, err := h.readStore()
		if err != nil {
			return fmt.Errorf("%s: %w", h.a, err)
		}
		if h.blankItem != nil {
			base = h.blankItem // what Claude Code has been reading, secrets and all
		}
		merged, err := rota.MergeClaudeCredentials(base, f.Content)
		if err == nil {
			merged, err = unsealed(merged)
		}
		if err != nil {
			return err
		}
		svc, named := h.service()
		judged := h.item
		dropItem := func() error {
			if !named || !inKeychain {
				return nil
			}
			if err := h.dropItemAsJudged(svc, judged); err != nil {
				return fmt.Errorf("%s: could not remove the keychain item %q before writing its login: %w", h.a, svc, err)
			}
			return nil
		}
		// The item goes before the rename, so a rename that fails leaves the home
		// with no login and this the only copy of what stood beside it: it is
		// tried again from here rather than read back from a store that is gone.
		// An item somebody wrote meanwhile stops it at once.
		for try := 1; ; try++ {
			err = writeAtomicThen(filepath.Join(h.home, f.Path), merged, dropItem)
			if err == nil {
				break
			}
			if try == seedTries || errors.Is(err, errItemChanged) {
				return err
			}
			time.Sleep(seedPause)
		}
		h.wrote("seed")
		h.a.StagedWritten()
		delete(h.a.Extra, signedInKey)     // the login rota signed in on is in
		delete(h.a.Extra, sealedAgreedKey) // and the word for it is spent
		delete(h.a.Extra, homeLostKey)     // the home holds the account's login again
		if named {
			setExtra(h.a, seedFPKey, h.a.Staged) // what dropSeed may take back
		}
	}
	return nil
}

// tidy leaves one copy where a credential file sits beside a keychain item.
// Claude Code reads the item and never the file while both exist, so a file no
// newer than the item is stale, and a stale one has pinned an old token in live
// sessions before: it goes. A newer file is the login, written there because
// the keychain refused it, so it stays and the item goes instead, or Claude
// Code would go on presenting a refresh token that was replaced; a blanked item
// hands what it kept beside the login to the file first (uncover), and only to a
// file that counts (judgeFile): any other stays where it is, behind the item,
// and is not put in front of Claude Code. Only when nothing is alive, and never
// in the hold.
func (h *claudeHome) tidy() {
	svc, ok := h.service()
	if !ok || h.hold != "" {
		return
	}
	path := filepath.Join(h.home, claudeCredentials)
	if _, err := os.Lstat(path); err != nil {
		return
	}
	ctx, cancel := keychainContext()
	defer cancel()
	item, found, err := readItem(ctx, svc, true)
	if err != nil || !found {
		return
	}
	if file, err := os.ReadFile(path); err == nil && fileIsNewer(file, item) {
		if sealed(item) && !sealedAgreed(h.a) {
			return // a sealed item goes on the person's word alone, and the file in front of it stays (see sealed)
		}
		if l, ok := storedLogin(item); ok && l.Refresh == "" {
			if err := h.uncover(); err != nil {
				h.warn(err.Error())
			}
			return
		}
		if h.dropItem(ctx, svc, sealed(item), true) == nil {
			h.forgetItem()
		}
		return
	}
	_ = os.Remove(path)
}

/* ------------------------------------------------------------- launching --- */

// launch is everything a run on a claude account does before Claude Code
// starts, in the order that keeps its login alive: read the home, decide the
// route, retire a daemon from the other route, refresh and write only when
// rota may, and build the account's world.
func (h *claudeHome) launch(ctx context.Context, mirror bool) (*rota.Command, error) {
	a := h.a
	h.via = callerOr(ctx, "launch") + ".renew"
	if !h.s.loginInHome(a) {
		if keychainKept && !a.APIKey() && h.s.owns(a) && rota.JoinHome(a, h.home) != nil && !nameable(h.home) {
			h.warn(fmt.Sprintf("%s: %s; it runs on a token in its environment, without Remote Control", a, h.s.whyNoLogin(a)))
		}
		if err := h.s.mayLaunch(a); err != nil {
			return nil, err
		}
		return h.launchUnkept(ctx, mirror)
	}
	if err := h.adopt(ctx); err != nil {
		return nil, err
	}
	if _, err := h.mend(ctx); err != nil && !a.Dead {
		var nt notThrough
		if !errors.As(err, &nt) {
			return nil, err
		}
		h.warn(err.Error()) // the launch goes on as it would have
	}
	// A home held over a sealed item whose login is blanked or spent has
	// nothing to sign a run in with, and nothing goes into it: the run goes on
	// the account's own token, refreshed for it when it may be.
	if h.ownRun() {
		if err := h.refreshBesideSealed(ctx); err != nil {
			return nil, err
		}
	}
	// A dead account whose home holds a login nobody could confirm yet is
	// let through: Claude Code starting there is what makes it confirmable.
	if !h.heldDead() {
		if err := h.s.mayLaunch(a); err != nil {
			return nil, err
		}
	}
	switch {
	case h.blanked:
		return h.launchCleared(mirror)
	case h.ownRun():
		cmd, err := h.launchCleared(mirror)
		if err == nil {
			h.sayHold() // a refusal says it itself, without the way that needs a launch
		}
		return cmd, err
	case !mirror:
		return h.envRun(ctx)
	case h.hold != "":
		return h.launchHeld()
	case !rota.StoresLogin(a, h.home) && !unrefreshed(a):
		return h.launchOnToken(ctx)
	}
	// A login held as a refresh token alone goes the stored way too: it is
	// refreshed there exactly when an expired one would be, in a quiet home,
	// and written in before the launch, which then takes the stored route on it.
	return h.launchStored(ctx)
}

// heldDead reports whether the account is dead and its home holds a usable
// login nobody could confirm yet — the one dead account rota launches, on
// that login and in that home.
func (h *claudeHome) heldDead() bool { return h.a.Dead && h.hold != "" && h.usable }

// Launchable says whether a run on this account would be let through, before
// anything is staged, so a server can refuse it before its reply is under
// way: a dead account is refused unless it holds a long-lived token, or its
// home holds a login made inside Claude Code that is waiting to be confirmed
// — which takes reading the home.
func (s *Store) Launchable(ctx context.Context, a *rota.Account) error {
	if !a.Dead || a.LongValid() {
		return nil
	}
	if rota.SharedHome(a.Provider) && s.loginInHome(a) {
		h := s.claudeHome(a, s.claimed(a))
		if err := h.adopt(ctx); err == nil && (!a.Dead || h.heldDead()) {
			return nil
		}
	}
	return rota.WrapReauth(a)
}

// launchCleared launches an account whose home Claude Code blanked and mend
// could not fill yet. Claude Code started there would not be signed in, so the
// run goes on a token that is good, or does not go, and the next look tries
// again.
func (h *claudeHome) launchCleared(mirror bool) (*rota.Command, error) {
	a := h.a
	if !a.LongValid() && a.Expired() && h.keptSealed {
		return nil, h.sealedRefusal()
	}
	if !a.LongValid() && a.Expired() {
		return nil, fmt.Errorf("%w: %s: Claude Code cleared the login in its home and rota could not refresh it just now; "+
			"try again in a moment, or a long-lived token (`rota login --long`) runs it meanwhile", rota.ErrBusy, a)
	}
	cmd, err := rota.Stage(a, "")
	if err != nil || !mirror {
		return cmd, err
	}
	return h.s.mirrored(a, cmd, h.quiet())
}

// launchHeld launches while the home holds something rota cannot place, and
// changes nothing: no refresh, no write, no daemon stopped, no route
// remembered. A usable login in the home is joined as it is; without one the
// run goes on a token, but only one that is good.
func (h *claudeHome) launchHeld() (*rota.Command, error) {
	a := h.a
	refused := !h.usable && !a.LongValid() && a.Expired()
	if refused && h.keptSealed {
		return nil, h.sealedRefusal() // which says the hold itself, without the way that needs a launch
	}
	h.sayHold()
	if h.usable {
		return h.s.mirrored(a, rota.JoinHome(a, h.home), h.quiet())
	}
	if refused {
		return nil, fmt.Errorf("%w: %s: %s, and its own token has expired, which nothing may refresh until that is settled; "+
			"a long-lived token (`rota login --long`) runs it meanwhile", rota.ErrBusy, a, h.hold)
	}
	cmd, err := rota.Stage(a, "")
	if err != nil {
		return nil, err
	}
	return h.s.mirrored(a, cmd, h.quiet())
}

// launchStored launches an account whose login lives in its home.
//
// The route is decided first. It is the stored route when nothing runs in
// the home, when the home holds a login Claude Code can use, or when all
// that runs there is a daemon started on the environment route and the
// sessions it hosts — stopping that daemon is then the change of route this
// launch makes, and leaves the home quiet. Otherwise Claude Code runs there
// with no login it could share: windows from before this version, on tokens
// in their environment, when the home was never on the stored route — this
// launch goes the same way — and the hold when it was, since a process there
// may still hold the account's refresh token.
//
// On the stored route nothing is written when the home already holds the
// account's current login. Otherwise the login goes in when rota may write
// (mayWrite); when it may not, the launch joins the login that is there and
// the person is told when the account's takes over. A stranded home was mended
// before this, and the launch joins the login just written; a refresh that did
// not get through leaves the launch to join the home as it found it.
func (h *claudeHome) launchStored(ctx context.Context) (*rota.Command, error) {
	a := h.a
	route := routeEnv
	switch {
	case h.quiet(), h.usable:
		route = routeStored
	case h.lastRoute() == routeEnv && h.daemonAlone():
		route = routeStored
	}
	if route == routeEnv && h.lastRoute() != routeEnv {
		h.hold = "the home was signed in on the account's login and shows none now while Claude Code runs there"
		return h.launchHeld()
	}
	h.retireFor(route)
	if route == routeStored && !h.quiet() && !h.usable {
		route = routeEnv // the daemon would not stop
	}
	if route == routeEnv {
		return h.launchBeside(ctx)
	}
	// A lock somebody holds is Claude Code refreshing the login there, and the
	// launch joins the home as it is: whatever starts there waits for it. A
	// login not yet due may be refreshed ahead of the launch (lead), and what
	// comes of that is dealt with as what comes of a renew.
	_, err := h.renew(ctx)
	if err == nil {
		err = h.lead(ctx)
	}
	if unlessHeld(err) != nil {
		// A login that died just now is dead like any other, with the one
		// exception mayLaunch allows: a long-lived token owes it nothing.
		if !a.Dead || !a.LongValid() {
			return nil, err
		}
		_ = h.s.mayLaunch(a) // says what the account can no longer tell
		return h.launchOnToken(ctx)
	}
	if h.hold != "" {
		return h.launchHeld() // a refused refresh found a login it could not place
	}
	if !rota.StoresLogin(a, h.home) {
		if a.Token.Access != "" {
			// Refreshed into a token with no expiry, which runs on the token
			// route as it always has.
			return h.launchOnToken(ctx)
		}
		// Still a refresh token alone: something runs here, so nothing may
		// refresh it, and the login the home holds is joined as it is.
		if !a.StagedCurrent() {
			h.sayAnotherLogin()
		}
		h.remember(routeStored)
		return h.s.mirrored(a, rota.JoinHome(a, h.home), h.quiet())
	}
	cmd, files, err := rota.StagePlan(ctx, a, h.home)
	if err != nil {
		return nil, err
	}
	switch {
	case len(files) > 0 && h.mayWrite():
		if err := h.seed(files); err != nil {
			return nil, err
		}
	case len(files) > 0:
		h.sayAnotherLogin()
	case h.quiet():
		h.tidy()
	}
	h.remember(routeStored)
	return h.s.mirrored(a, cmd, h.quiet())
}

// sayAnotherLogin is the one line a launch owes the person when it joins a
// login in the home that is not the account's current one.
func (h *claudeHome) sayAnotherLogin() {
	h.warn(fmt.Sprintf("%s: Claude Code is running in its home (%s) on another login than the account's current one; "+
		"the account's login takes over when those sessions end, or at once in any of them where you run /login",
		h.a, strings.Join(h.live(), ", ")))
}

// launchBeside launches on a token while Claude Code from before runs in a
// home that was never on the account's stored login and holds no login it
// could share. The account's refresh token then lives nowhere but in rota's
// store, so refreshing it is safe, as it always was.
func (h *claudeHome) launchBeside(ctx context.Context) (*rota.Command, error) {
	a := h.a
	if err := h.tokenNow(ctx); err != nil {
		return nil, err
	}
	h.warn(fmt.Sprintf("%s: Claude Code from before is still running in its home (%s) on a token in its environment, "+
		"so this run is too — without Remote Control — until those windows are closed", a, strings.Join(h.live(), ", ")))
	h.remember(routeEnv)
	cmd, err := rota.Stage(a, "")
	if err != nil {
		return nil, err
	}
	return h.s.mirrored(a, cmd, h.quiet())
}

// tokenNow makes the account's own token good for a run on the environment
// route: the long-lived one when it is worth using, else the access token,
// refreshed when it has expired — but only while nothing runs in the home,
// or while what runs there was never on the account's stored login, so that
// nothing alive can hold the refresh token being presented. The refresh goes
// through refresh, which reads the home again before it believes a refusal.
//
// For a login rota keeps in the home the refresh is made under Claude Code's
// refresh lock, with the home read again once that is held and asked the same
// again (lockAndRead): a rotation found there is the good token, and nothing is
// presented. A lock somebody holds means Claude Code is refreshing right now,
// and the run is told to try again in a moment; the account is not dead.
func (h *claudeHome) tokenNow(ctx context.Context) error {
	a := h.a
	h.via = "token.env"
	if a.LongValid() || !a.Expired() {
		return nil
	}
	if err := h.tokenBusy(); err != nil {
		return err
	}
	if h.s.loginInHome(a) {
		lock, _, err := h.lockAndRead(ctx, h.refreshPath(false))
		if lock == nil {
			if errors.Is(err, errLockHeld) {
				return lockHeldBusy(a)
			}
			return err
		}
		defer lock.release()
		if a.LongValid() || !a.Expired() {
			return nil
		}
		if err := h.tokenBusy(); err != nil {
			return err
		}
	}
	changed, err := h.refresh(ctx)
	if changed {
		if serr := h.s.Save(); serr != nil {
			return errors.Join(err, fmt.Errorf("refusing to run: store not saved after a token change: %w", serr))
		}
	}
	if err == nil && h.hold != "" {
		return fmt.Errorf("%w: %s: %s, and its own token has expired", rota.ErrBusy, a, h.hold)
	}
	return err
}

// tokenBusy says why tokenNow may not present the account's refresh token now,
// as the home was last read, or is nil when it may. Something alive in the home
// may hold that token when the home was signed in on the account's own login, or
// holds it now; and a store Claude Code blanked is a rescue's to present, never
// a run's.
func (h *claudeHome) tokenBusy() error {
	a := h.a
	switch {
	case h.blanked:
		return fmt.Errorf("%w: %s's token has expired, and Claude Code cleared the login in its home a moment ago; "+
			"try again in a moment, or a long-lived token (`rota login --long`) runs it meanwhile", rota.ErrBusy, a)
	case h.quiet():
		return nil
	case h.lastRoute() != routeEnv || (h.usable && a.StagedCurrent()):
		return fmt.Errorf("%w: %s's token has expired, and Claude Code runs in its home (%s), which was signed in on the "+
			"account's own login; nothing may refresh it while that runs — a long-lived token (`rota login --long`) "+
			"runs it meanwhile", rota.ErrBusy, a, strings.Join(h.live(), ", "))
	}
	return nil
}

// launchOnToken launches in the home on the environment route: a token rota
// holds, refreshed as it always was, with the home's daemon retired if it
// was started on the account's stored login.
func (h *claudeHome) launchOnToken(ctx context.Context) (*rota.Command, error) {
	h.retireFor(routeEnv)
	cmd, err := h.onToken(ctx)
	if err != nil {
		return nil, err
	}
	h.remember(routeEnv)
	return h.s.mirrored(h.a, cmd, h.quiet())
}

// launchUnkept launches an account whose login rota keeps in no home — a
// directory the person chose, Windows, a home whose path names no keychain
// item — on a token in its environment, refreshed as it always was. Nothing
// of rota's login was ever in that home, so nothing there changes for it:
// no daemon is stopped and no route remembered, and in a directory the
// person chose not even what runs there is asked.
func (h *claudeHome) launchUnkept(ctx context.Context, mirror bool) (*rota.Command, error) {
	if !mirror {
		return h.s.tokenRun(ctx, h.a)
	}
	cmd, err := h.onToken(ctx)
	if err != nil {
		return nil, err
	}
	return h.s.mirrored(h.a, cmd, h.s.owns(h.a) && h.quiet())
}

// onToken is the environment route's command for the account, its token
// refreshed first when the launch is going to use it — never a dead one's —
// and the store saved after any change.
func (h *claudeHome) onToken(ctx context.Context) (*rota.Command, error) {
	a := h.a
	changed, err := h.s.refreshForLaunch(ctx, a)
	if changed {
		if serr := h.s.Save(); serr != nil {
			return nil, errors.Join(err, fmt.Errorf("refusing to run: store not saved after a token change: %w", serr))
		}
	}
	if err != nil {
		return nil, err
	}
	return rota.Stage(a, "")
}

// envRun readies a run that takes no home — a hermetic one — on the
// environment route. Its token has to be good for the run: the long-lived
// one when there is one worth using, else the account's own access token,
// refreshed first if it has expired — while nothing runs in the home, or
// while what runs there was never on the account's stored login and holds
// no login of its own; never in the hold, and never for a dead account.
func (h *claudeHome) envRun(ctx context.Context) (*rota.Command, error) {
	a := h.a
	if a.LongValid() || !a.Expired() {
		return rota.Stage(a, "")
	}
	switch {
	case h.hold != "":
		return nil, fmt.Errorf("%w: %s: %s, and its access token has expired; a run without its home cannot be handed "+
			"a fresh one until that is settled — a long-lived token (`rota login --long`) is what such runs are for",
			rota.ErrBusy, a, h.hold)
	case h.quiet():
		if _, err := h.renew(ctx); errors.Is(err, errLockHeld) {
			return nil, lockHeldBusy(a)
		} else if err != nil {
			return nil, err
		}
		if a.Expired() && sealed(h.item) {
			return nil, fmt.Errorf("%w: %s: its access token has expired, and Claude Code keeps its login in a sealed keychain "+
				"item and refreshes it there itself, which rota does not; one run in its home lets Claude Code refresh it, "+
				"or a long-lived token (`rota login --long`) runs it without the home meanwhile", rota.ErrBusy, a)
		}
		if a.Expired() {
			return nil, fmt.Errorf("%w: %s: %s, and its access token has expired; a long-lived token (`rota login --long`) "+
				"is what runs without the account's home are for", rota.ErrBusy, a, nonEmpty(h.hold, "it was not refreshed"))
		}
	case h.usable:
		return nil, fmt.Errorf("%w: %s's login is held by the Claude Code running in its home (%s), and its access token "+
			"has expired; a run without its home cannot be handed a fresh one while that runs — a long-lived token "+
			"(`rota login --long`) is what such runs are for", rota.ErrBusy, a, strings.Join(h.live(), ", "))
	default:
		if err := h.tokenNow(ctx); err != nil {
			return nil, err
		}
	}
	return rota.Stage(a, "")
}

// tokenRun is a run with no home for an account whose login rota does not
// keep in one: refreshed as it always was — never a dead one.
func (s *Store) tokenRun(ctx context.Context, a *rota.Account) (*rota.Command, error) {
	if !a.Dead && !a.LongValid() && a.Expired() {
		caller := callerOr(ctx, "launch")
		if err := s.refreshGate(ctx, caller, a); err != nil {
			return nil, err
		}
		if _, err := s.refreshLogged(ctx, caller, a); err != nil {
			return nil, err
		}
	}
	return rota.Stage(a, "")
}

/* ------------------------------------------------- removing and moving --- */

// dropOwnLogin removes the account's login from its home, keychain item
// first, and its overflow slots with it when it is sealed: once the file is
// gone nothing here would name the item again. It
// touches nothing where rota keeps no login — a directory the person chose,
// Windows, a home whose path names no keychain item.
func (h *claudeHome) dropOwnLogin() error {
	if !h.s.loginInHome(h.a) {
		return nil
	}
	if svc, ok := h.service(); ok {
		ctx, cancel := keychainContext()
		// Read first, for whether it is sealed (see sealed). One that cannot be
		// read is taken for sealed: its overflow slots go too, if any are there.
		item, _, err := claudecode.Read(ctx, svc)
		err = h.dropItem(ctx, svc, err != nil || sealed(item), false)
		cancel()
		if err != nil {
			return fmt.Errorf("%s: could not remove the keychain item %q that holds its login: %w", h.a, svc, err)
		}
		h.forgetItem()
	}
	if err := os.Remove(filepath.Join(h.home, claudeCredentials)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// quiesce makes a claude account's home quiet before it is removed: its
// daemon is stopped, which ends the background sessions it hosts, and the
// home is given a few seconds to go quiet. Whatever is still alive then —
// a window somebody opened in that home — is named, and the removal refused.
func (h *claudeHome) quiesce() error {
	if len(claudeLive(h.home)) == 0 {
		return nil
	}
	if what, alive := daemonAlive(h.home); alive {
		if err := h.stopDaemon(); err != nil {
			h.warn(fmt.Sprintf("%s: could not stop the Claude Code daemon in its home (%s): %v", h.a, what, err))
		} else {
			h.warn(fmt.Sprintf("%s: stopped the Claude Code daemon in its home (%s) and the background sessions it hosted", h.a, what))
		}
	}
	deadline := time.Now().Add(removalWait)
	for {
		live := claudeLive(h.home)
		if len(live) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: Claude Code is still running in %s's home (%s); close it before removing the account",
				rota.ErrBusy, h.a, strings.Join(live, ", "))
		}
		time.Sleep(removalPoll)
	}
}

// MoveHome gives a claude account another home — a directory the person
// chose, or rota's own again when configDir is "" — and saves it. It does
// nothing when the home stays where it is or the provider keeps no login in
// a home; the caller sets ConfigDir then, as for any other account. It goes
// before every other change a command makes to the account, because what it
// saves would carry them.
//
// Leaving a home rota keeps the account's login in, that home is read first:
// Claude Code may have rotated the login there since rota last looked, and
// that rotation would otherwise be deleted with the home's copy, leaving the
// account with a spent token. What the reading took is saved before anything
// is removed. A home in the hold, or one where Claude Code runs, is refused:
// its processes share the login there; a home held only because rota would
// write over its sealed keychain item is not (see sealed), since moving out
// takes that item with both slots, as ever. Then the login is taken out of that
// home, keychain item first, so no second copy of one refresh token is left
// for anybody to present; in a directory the person chose the account goes on
// with the tokens it holds, refreshed by rota as before. Leaving a directory
// the person chose reads and removes nothing: no login of rota's is there.
//
// Either way the account forgets what it knew about the old home, so a home
// rota keeps its login in is written from nothing on its first launch there
// and its daemon's route is its own. A step that fails leaves the account
// and the old home as they were before it.
func (s *Store) MoveHome(ctx context.Context, a *rota.Account, configDir string) error {
	if !rota.SharedHome(a.Provider) {
		return nil
	}
	from, to := s.Home(a), configDir
	if to == "" {
		to = s.ownHome(a)
	}
	if sameDir(from, to) {
		return nil
	}
	if s.loginInHome(a) {
		if s.InUse(a) {
			var live []string
			if s.claimed(a) {
				live = append(live, "a rota run")
			}
			live = append(live, claudeLive(from)...)
			return fmt.Errorf("%w: Claude Code is running in %s's home (%s); its configuration directory can change once that has stopped",
				rota.ErrBusy, a, strings.Join(live, ", "))
		}
		h := s.claudeHome(a, false)
		if err := h.adopt(ctx); err != nil {
			return err
		}
		if h.hold != "" && !h.keptSealed && sealedAway(h.item) {
			return rota.Invalid("%s: %s, after which it can be moved", a, h.hold)
		}
		if h.hold != "" && !h.keptSealed {
			return fmt.Errorf("%w: %s: %s; start the account once in its home, or try again, before moving it",
				rota.ErrBusy, a, h.hold)
		}
		if err := s.Save(); err != nil {
			return err
		}
		if err := h.dropOwnLogin(); err != nil {
			return err
		}
	}
	for _, k := range []string{routeKey, seedOwedKey, homeSyncedKey, homeSyncedFPKey, homeLostKey, seedFPKey, inItemKey,
		refusedGrantKey, signedInKey, sealedAgreedKey} {
		delete(a.Extra, k)
	}
	a.ConfigDir = configDir
	s.signedIn(a) // the new home is owed the account's login, sealed item or not
	return s.Save()
}
