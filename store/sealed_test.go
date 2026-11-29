package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/claudecode"
	rota "github.com/professor93/rota/lib"
)

// pointer is what Claude Code leaves in a home's keychain item once it has
// sealed sections of it into an overflow slot.
const pointer = `"keychainOverflow":{"slot":"a","key":"k3y","login":"l","organizationUuid":"o","member":"m"}`

// sealedWith is a credential store with Claude Code's pointer to its sealed
// overflow in it, beside whatever the store holds.
func sealedWith(store string) string {
	return "{" + pointer + "," + strings.TrimPrefix(store, "{")
}

// sealedAwayItem is a keychain item whose login Claude Code sealed into the
// overflow itself: only the pointer, and something of its own, are left.
const sealedAwayItem = `{"mcpOAuth":{"srv":{"accessToken":"mcp-secret"}},` + pointer + `}`

// overflowItems puts the two slots beside a home's item, as Claude Code
// alternates between them.
func overflowItems(k *keychain, svc string) {
	k.items[svc+"-overflow-a"] = "sealed-a"
	k.items[svc+"-overflow-b"] = "sealed-b"
}

// deletes is every delete security was asked for, in order.
func deletes(k *keychain) []string {
	var out []string
	for _, q := range k.asked() {
		if name, ok := strings.CutPrefix(q, "delete-generic-password "); ok {
			out = append(out, name)
		}
	}
	return out
}

func sealedDeletes(svc string) []string {
	return []string{svc, svc + "-overflow-a", svc + "-overflow-b"}
}

// A sealed item holding the account's login, expired, in a quiet home: a
// listing, the server's sweep and a run refresh nothing and delete nothing.
// Claude Code refreshes it there under its own lock.
func TestASealedLoginIsNotRefreshedOnRoutineWork(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
	s := openTemp(t)
	a := livingClaude(s, "u1")
	expire(a)
	svc := service(t, s.Home(a))
	item := sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	k.items[svc] = item
	overflowItems(k, svc)
	a.StagedWritten()

	if errs := s.Refresh(context.Background(), true, a); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := s.Maintain(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	env, err := launchEnv(t, s, a)
	if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("the run joins the home: %v %v", err, env)
	}
	if f.refreshes.Load() != 0 || a.Token.Refresh != "R-u1" {
		t.Fatalf("nothing refreshed: %d %q", f.refreshes.Load(), a.Token.Refresh)
	}
	if got := deletes(k); len(got) != 0 {
		t.Fatalf("nothing deleted: %v", got)
	}
	if v, _ := k.item(svc); v != item {
		t.Fatal("the item is as it was")
	}
	if _, err := os.Stat(filepath.Join(s.Home(a), ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("nothing written")
	}
}

// A sealed item with no login in it is the hold: the launch joins the home as
// it is, where Claude Code signs the account in itself, and says why; nothing
// is refreshed, written, deleted or recorded, even with the account's token
// expired; and the account is not moved out of the home.
func TestALoginSealedAwayIsTheHold(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	a.StagedWritten() // the home was rota's login, before Claude Code sealed it away
	a.Extra[routeKey] = routeStored
	expire(a)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	before := snapshot(a)
	saved, _ := os.ReadFile(filepath.Join(storeDir(s), "accounts.json"))

	env, err := launchEnv(t, s, a)
	if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") || !slices.Contains(env, "CLAUDE_CONFIG_DIR="+home) {
		t.Fatalf("held: joins the home as it is: %v %v", err, env)
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "sealed keychain item") ||
		!strings.Contains((*words)[0], "`rota login 1`") {
		t.Fatalf("said once, with the way out: %q", *words)
	}
	if errs := s.Refresh(context.Background(), true, a); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := s.Maintain(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if f.refreshes.Load() != 0 || before.differs(a) {
		t.Fatalf("nothing refreshed or recorded: %d %+v", f.refreshes.Load(), a)
	}
	if got := deletes(k); len(got) != 0 {
		t.Fatalf("nothing deleted: %v", got)
	}
	if v, _ := k.item(svc); v != sealedAwayItem {
		t.Fatal("the item is as it was")
	}
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("nothing written")
	}
	if now, _ := os.ReadFile(filepath.Join(storeDir(s), "accounts.json")); string(now) != string(saved) {
		t.Fatalf("the store on disk is as it was:\n%s\n%s", saved, now)
	}

	err = s.MoveHome(context.Background(), a, t.TempDir())
	if !errors.Is(err, rota.ErrInvalidRequest) || !strings.Contains(err.Error(), "after which it can be moved") {
		t.Fatalf("not moved: %v", err)
	}
	if got := deletes(k); len(got) != 0 || a.ConfigDir != "" {
		t.Fatalf("and nothing deleted: %v", got)
	}
}

// agree is what finishing a sign-in begun on the person's word leaves on the
// account (FinishLogin): the home is owed its login, and may have it over a
// sealed item.
func agree(s *Store, a *rota.Account) {
	s.signedIn(a)
	setExtra(a, sealedAgreedKey, a.Extra[signedInKey])
}

// keptSealed checks that a launch over a sealed item wrote and deleted
// nothing, joined the home as it is, and said once why, with both ways out.
func keptSealed(t *testing.T, s *Store, a *rota.Account, k *keychain, item string, words *[]string) {
	t.Helper()
	keptSealedOn(t, s, a, k, item, words, true)
}

