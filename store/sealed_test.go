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

// A sign-in with rota over a home whose login Claude Code sealed away is what
// the home is owed: the next launch writes it, with no pointer in the file and
// everything else the item showed kept, says once that the sealed sections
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

	// What finishing `rota login` leaves on the account.
	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	s.signedIn(a)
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
	if !a.StagedCurrent() || f.refreshes.Load() != 0 || a.Extra[signedInKey] != "" {
		t.Fatal("the home holds the account's login, nothing was refreshed for it, and the sign-in is no longer owed")
	}
}

// A sealed item that still holds a login is written over by a sign-in the same
// way.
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
	k.items[svc] = sealedWith(storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000"))
	k.items[svc+"-overflow-b"] = "sealed-b" // one slot only: the other is not there, which is fine
	a.Token = rota.Token{Access: "A-new", Refresh: "R-new", ExpiresAt: later(time.Hour), Scopes: []string{"user:inference"}}
	a.Extra["refresh_token_expires_at"] = "2000000000000" // a sign-in of its own, after the home's grant
	s.signedIn(a)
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

// `rota login <id>` is the way out of the hold it names, end to end: finishing
// the sign-in marks the home owed that login, and the next quiet launch writes it
// over the sealed item, without the pointer, says so once, and deletes the item
// and both slots.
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

	l, err := s.BeginLoginFor(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.set(func(f *anthropic) {
		f.refresh = func() (int, any) {
			return 200, map[string]any{"access_token": "A-new", "refresh_token": "R-new", "expires_in": 3600,
				"account": map[string]string{"uuid": "u1", "email_address": "u1@x"}}
		}
	})
	got, added, err := s.FinishLogin(context.Background(), l.ID, "CODE")
	if err != nil || added || got != a || a.Token.Refresh != "R-new" {
		t.Fatalf("signed in again: %v %v %+v", err, added, got)
	}
	if a.Extra[signedInKey] != fingerprint("R-new") {
		t.Fatalf("the sign-in is owed to the home: %q", a.Extra[signedInKey])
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
	if r != "R-new" || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("the new login, what the item showed beside it, no pointer: %v", doc)
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "MCP server sign-ins") {
		t.Fatalf("said exactly once: %q", *words)
	}
	if a.Extra[signedInKey] != "" || !a.StagedCurrent() {
		t.Fatal("the home holds the login, which is no longer owed")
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

// A newer file beside an older sealed item: the item goes, with both slots, so
// Claude Code reads the file; the file stays as it is, and it is said once.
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
	k.items[svc] = sealedWith(storeLogin("A-old", "R-old", later(-2*time.Hour), "1999999999000"))
	overflowItems(k, svc)
	file := storeLogin("A-u1", "R-u1", a.Token.ExpiresAt, "1999999999000")
	writeFile(t, filepath.Join(home, ".credentials.json"), file)
	a.StagedWritten()
	if _, err := launchEnv(t, s, a); err != nil {
		t.Fatal(err)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
	if readFile(filepath.Join(home, ".credentials.json")) != file {
		t.Fatal("the file is as it was")
	}
	if len(*words) != 1 || !strings.Contains((*words)[0], "MCP server sign-ins") {
		t.Fatalf("said once: %q", *words)
	}
}

// A blanked sealed item in front of a file holding the account's current login
// is taken out of the way: what it kept goes into the file, without the pointer,
// and the item goes with both slots.
func TestABlankedSealedItemIsUncoveredWithoutItsPointer(t *testing.T) {
	storedRouteHere(t)
	claudeWorld(t)
	k := fakeKeychain(t)
	fakeAnthropic(t)
	s := openTemp(t)
	a := livingClaude(s, "u1")
	home := s.Home(a)
	svc := service(t, home)
	k.items[svc] = sealedWith(storeLogin("", "", 0, "1999999999000"))
	overflowItems(k, svc)
	writeFile(t, filepath.Join(home, ".credentials.json"), `{"claudeAiOauth":`+
		`{"accessToken":"A-u1","refreshToken":"R-u1","expiresAt":`+strconv.FormatInt(a.Token.ExpiresAt, 10)+
		`,"refreshTokenExpiresAt":1999999999000}}`)
	a.StagedWritten()
	a.Extra[homeSyncedKey] = strconv.FormatInt(rota.NowMS(), 10)
	a.Extra[homeSyncedFPKey] = a.Staged
	alive(t, home, "sessions/1.json", os.Getpid()) // something alive, so mend uncovers it, not a launch's tidy
	if errs := s.Refresh(context.Background(), true, a); len(errs) != 0 {
		t.Fatal(errs)
	}
	r, doc := readLogin(t, home)
	if r != "R-u1" || doc["keychainOverflow"] != nil || doc["mcpOAuth"] == nil {
		t.Fatalf("the login, what the item kept, no pointer: %v", doc)
	}
	if got := deletes(k); !slices.Equal(got, sealedDeletes(svc)) {
		t.Fatalf("the item, then both slots: %v", got)
	}
}

// Taking a blanked login out of a sealed item writes no pointer into the file,
// and the item goes with both slots.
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
	s.signedIn(a)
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
