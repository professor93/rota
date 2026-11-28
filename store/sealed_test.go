package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	a.StagedSuperseded()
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
	if !a.StagedCurrent() || f.refreshes.Load() != 0 {
		t.Fatal("the home holds the account's login, and nothing was refreshed for it")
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
	a.StagedSuperseded()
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