// keptSealedOn is keptSealed for a launch that joins the home (joins) or,
// where the home holds nothing Claude Code can sign in with, runs on the
// account's own token.
func keptSealedOn(t *testing.T, s *Store, a *rota.Account, k *keychain, item string, words *[]string, joins bool) {
	t.Helper()
	*words = nil
	home := s.Home(a)
	env, err := launchEnv(t, s, a)
	switch {
	case err != nil:
		t.Fatalf("held: launched all the same: %v", err)
	case joins && (hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") || !slices.Contains(env, "CLAUDE_CONFIG_DIR="+home)):
		t.Fatalf("held: joins the home as it is: %v", env)
	case !joins && !hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN"):
		t.Fatalf("held: runs on its own token: %v", env)
	}
	if got := deletes(k); len(got) != 0 {
		t.Fatalf("nothing deleted: %v", got)
	}
	if v, _ := k.item(service(t, home)); v != item {
		t.Fatal("the item is as it was")
	}
	for _, slot := range []string{"-overflow-a", "-overflow-b"} {
		if _, ok := k.item(service(t, home) + slot); !ok {
			t.Fatalf("the slot %s is there", slot)
		}
	}
	if len(*words) != 1 || !wayOut((*words)[0], a.ID) {
		t.Fatalf("said once, why and the way out: %q", *words)
	}
}

// wayOut reports whether a hold over a sealed item says why, and both ways out
// of it: the one that keeps everything first.
func wayOut(said string, id int) bool {
	n := strconv.Itoa(id)
	return strings.Contains(said, "MCP server sign-ins and plugin secrets") &&
		strings.Contains(said, "/login inside Claude Code in its home (`rota run "+n+"`, then /login) signs it in again and keeps") &&
		strings.Contains(said, "`rota login "+n+"` gives it rota's login instead, saying what that takes and asking first")
}

// A sign-in with rota over a home whose login Claude Code sealed away is what
// the home is owed, but writing it would take the sealed item: without the
// person's word the home stays in the hold, says why, and nothing is written or
// deleted. On that word the next launch writes it, with no pointer in the file
// and everything else the item showed kept, says once that the sealed sections
// went, and deletes the item and both slots, in that order.
func TestASignInIsWrittenOverASealedItem(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	a.StagedWritten()
	if _, err := launchEnv(t, s, a); err != nil || len(deletes(k)) != 0 {
		t.Fatalf("held first: %v %v", err, deletes(k))
	}

	// What finishing a sign-in nobody asked about leaves on the account.
	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	s.signedIn(a)
	keptSealed(t, s, a, k, sealedAwayItem, words)
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("nothing written")
	}
	if errs := s.Maintain(context.Background()); len(errs) != 0 || len(deletes(k)) != 0 {
		t.Fatalf("nor by a sweep: %v %v", errs, deletes(k))
	}

	// What finishing `rota login` on the person's word leaves on the account.
	agree(s, a)
	*words = nil
	env, err := launchEnv(t, s, a)
	if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("on the stored login: %v %v", err, env)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
	for _, name := range sealedDeletes(svc) {
		if _, ok := k.item(name); ok {
			t.Fatalf("%s is gone", name)
		}
	}
	r, doc := readLogin(t, home)
	if r != "R-new" || doc["mcpOAuth"] == nil || doc["keychainOverflow"] != nil {
		t.Fatalf("the login, what the item showed beside it, and no pointer: %v", doc)
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "MCP server sign-ins and plugin secrets") {
		t.Fatalf("said exactly once: %q", *words)
	}
	if !a.StagedCurrent() || f.refreshes.Load() != 0 || a.Extra[signedInKey] != "" || a.Extra[sealedAgreedKey] != "" {
		t.Fatal("the home holds the account's login, nothing was refreshed for it, and the sign-in and the word are spent")
	}
}

// A sealed item that still holds a login is kept from a sign-in the same way,
// and written over on the person's word.
func TestASignInIsWrittenOverASealedItemWithItsLogin(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	item := sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	k.items[svc] = item
	overflowItems(k, svc)
	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	a.Extra["refresh_token_expires_at"] = "2000000000000" // a sign-in of its own, after the home's grant
	s.signedIn(a)
	keptSealed(t, s, a, k, item, words)
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("nothing written")
	}

	delete(k.items, svc+"-overflow-a") // one slot only: the other is not there, which is fine
	agree(s, a)
	*words = nil
	if _, err := launchEnv(t, s, a); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
	if r, doc := readLogin(t, home); r != "R-new" || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("%v", doc)
	}
	if len(*words) != 1 {
		t.Fatalf("said exactly once: %q", *words)
	}
}

// Removing an account, or moving it out of its home, takes a sealed item with
// both overflow slots, in Claude Code's order; a slot that is not there is
// fine. An item that is not sealed goes alone, as ever.
func TestRemovingOrMovingTakesASealedItemWithItsSlots(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a, b, c := livingClaude(s, "u1"), livingClaude(s, "u2"), livingClaude(s, "u3")
	for _, x := range []*rota.Account{a, b, c} {
		x.StagedWritten()
	}
	svcA, svcB, svcC := service(t, s.Home(a)), service(t, s.Home(b)), service(t, s.Home(c))
	k.items[svcA] = sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	k.items[svcA+"-overflow-a"] = "sealed-a"
	k.items[svcB] = sealedWith(storeLogin("A-u2", "R-u2", b.Token.ExpiresAt, "1999999999000"))
	overflowItems(k, svcB)
	k.items[svcC] = storeLogin("A-u3", "R-u3", c.Token.ExpiresAt, "1999999999000")

	if err := s.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svcA)) {
		t.Fatalf("removed: the item, then both slots: %v", got)
	}

	from := len(deletes(k))
	if err := s.MoveHome(context.Background(), b, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k)[from:]; !slices.Equal(got, sealedDeletes(svcB)) {
		t.Fatalf("moved: the item, then both slots: %v", got)
	}

	from = len(deletes(k))
	if err := s.Remove(c.ID); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k)[from:]; !slices.Equal(got, []string{svcC}) {
		t.Fatalf("an item that is not sealed goes alone: %v", got)
	}
	for name := range k.items {
		t.Fatalf("nothing is left: %s", name)
	}
}

