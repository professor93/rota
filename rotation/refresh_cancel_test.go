package rotation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/store"
)

// heldRefresh is a store over one claude account, expired, its login kept in
// its home as rota wrote it there and nothing alive in the home; and a
// provider that rotates the login when the refresh arrives and holds its
// answer until letGo. arrived is told of each refresh token presented,
// abandoned of each answer rota stopped waiting for — a token lost.
type heldRefresh struct {
	dir, home string
	arrived   chan string
	abandoned chan string
	letGo     func()

	mu        sync.Mutex
	presented []string
}

func newHeldRefresh(t *testing.T) *heldRefresh {
	t.Helper()
	h := &heldRefresh{arrived: make(chan string, 4), abandoned: make(chan string, 4)}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var req struct {
				Refresh string `json:"refresh_token"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			h.mu.Lock()
			h.presented = append(h.presented, req.Refresh)
			h.mu.Unlock()
			h.arrived <- req.Refresh
			select {
			case <-release:
			case <-r.Context().Done():
				h.abandoned <- req.Refresh
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "A1", "refresh_token": "R1", "expires_in": 28800})
		case "/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{"five_hour": map[string]any{"utilization": 10}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	var once sync.Once
	h.letGo = func() { once.Do(func() { close(release) }) }
	t.Cleanup(h.letGo) // runs before Close, which would wait on a held answer
	for _, e := range []struct {
		p   *string
		url string
	}{{&rota.ClaudeEndpoints.Token, srv.URL + "/token"}, {&rota.ClaudeEndpoints.Usage, srv.URL + "/usage"}} {
		old := *e.p
		*e.p = e.url
		t.Cleanup(func() { *e.p = old })
	}

	h.dir = filepath.Join(t.TempDir(), "rota")
	expired := time.Now().Add(-time.Minute).UnixMilli()
	a := &rota.Account{ID: 1, Provider: "claude", UUID: "u1", Email: "u1@x", Order: 1,
		Token: rota.Token{Access: "A0", Refresh: "R0", ExpiresAt: expired, Scopes: []string{"user:inference"}},
		Extra: map[string]string{"refresh_token_expires_at": "1999999999000", "subscription_type": "max", "route": "stored"}}
	a.StagedWritten()
	h.home = filepath.Join(h.dir, "homes", "claude-1")
	if err := os.MkdirAll(h.home, 0o700); err != nil {
		t.Fatal(err)
	}
	login, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": "A0", "refreshToken": "R0",
		"expiresAt": expired, "refreshTokenExpiresAt": int64(1999999999000), "scopes": []string{"user:inference"}}})
	if err := os.WriteFile(filepath.Join(h.home, ".credentials.json"), login, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"accounts": []*rota.Account{a}, "nextId": 2})
	if err := os.WriteFile(filepath.Join(h.dir, "accounts.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// arrival waits for the refresh to reach the provider.
func (h *heldRefresh) arrival(t *testing.T) {
	t.Helper()
	select {
	case <-h.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("no refresh reached the provider")
	}
}

// notAbandoned gives a refresh cancelled with its caller the time to show
// itself, and fails if one does.
func (h *heldRefresh) notAbandoned(t *testing.T) {
	t.Helper()
	select {
	case rt := <-h.abandoned:
		t.Fatalf("rota gave up on the provider's answer to %s, which has rotated it: the new token is lost", rt)
	case <-time.After(300 * time.Millisecond):
	}
}

// kept checks that the store and the home hold the refreshed login, and that
// R0 was presented once.
func (h *heldRefresh) kept(t *testing.T) {
	t.Helper()
	st, err := store.Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	saved := st.Find(1)
	st.Close()
	if saved == nil || saved.Token.Refresh != "R1" {
		t.Errorf("the store holds %+v, not the refreshed login", saved)
	}
	if runtime.GOOS != "windows" { // no login is kept in a home there
		raw, _ := os.ReadFile(filepath.Join(h.home, ".credentials.json"))
		var doc struct {
			Login struct {
				Refresh string `json:"refreshToken"`
			} `json:"claudeAiOauth"`
		}
		_ = json.Unmarshal(raw, &doc)
		if doc.Login.Refresh != "R1" {
			t.Errorf("the home holds %q, not the refreshed login", doc.Login.Refresh)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.presented) != 1 || h.presented[0] != "R0" {
		t.Errorf("presented %v, want R0 once", h.presented)
	}
}

type choice struct {
	a   *rota.Account
	err error
}

// The rotation reads usage before it chooses, and a token that has expired is
// refreshed for that reading. Its caller giving up on the choice — a request
// that hung up — does not give up on that refresh: the provider has rotated
// the login by the time it answers, and the answer is the only copy of the
// new token. rota waits for it, saves it and writes it into the home, and the
// token is presented once. The caller who gave up is then handed no account,
// only its context's error, so nothing is started for nobody.
func TestChooseKeepsTheRefreshItsCallerGaveUpOn(t *testing.T) {
	h := newHeldRefresh(t)
	st, err := store.Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	chosen := make(chan choice, 1)
	go func() {
		a, err := Choose(ctx, st, 0)
		chosen <- choice{a, err}
	}()
	h.arrival(t)
	giveUp()
	h.notAbandoned(t)
	select {
	case c := <-chosen:
		t.Fatalf("Choose returned %v, %v before the refresh under way was answered", c.a, c.err)
	default:
	}
	h.letGo()
	select {
	case c := <-chosen:
		if c.a != nil || !errors.Is(c.err, context.Canceled) {
			t.Errorf("a caller who gave up was handed %v, %v; want no account and context.Canceled", c.a, c.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Choose did not return once the refresh was answered")
	}
	st.Close()
	h.kept(t)
}

// Another caller waiting for the store while the first one's refresh is
// answered is not cut short by the first one going away: once the first lets
// go of the store, the second chooses on the token that refresh saved, and
// presents nothing again.
func TestAChoiceAbandonedMidRefreshLeavesTheNextCallerItsAccount(t *testing.T) {
	h := newHeldRefresh(t)
	st, err := store.Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	first := make(chan choice, 1)
	go func() {
		a, err := Choose(ctx, st, 0)
		st.Close()
		first <- choice{a, err}
	}()
	h.arrival(t)
	second := make(chan choice, 1)
	go func() {
		st, err := store.Open(h.dir) // waits for the first caller's lock
		if err != nil {
			second <- choice{nil, err}
			return
		}
		defer st.Close()
		a, err := Choose(context.Background(), st, 0)
		second <- choice{a, err}
	}()
	giveUp()
	h.notAbandoned(t)
	h.letGo()
	for _, c := range []struct {
		name string
		ch   chan choice
	}{{"the first", first}, {"the second", second}} {
		select {
		case got := <-c.ch:
			switch {
			case c.name == "the first" && (got.a != nil || !errors.Is(got.err, context.Canceled)):
				t.Errorf("the caller who gave up was handed %v, %v", got.a, got.err)
			case c.name == "the second" && (got.err != nil || got.a == nil || got.a.ID != 1 || got.a.Token.Refresh != "R1"):
				t.Errorf("the caller still waiting was handed %+v, %v; want account 1 on R1", got.a, got.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s caller's Choose did not return", c.name)
		}
	}
	h.kept(t)
}

// A caller already gone before the rotation chooses is handed its context's
// error, and nothing is refreshed for it. An account named by id is only
// looked up, so it is handed back as it always was: a PATCH or DELETE by id
// does not depend on it.
func TestChooseForACallerAlreadyGoneRefreshesNothing(t *testing.T) {
	h := newHeldRefresh(t)
	st, err := store.Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, giveUp := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer giveUp()
	if a, err := Choose(ctx, st, 0); a != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the rotation's choice for a caller gone handed %v, %v; want no account and the deadline", a, err)
	}
	if a, err := Choose(ctx, st, 1); err != nil || a == nil || a.ID != 1 {
		t.Errorf("Choose(1) for a caller gone handed %v, %v; want account 1, looked up as before", a, err)
	}
	select {
	case rt := <-h.arrived:
		t.Errorf("a choice for a caller already gone presented %s", rt)
	default:
	}
}