// What rota writes keeps every entry byte for byte but the pointer, and a store
// without one comes back as it was.
func TestUnsealedTakesOutThePointerAlone(t *testing.T) {
	plain := `{"a":{"x" : 1},"claudeAiOauth":{"refreshToken":"R"}}`
	if got, err := unsealed([]byte(plain)); err != nil || string(got) != plain {
		t.Fatalf("%s %v", got, err)
	}
	if got, err := unsealed([]byte(`{"a":{"x" : 1},` + pointer + `,"b":[1, 2]}`)); err != nil || string(got) != `{"a":{"x" : 1},"b":[1, 2]}` {
		t.Fatalf("%s %v", got, err)
	}
	if sealed([]byte(`{"keychainOverflow":null}`)) || sealed(nil) || !sealed([]byte(sealedAwayItem)) {
		t.Fatal("a pointer is one that is there")
	}
	if !sealedAway([]byte(sealedAwayItem)) || sealedAway([]byte(sealedWith(storeLogin("A", "R", 1, "1")))) {
		t.Fatal("sealed away is sealed with no login left")
	}
}

// `rota login <id>` is the way out of the hold it names, end to end. A sign-in
// begun with no word on it (a server's, an SDK caller's) finishes, and its login
// waits in the hold: nothing is written or deleted. Asked for the word, a
// sign-in over a sealed item is refused before anything begins, with the cost.
// Begun on the word, finishing it marks the home owed that login with the word
// beside it, and the next quiet launch writes it over the sealed item, without
// the pointer, says so once, and deletes the item and both slots.
func TestRotaLoginLiftsTheSealedHold(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	a.StagedWritten()
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := launchEnv(t, s, a); err != nil || len(deletes(k)) != 0 || len(*words) != 1 ||
		!strings.Contains((*words)[0], "`rota login 1`") {
		t.Fatalf("held first, with the way out: %v %v %q", err, deletes(k), *words)
	}
	signs := 0
	f.set(func(f *anthropic) {
		f.refresh = func() (int, any) {
			signs++
			r := "R-new" + strconv.Itoa(signs)
			return 200, map[string]any{"access_token": "A-new", "refresh_token": r, "expires_in": 3600,
				"account": map[string]string{"uuid": "u1", "email_address": "u1@x"}}
		}
	})
	finish := func(ctx context.Context) {
		t.Helper()
		l, err := s.BeginLoginFor(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, added, err := s.FinishLogin(context.Background(), l.ID, "CODE")
		if err != nil || added || got != a || a.Token.Refresh != "R-new"+strconv.Itoa(signs) {
			t.Fatalf("signed in again: %v %v %+v", err, added, got)
		}
		if a.Extra[signedInKey] != fingerprint(a.Token.Refresh) {
			t.Fatalf("the sign-in is owed to the home: %q", a.Extra[signedInKey])
		}
	}

	*words = nil
	finish(context.Background())
	if a.Extra[sealedAgreedKey] != "" {
		t.Fatal("no word was given")
	}
	if len(*words) != 1 || !wayOut((*words)[0], a.ID) {
		t.Fatalf("the hold is said as the sign-in finishes: %q", *words)
	}
	keptSealed(t, s, a, k, sealedAwayItem, words)

	_, err := s.BeginLoginFor(claudecode.AskSealed(context.Background()), a.ID)
	var refused *claudecode.SealedError
	if !errors.As(err, &refused) || !errors.Is(err, rota.ErrInvalidRequest) || refused.Account != a.ID ||
		!strings.Contains(err.Error(), "MCP server sign-ins and plugin secrets") {
		t.Fatalf("asked: refused, with the cost: %v", err)
	}
	if m, _ := s.loadPendings(); len(m) != 0 {
		t.Fatalf("and nothing begun: %v", m)
	}

	finish(claudecode.LetSealedGo(context.Background()))
	if a.Extra[sealedAgreedKey] != a.Extra[signedInKey] {
		t.Fatalf("the word is kept with the sign-in: %q", a.Extra[sealedAgreedKey])
	}
	*words = nil
	env, err := launchEnv(t, s, a)
	if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("on the stored login: %v %v", err, env)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
	r, doc := readLogin(t, home)
	if r != a.Token.Refresh || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("the new login, what the item showed beside it, no pointer: %v", doc)
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "MCP server sign-ins") {
		t.Fatalf("said exactly once: %q", *words)
	}
	if a.Extra[signedInKey] != "" || a.Extra[sealedAgreedKey] != "" || !a.StagedCurrent() {
		t.Fatal("the home holds the login, which is no longer owed")
	}
}

// The word is asked for only where it matters: a home whose item is not
// sealed begins the sign-in at once, and keeps no word; and a word kept for one
// sign-in lets nothing go for the next one, nor once the account has left the
// login it was given for.
func TestTheWordIsForASealedItemAndOneSignIn(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	svc := service(t, s.Home(a))
	k.items[svc] = storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
	if _, err := s.BeginLoginFor(claudecode.AskSealed(context.Background()), a.ID); err != nil {
		t.Fatalf("not sealed, not asked: %v", err)
	}
	b, err := s.loadBound()
	if err != nil || len(b) != 1 {
		t.Fatal(b, err)
	}
	for _, x := range b {
		if x.LetSealedGo != "" {
			t.Fatal("no word kept for an item that is not sealed")
		}
	}

	agree(s, a)
	if !sealedAgreed(a) {
		t.Fatal("agreed")
	}
	s.signedIn(a) // a later sign-in, or another home
	if sealedAgreed(a) || a.Extra[sealedAgreedKey] != "" {
		t.Fatal("the word went with the sign-in it was for")
	}
	agree(s, a)
	a.Token.Refresh = "R-rotated"
	if sealedAgreed(a) {
		t.Fatal("nor does it hold for a login the account has moved past")
	}
}

// Moving an account into rota's own home marks that home owed its login, as a
// sign-in does; a directory the person chose is never written, and is not.
func TestMovingIntoRotasOwnHomeOwesItTheLogin(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	a.StagedWritten()
	if err := s.MoveHome(context.Background(), a, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Extra[signedInKey]; ok {
		t.Fatal("a directory the person chose is owed nothing")
	}
	if err := s.MoveHome(context.Background(), a, ""); err != nil {
		t.Fatal(err)
	}
	if a.Extra[signedInKey] != fingerprint(a.Token.Refresh) || !owedLogin(a) {
		t.Fatalf("rota's own home is owed the account's login: %q", a.Extra[signedInKey])
	}
}

// A home only recorded as holding none of the account's login — as a rota from
// before this one records a home whose login Claude Code sealed away, at any
// listing — is not owed a write: the hold stays and nothing is written or
// deleted. Nor is a sign-in owed once the account's login is another than the
// one rota signed in on.
func TestARecordOfNoLoginIsNotASignIn(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1") // Staged "-", as adoption records it, and no sign-in behind it
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	check := func(what string) {
		t.Helper()
		*words = nil
		env, err := launchEnv(t, s, a)
		if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") || len(deletes(k)) != 0 {
			t.Fatalf("%s: held, nothing deleted: %v %v %v", what, err, env, deletes(k))
		}
		if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
			t.Fatalf("%s: nothing written", what)
		}
		if len(*words) != 1 || !strings.Contains((*words)[0], "`rota login 1`") {
			t.Fatalf("%s: the hold, and the way out: %q", what, *words)
		}
	}
	check("a record of no login")
	s.signedIn(a)
	a.Token.Refresh = "R-rotated" // the login rota signed in on has gone since
	check("a sign-in on another login")
}

// A launch whose login is near its end does not lead on a sealed item: Claude
// Code refreshes it there.
func TestALaunchDoesNotLeadOnASealedLogin(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
	s := openTemp(t)
	a := livingClaude(s, "u1")
	a.Token.ExpiresAt = later(10 * time.Minute)
	svc := service(t, s.Home(a))
	k.items[svc] = sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	overflowItems(k, svc)
	a.StagedWritten()
	env, err := launchEnv(t, s, a)
	if err != nil || hasVar(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("joins the home: %v %v", err, env)
	}
	if f.refreshes.Load() != 0 || len(deletes(k)) != 0 {
		t.Fatalf("no lead, nothing deleted: %d %v", f.refreshes.Load(), deletes(k))
	}
}

// A run without the home on an expired token is refused over a sealed item, and
// told why and what gets it going.
func TestARunWithoutTheHomeSaysWhyOverASealedItem(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
	s := openTemp(t)
	a := livingClaude(s, "u1")
	expire(a)
	svc := service(t, s.Home(a))
	k.items[svc] = sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	a.StagedWritten()
	_, _, err := s.prepare(context.Background(), a, false)
	if !errors.Is(err, rota.ErrBusy) || !strings.Contains(err.Error(), "sealed keychain item") ||
		!strings.Contains(err.Error(), "one run in its home") || !strings.Contains(err.Error(), "rota login --long") {
		t.Fatalf("refused, saying why and how out: %v", err)
	}
	if f.refreshes.Load() != 0 || len(deletes(k)) != 0 {
		t.Fatal("nothing refreshed or deleted")
	}
}

// A newer file beside an older sealed item: the item would have to go for
// Claude Code to read the file, and the slots with it, so without the person's
// word nothing goes, the file stays, and the hold says why. On the word the
// item goes, with both slots, the file stays as it is, and it is said once.
func TestAnOlderSealedItemGoesFromInFrontOfANewerFile(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	item := sealedWith(storeLogin("A-old", "R-old", later(-2*time.Hour), "1999999999000"))
	k.items[svc] = item
	overflowItems(k, svc)
	file := storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
	writeFile(t, filepath.Join(home, ".credentials.json"), file)
	a.StagedWritten()
	keptSealedOn(t, s, a, k, item, words, false) // Claude Code reads the older item, not the file
	if readFile(filepath.Join(home, ".credentials.json")) != file {
		t.Fatal("the file is as it was")
	}

	// Once the account's token has expired, nothing refreshes it there: the
	// launch is refused, naming what lets `rota run` start Claude Code for
	// /login rather than the run that was just refused.
	a.Token.ExpiresAt = later(-time.Hour)
	expired := storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
	writeFile(t, filepath.Join(home, ".credentials.json"), expired)
	*words = nil
	_, err := launchEnv(t, s, a)
	if !errors.Is(err, rota.ErrBusy) || !strings.Contains(err.Error(), "may not be presented now") ||
		!strings.Contains(err.Error(), "(`rota login --long`) lets `rota run 1` start Claude Code in its home, where /login") ||
		strings.Contains(err.Error(), "then /login") || len(*words) != 0 {
		t.Fatalf("refused, with what makes the run go, said once: %v %q", err, *words)
	}
	if got := deletes(k); len(got) != 0 || readFile(filepath.Join(home, ".credentials.json")) != expired {
		t.Fatalf("nothing deleted or written: %v", got)
	}
	writeFile(t, filepath.Join(home, ".credentials.json"), file)
	a.Token.ExpiresAt = later(time.Hour)

	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	a.Extra["refresh_token_expires_at"] = "2000000000000" // a sign-in of its own, after the home's grant
	agree(s, a)
	*words = nil
	if _, err := launchEnv(t, s, a); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
	if r, doc := readLogin(t, home); r != "R-new" || doc["keychainOverflow"] != nil {
		t.Fatalf("the file holds the login: %v", doc)
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "MCP server sign-ins") {
		t.Fatalf("said once: %q", *words)
	}
}

// A blanked sealed item in front of a file holding the account's current login
// would have to go for Claude Code to read the file: without the person's word
// nothing is refreshed, written or deleted, and the home is in the hold. On the
// word it is taken out of the way: what it kept goes into the file, without the
// pointer, and the item goes with both slots.
func TestABlankedSealedItemIsUncoveredWithoutItsPointer(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	item := sealedWith(storeLogin("", "", 0, "1999999999000"))
	k.items[svc] = item
	overflowItems(k, svc)
	file := `{"claudeAiOauth":` +
		`{"accessToken":"A-u1","refreshToken":"R-u1","expiresAt":` + strconv.FormatInt(a.Token.ExpiresAt, 10) +
		`,"refreshTokenExpiresAt":1999999999000}}`
	writeFile(t, filepath.Join(home, ".credentials.json"), file)
	a.StagedWritten()
	a.Extra[homeSyncedKey] = strconv.FormatInt(rota.NowMS(), 10)
	a.Extra[homeSyncedFPKey] = a.Staged
	alive(t, home, "sessions/1.json", os.Getpid()) // something alive, so mend would uncover it, not a launch's tidy
	if errs := s.Refresh(context.Background(), true, a); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := deletes(k); len(got) != 0 {
		t.Fatalf("nothing deleted: %v", got)
	}
	if v, _ := k.item(svc); v != item || readFile(filepath.Join(home, ".credentials.json")) != file {
		t.Fatal("the item and the file are as they were")
	}

	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	a.Extra["refresh_token_expires_at"] = "2000000000000" // a sign-in of its own, after the home's grant
	agree(s, a)
	if err := os.Remove(filepath.Join(home, "sessions", "1.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := launchEnv(t, s, a); err != nil {
		t.Fatal(err)
	}
	r, doc := readLogin(t, home)
	if r != "R-new" || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("the login, what the item kept, no pointer: %v", doc)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
}

// Taking a blanked login out of a sealed item would take the item away: without
// the person's word it is refused, and nothing is written or deleted. On it,
// it writes no pointer into the file, and the item goes with both slots.
func TestABlankTakenOutOfASealedItemLeavesNoPointer(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedWith(storeLogin("", "", 0, "1999999999000"))
	overflowItems(k, svc)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.claudeHome(a, false).dropBlank(); !errors.Is(err, errSealedKept) {
		t.Fatalf("refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) || len(deletes(k)) != 0 || len(*words) != 0 {
		t.Fatalf("nothing written, deleted or said: %v %v %q", err, deletes(k), *words)
	}
	agree(s, a)
	if err := s.claudeHome(a, false).dropBlank(); err != nil {
		t.Fatal(err)
	}
	_, doc := readLogin(t, home)
	if doc == nil || doc["claudeAiOauth"] != nil || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("what the item kept, without the login or the pointer: %v", doc)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) || len(*words) != 1 {
		t.Fatalf("the item, then both slots, said once: %v %q", got, *words)
	}
}

// Removing an account whose keychain item cannot be read takes it for sealed:
// the item, then both slots.
func TestRemovingAnUnreadableItemTriesBothSlots(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	svc := service(t, s.Home(a))
	k.items[svc] = storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
	overflowItems(k, svc)
	k.findCode = 36
	if err := s.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) || len(k.items) != 0 {
		t.Fatalf("the item, then both slots: %v %v", got, k.items)
	}
}

// A slot that will not go is said, and the write goes on: the item went, which
// is what the write needed.
func TestASlotThatWillNotGoIsSaidAndTheWriteGoesOn(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedWith(storeLogin("A-u0", "R-u0", a.Token.ExpiresAt, "1999999999000"))
	overflowItems(k, svc)
	k.onDelete = func(name string) {
		k.deleteCode = 0
		if strings.HasSuffix(name, "-overflow-a") {
			k.deleteCode = 36
		}
	}
	a.Extra["refresh_token_expires_at"] = "2000000000000"
	agree(s, a)
	if _, err := launchEnv(t, s, a); err != nil {
		t.Fatal(err)
	}
	if r, _ := readLogin(t, home); r != "R-u1" {
		t.Fatalf("written: %q", r)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("every slot tried: %v", got)
	}
	if _, ok := k.item(svc + "-overflow-a"); !ok || len(k.items) != 1 {
		t.Fatalf("only the slot that would not go is left: %v", k.items)
	}
	if len(*words) != 2 || !strings.Contains((*words)[0], svc+"-overflow-a") || !strings.Contains((*words)[1], "MCP server sign-ins") {
		t.Fatalf("the slot, then the sealed sections: %q", *words)
	}
}

// A rescue would write over a sealed item, so none is made: a home whose sealed
// item Claude Code blanked, or whose daemon gave up on the sealed login, is in
// the hold instead. A sweep and a forced listing present nothing, and write,
// delete and record nothing; the account is not dead.
func TestARescueIsNotMadeOverASealedItem(t *testing.T) {
	for _, c := range []struct {
		what string
		item func(a *rota.Account) string
		make func(t *testing.T, home string)
	}{
		{"blanked", func(*rota.Account) string { return sealedWith(clearedLogin) }, func(*testing.T, string) {}},
		{"stranded", func(a *rota.Account) string {
			return sealedWith(storeLogin(a.Token.Access, a.Token.Refresh, a.Token.ExpiresAt, "1999999999000"))
		}, func(t *testing.T, home string) {
			alive(t, home, "daemon.lock", os.Getpid())
			gaveUp(t, home, later(-30*time.Minute))
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			storedRouteHere(t)
			claudeWorld(t)
			k := fakeKeychain(t)
			f := fakeAnthropic(t)
			f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
			s := openTemp(t)
			a := livingClaude(s, "u1")
			a.Token.ExpiresAt = later(-time.Hour)
			home := s.Home(a)
			svc := service(t, home)
			item := c.item(a)
			k.items[svc] = item
			overflowItems(k, svc)
			a.StagedWritten()
			seenInSync(a)
			c.make(t, home)
			if errs := s.Maintain(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			if errs := s.Refresh(context.Background(), true, a); len(errs) != 0 {
				t.Fatal(errs)
			}
			if f.refreshes.Load() != 0 || a.Dead || a.Token.Refresh != "R-u1" {
				t.Fatalf("nothing presented: %d %v %q", f.refreshes.Load(), a.Dead, a.Token.Refresh)
			}
			if got := deletes(k); len(got) != 0 {
				t.Fatalf("nothing deleted: %v", got)
			}
			if v, _ := k.item(svc); v != item {
				t.Fatal("the item is as it was")
			}
			if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
				t.Fatal("nothing written")
			}
			if h := looked(t, s, a); !h.keptSealed || h.blanked || !wayOut(h.hold, 1) {
				t.Fatalf("the hold, and why: %q %v", h.hold, h.blanked)
			}
		})
	}
}

// A home held only because rota would write over its sealed item moves as any
// home does: moving out takes the item with both slots, as it always has.
func TestAHomeKeptForItsSealedItemStillMoves(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	svc := service(t, s.Home(a))
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	a.StagedWritten()
	s.signedIn(a) // owed, with no word
	if h := looked(t, s, a); !h.keptSealed {
		t.Fatalf("kept: %q", h.hold)
	}
	if err := s.MoveHome(context.Background(), a, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
}

// A home held over a sealed item Claude Code blanked has nothing to sign a run
// in with, so a launch runs on the account's own token, and nothing goes into
// the home. An expired token is presented under rescue's rule: the copy the home
// held, seen there a moment before the blank, and after that the account's own,
// which the home never held. A copy nobody saw there lately is not presented,
// and the launch is refused, saying why and the ways out.
func TestARunOverABlankedSealedItemGoesOnItsOwnToken(t *testing.T) {
	setup := func(t *testing.T, synced bool) (*Store, *rota.Account, *keychain, *anthropic, string, *[]string) {
		storedRouteHere(t)
		claudeWorld(t)
		k := fakeKeychain(t)
		f := fakeAnthropic(t)
		f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
		s := openTemp(t)
		words := said(s)
		a := livingClaude(s, "u1")
		a.Token.ExpiresAt = later(-time.Hour)
		svc := service(t, s.Home(a))
		item := sealedWith(clearedLogin)
		k.items[svc] = item
		overflowItems(k, svc)
		a.StagedWritten()
		if synced {
			seenInSync(a)
		}
		return s, a, k, f, item, words
	}
	untouched := func(t *testing.T, s *Store, a *rota.Account, k *keychain, item string) {
		t.Helper()
		if got := deletes(k); len(got) != 0 {
			t.Fatalf("nothing deleted: %v", got)
		}
		if v, _ := k.item(service(t, s.Home(a))); v != item {
			t.Fatal("the item is as it was")
		}
		if _, err := os.Stat(filepath.Join(s.Home(a), ".credentials.json")); !os.IsNotExist(err) {
			t.Fatal("nothing written into the home")
		}
	}

	t.Run("presented", func(t *testing.T) {
		s, a, k, f, item, words := setup(t, true)
		env, err := launchEnv(t, s, a)
		if err != nil || !slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=A-new") || f.refreshes.Load() != 1 || a.Token.Refresh != "R-new" {
			t.Fatalf("on its own token, refreshed once: %v %d %q %v", err, f.refreshes.Load(), a.Token.Refresh, env)
		}
		untouched(t, s, a, k, item)
		if len(*words) != 1 || !wayOut((*words)[0], a.ID) {
			t.Fatalf("the hold, said once: %q", *words)
		}

		f.set(func(f *anthropic) { f.refresh = refreshesTo("A-2", "R-2") })
		expire(a)
		env, err = launchEnv(t, s, a)
		if err != nil || !slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=A-2") || f.refreshes.Load() != 2 || a.Dead {
			t.Fatalf("its own token, which the home never held, again: %v %d %v", err, f.refreshes.Load(), env)
		}
		untouched(t, s, a, k, item)
	})

	// Each of these presents nothing. Most leave the launch refused with the
	// hold's reason, naming what lets `rota run` start Claude Code there for
	// /login rather than `rota run` alone, which is what was refused.
	for _, c := range []struct {
		what    string
		synced  bool
		make    func(t *testing.T, s *Store, a *rota.Account, k *keychain)
		refused bool
	}{
		{"not seen lately", false, func(*testing.T, *Store, *rota.Account, *keychain) {}, true},
		{"a live session, seen in sync", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			alive(t, s.Home(a), "sessions/1.json", os.Getpid())
		}, true},
		{"a sign-in not written in, something alive", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			a.Token = rota.Token{Access: "A-in", Refresh: "R-in", ExpiresAt: later(-time.Minute), Scopes: []string{"user:inference"}}
			s.signedIn(a) // Staged "-": the home never held this token, but what is alive there may hold another
			alive(t, s.Home(a), "sessions/1.json", os.Getpid())
		}, true},
		{"a later login of its own beside it", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			setExtra(a, refreshUntilKey, "1999999999000")
			writeFile(t, filepath.Join(s.Home(a), ".credentials.json"),
				storeLogin("A-later", "R-later", later(2*time.Hour), "1999999999000"))
		}, true},
		{"Claude Code refreshing there", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			if err := os.MkdirAll(filepath.Join(s.Home(a), claudeRefreshLock), 0o700); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"its login past its end", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			setExtra(a, refreshUntilKey, strconv.FormatInt(later(-time.Minute), 10))
		}, true},
		{"something alive by the time the lock is held", true, func(t *testing.T, s *Store, a *rota.Account, _ *keychain) {
			lockTaken = func(home string) { alive(t, home, "sessions/1.json", os.Getpid()) }
			t.Cleanup(func() { lockTaken = nil })
		}, true},
		{"a login in the item by the time the lock is held", true, func(t *testing.T, s *Store, a *rota.Account, k *keychain) {
			login := sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
			lockTaken = func(string) { k.mu.Lock(); k.items[service(t, s.Home(a))] = login; k.mu.Unlock() }
			t.Cleanup(func() { lockTaken = nil })
		}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			s, a, k, f, _, _ := setup(t, c.synced)
			c.make(t, s, a, k)
			_, err := launchEnv(t, s, a)
			if f.refreshes.Load() != 0 {
				t.Fatalf("nothing presented: %d %v", f.refreshes.Load(), err)
			}
			if c.refused && (!errors.Is(err, rota.ErrBusy) || !strings.Contains(err.Error(), "may not be presented now") ||
				!strings.Contains(err.Error(), "(`rota login --long`) lets `rota run 1` start Claude Code in its home, where /login") ||
				strings.Contains(err.Error(), "then /login")) {
				t.Fatalf("refused, with the hold and what makes the run go: %v", err)
			}
			if got := deletes(k); len(got) != 0 {
				t.Fatalf("nothing deleted: %v", got)
			}
		})
	}
}

// A home held over a sealed item whose login rota refreshed away holds nothing
// to sign a run in with either: a launch runs on the account's own token, which
// the home never held, refreshed for it in a quiet home, and writes nothing.
func TestARunOverASpentSealedItemGoesOnItsOwnToken(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	f.set(func(f *anthropic) { f.refresh = refreshesTo("A-new", "R-new") })
	s := openTemp(t)
	a := livingClaude(s, "u1")
	expire(a)
	home := s.Home(a)
	svc := service(t, home)
	item := sealedWith(storeLogin("A-old", "R-old", later(time.Hour), "1999999999000"))
	k.items[svc] = item
	overflowItems(k, svc)
	a.Staged = fingerprint("R-old") // what rota wrote there, and refreshed past since
	env, err := launchEnv(t, s, a)
	if err != nil || !slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=A-new") || f.refreshes.Load() != 1 {
		t.Fatalf("on its own token, refreshed once: %v %d %v", err, f.refreshes.Load(), env)
	}
	if v, _ := k.item(svc); v != item || len(deletes(k)) != 0 {
		t.Fatal("the item is as it was")
	}
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("nothing written into the home")
	}
}

// tidy leaves a sealed item, and a file in front of it, alone without the
// person's word; a file older than a sealed item is still stale, and goes.
func TestTidyKeepsASealedItemAndDropsAnOlderFile(t *testing.T) {
	t.Run("a file in front of a blanked sealed item", func(t *testing.T) {
		storedRouteHere(t)
		claudeWorld(t)
		k := fakeKeychain(t)
		s := openTemp(t)
		words := said(s)
		a := livingClaude(s, "u1")
		home := s.Home(a)
		svc := service(t, home)
		k.items[svc] = sealedWith(storeLogin("", "", 0, "1999999999000"))
		overflowItems(k, svc)
		file := storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
		writeFile(t, filepath.Join(home, ".credentials.json"), file)
		a.StagedWritten()
		seenInSync(a)
		s.claudeHome(a, false).tidy()
		if got := deletes(k); len(got) != 0 || len(*words) != 0 || readFile(filepath.Join(home, ".credentials.json")) != file {
			t.Fatalf("left alone, nothing tried: %v %q", got, *words)
		}
	})
	t.Run("an older file behind a sealed item", func(t *testing.T) {
		storedRouteHere(t)
		claudeWorld(t)
		k := fakeKeychain(t)
		s := openTemp(t)
		a := livingClaude(s, "u1")
		home := s.Home(a)
		svc := service(t, home)
		item := sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
		k.items[svc] = item
		overflowItems(k, svc)
		writeFile(t, filepath.Join(home, ".credentials.json"), storeLogin("A-old", "R-old", later(-48*time.Hour), "1999999999000"))
		a.StagedWritten()
		s.claudeHome(a, false).tidy()
		if _, err := os.Stat(filepath.Join(home, ".credentials.json")); !os.IsNotExist(err) {
			t.Fatal("the stale file goes")
		}
		if v, _ := k.item(svc); v != item || len(deletes(k)) != 0 {
			t.Fatal("and the item stays")
		}
	})
}

// A sealed home holding the login rota refreshed away, or owed a write rota
// could not make, is held: nothing is written or deleted. A spent login is
// nothing to join, so a launch runs on the account's own token; a home that
// still holds the account's current login is joined as it is.
func TestASpentOrOwedHomeOverASealedItemIsHeld(t *testing.T) {
	t.Run("spent", func(t *testing.T) {
		storedRouteHere(t)
		claudeWorld(t)
		k := fakeKeychain(t)
		f := fakeAnthropic(t)
		s := openTemp(t)
		words := said(s)
		a := livingClaude(s, "u1")
		svc := service(t, s.Home(a))
		item := sealedWith(storeLogin("A-old", "R-old", later(time.Hour), "1999999999000"))
		k.items[svc] = item
		overflowItems(k, svc)
		a.Staged = fingerprint("R-old") // the home holds what rota wrote there, and refreshed past since
		if h := looked(t, s, a); !h.keptSealed || !h.spent || h.usable {
			t.Fatalf("held, spent, nothing to join: %q %v %v", h.hold, h.spent, h.usable)
		}
		keptSealedOn(t, s, a, k, item, words, false)
		if f.refreshes.Load() != 0 {
			t.Fatal("nothing refreshed")
		}
	})
	t.Run("owed a write", func(t *testing.T) {
		storedRouteHere(t)
		claudeWorld(t)
		k := fakeKeychain(t)
		fakeAnthropic(t)
		s := openTemp(t)
		words := said(s)
		a := livingClaude(s, "u1")
		svc := service(t, s.Home(a))
		// rota refreshed, and the refresh token did not rotate: the home holds
		// the account's login with the access token before, and is owed the new.
		item := sealedWith(storeLogin("A-u0", "R-u1", a.Token.ExpiresAt-int64(time.Hour/time.Millisecond), "1999999999000"))
		k.items[svc] = item
		overflowItems(k, svc)
		a.StagedWritten()
		setExtra(a, seedOwedKey, "1")
		if errs := s.Maintain(context.Background()); len(errs) != 0 {
			t.Fatal(errs)
		}
		if h := looked(t, s, a); !h.keptSealed || !h.usable {
			t.Fatalf("held, the login there usable: %q %v", h.hold, h.usable)
		}
		keptSealed(t, s, a, k, item, words)
	})
}

// The word is for the home it was given for: a sign-in begun on it and
// finished once the account's home is another lets nothing go, and the hold
// is said instead.
func TestAWordForAnotherHomeLetsNothingGo(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	f := fakeAnthropic(t)
	s := openTemp(t)
	words := said(s)
	a := livingClaude(s, "u1")
	svc := service(t, s.Home(a))
	k.items[svc] = sealedAwayItem
	overflowItems(k, svc)
	f.set(func(f *anthropic) {
		f.refresh = func() (int, any) {
			return 200, map[string]any{"access_token": "A-new", "refresh_token": "R-new", "expires_in": 3600,
				"account": map[string]string{"uuid": "u1", "email_address": "u1@x"}}
		}
	})
	l, err := s.BeginLoginFor(claudecode.LetSealedGo(context.Background()), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.loadBound()
	if err != nil || b[l.ID].LetSealedGo != s.Home(a) {
		t.Fatalf("the word names the home: %+v %v", b, err)
	}
	x := b[l.ID]
	x.LetSealedGo = filepath.Join(t.TempDir(), "claude-1") // as though the account had another home then
	b[l.ID] = x
	m, _ := s.loadPendings()
	if err := s.saveBound(b, m, ""); err != nil {
		t.Fatal(err)
	}
	*words = nil
	if _, _, err := s.FinishLogin(context.Background(), l.ID, "CODE"); err != nil {
		t.Fatal(err)
	}
	if a.Extra[sealedAgreedKey] != "" || sealedAgreed(a) {
		t.Fatal("no word for this home")
	}
	if len(*words) != 1 || !wayOut((*words)[0], a.ID) {
		t.Fatalf("the hold is said: %q", *words)
	}
}
