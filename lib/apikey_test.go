package rota

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Made-up credentials in the shapes Claude Code itself tells apart: it reads
// the three characters after "sk-ant-" as "api" for a Console key and "oat"
// for an OAuth token. None of them is anybody's.
const (
	testKey      = "sk-ant-api03-TESTONLY-not-a-real-key-0000000000-WXYZ"
	testOtherKey = "sk-ant-api03-TESTONLY-another-made-up-key-1111-ABCD"
	testSetup    = "sk-ant-oat01-TESTONLY-not-a-real-setup-token-2222"
	// A Console personal key and another kind of Console key in a shape of
	// its own (made-up shapes: the code reads no prefix of either); then a
	// refresh token, a claude.ai session cookie and an Admin API key, none of
	// which is a key Claude Code runs on or a setup token.
	testUserKey    = "sk-ant-usr-TESTONLY-not-a-real-personal-key-3333"
	testServiceKey = "sk-ant-svc01-TESTONLY-not-a-real-service-key-4444"
	testRefresh    = "sk-ant-ort01-TESTONLY-not-a-real-refresh-token-5555"
	testSession    = "sk-ant-sid01-TESTONLY-not-a-real-session-cookie-6666"
	testAdminKey   = "sk-ant-admin01-TESTONLY-not-a-real-admin-key-7777"
)

// noSecret fails when a credential appears in something a person or a log
// could read.
func noSecret(t *testing.T, where, s string, secrets ...string) {
	t.Helper()
	for _, x := range secrets {
		if strings.Contains(s, x) || strings.Contains(s, x[len(x)/2:]) {
			t.Fatalf("%s carries the credential: %q", where, s)
		}
	}
}

// A key is asked about once, at login, the way the API itself is called: the
// key in x-api-key and a version header, never as a bearer token.
func TestClaudeKeyLoginAsksTheAPIOnce(t *testing.T) {
	f := newFakeServer(t, false)
	setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
	f.reply["/v1/models"] = func(r *http.Request, _ map[string]any) (int, any) {
		if k := r.Header.Get("x-api-key"); r.Method != "GET" || (k != testKey && k != testOtherKey) ||
			r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" {
			t.Errorf("the key must travel as x-api-key with a version and no bearer (%s)", r.Method)
		}
		return 200, map[string]any{"data": []any{}}
	}
	tok, unverified, err := Paste(context.Background(), "claude", "  "+testKey+"\n")
	if err != nil || unverified != nil {
		t.Fatalf("a good key must be taken: %v %v", err, unverified)
	}
	if tok.Access != testKey || tok.Credential != credentialAPIKey || tok.Refresh != "" || tok.ExpiresAt != 0 {
		t.Fatalf("the token is the key itself, which never expires: %+v", tok)
	}
	if f.count("/v1/models") != 1 {
		t.Fatalf("one question, got %d", f.count("/v1/models"))
	}
	again, _, _ := Paste(context.Background(), "claude", testKey)
	other, _, _ := Paste(context.Background(), "claude", testOtherKey)
	if tok.Identity == nil || !strings.HasPrefix(tok.Identity.UUID, "apikey-") || tok.Identity.Email != "" {
		t.Fatalf("a key's identity is a fingerprint of it, and it has no e-mail: %+v", tok.Identity)
	}
	if again.Identity.UUID != tok.Identity.UUID || other.Identity.UUID == tok.Identity.UUID {
		t.Fatalf("the same key is the same account and another is another: %s %s %s",
			tok.Identity.UUID, again.Identity.UUID, other.Identity.UUID)
	}
	noSecret(t, "the uuid", tok.Identity.UUID, testKey)
}

// Only the API's own refusal refuses a key. Anything else — a server error,
// a timeout, no network — takes it, and says it was not checked.
func TestClaudeKeyIsRefusedOnlyBy401And403(t *testing.T) {
	for _, status := range []int{401, 403} {
		f := newFakeServer(t, false)
		setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
		f.reply["/v1/models"] = func(*http.Request, map[string]any) (int, any) {
			return status, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key ` + testKey + `"}}`
		}
		tok, _, err := Paste(context.Background(), "claude", testKey)
		if tok != nil || !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%d must refuse the key: %+v %v", status, tok, err)
		}
		if !strings.Contains(err.Error(), "refused") {
			t.Fatalf("the refusal must say so: %v", err)
		}
		noSecret(t, "the refusal", err.Error(), testKey)
	}

	// The slow handler outlives the check that gave up on it, on a goroutine
	// of its own; it is counted atomically and waited for before the test
	// moves on, so nothing it touches is touched by the next case too.
	var slow atomic.Int64
	slowDone := make(chan struct{}, 4)
	for _, c := range []struct {
		name  string
		reply func(*http.Request, map[string]any) (int, any)
	}{
		{"500", func(*http.Request, map[string]any) (int, any) { return 500, testKey }},
		{"429", func(*http.Request, map[string]any) (int, any) { return 429, nil }},
		{"slow", func(*http.Request, map[string]any) (int, any) {
			defer func() { slowDone <- struct{}{} }()
			slow.Add(1)
			time.Sleep(300 * time.Millisecond)
			return 200, nil
		}},
	} {
		f := newFakeServer(t, false)
		setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
		f.reply["/v1/models"] = c.reply
		// The caller's deadline bounds the check, as much as lib's own does.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		tok, unverified, err := Paste(ctx, "claude", testKey)
		cancel()
		if err != nil || tok == nil || unverified == nil {
			t.Fatalf("%s must take the key unchecked: %+v %v %v", c.name, tok, unverified, err)
		}
		noSecret(t, c.name+"'s warning", unverified.Error(), testKey)
		if c.name == "slow" {
			<-slowDone
			if n := slow.Load(); n != 1 {
				t.Fatalf("the slow check was asked %d times", n)
			}
		}
	}
	// Nothing answers at all.
	setURL(t, &ClaudeModelsEndpoint, "http://127.0.0.1:1/unreachable")
	tok, unverified, err := Paste(context.Background(), "claude", testKey)
	if err != nil || tok == nil || unverified == nil {
		t.Fatalf("an unreachable API must take the key unchecked: %v %v", unverified, err)
	}
}

// A redirect is not followed: a header carrying the key would go along to
// wherever it points.
func TestClaudeKeyCheckFollowsNoRedirect(t *testing.T) {
	elsewhere := 0
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere++
		w.WriteHeader(200)
	}))
	t.Cleanup(away.Close)
	here := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, away.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(here.Close)
	setURL(t, &ClaudeModelsEndpoint, here.URL+"/v1/models")
	_, unverified, err := Paste(context.Background(), "claude", testKey)
	if err != nil || unverified == nil {
		t.Fatalf("a redirect is an answer that checks nothing: %v %v", unverified, err)
	}
	if elsewhere != 0 {
		t.Fatal("the key followed a redirect to another server")
	}
}

// The prefix says which credential was pasted, and anything that is neither
// is refused with a sentence — never by echoing what was pasted.
func TestClaudePasteRefusesWhatIsNeither(t *testing.T) {
	for in, want := range map[string]string{
		"sk-proj-TESTONLY":                   "neither",
		"nonsense-TESTONLY":                  "neither",
		"":                                   "nothing",
		"sk-ant-api03-TESTONLY with a space": "letters",
		"sk-ant-api03-TESTONLY\nX=1":         "letters",
	} {
		_, _, err := Paste(context.Background(), "claude", in)
		if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: want a refusal naming %q, got %v", in, want, err)
		}
		if in != "" {
			noSecret(t, "the refusal", err.Error(), in)
		}
	}
	for _, s := range []string{testKey, testSetup} {
		if _, _, err := Paste(context.Background(), "codex", s); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("a provider that takes nothing pasted says so: %v", err)
		}
	}
}

// Every Console key is a key, whatever follows "sk-ant-": a personal key and
// any other kind but a setup token's or a refresh token's go to the model
// list as a key does, are named by their fingerprint, and are refused only by
// the API's own 401 or 403 — never repeated, whatever the API answered.
func TestEveryKindOfConsoleKeyIsAKey(t *testing.T) {
	for _, key := range []string{testUserKey, testServiceKey} {
		f := newFakeServer(t, false)
		setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
		f.reply["/v1/models"] = func(r *http.Request, _ map[string]any) (int, any) {
			if r.Header.Get("x-api-key") != key || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" {
				t.Errorf("the key must travel as x-api-key with a version and no bearer")
			}
			return 200, map[string]any{"data": []any{}}
		}
		tok, unverified, err := Paste(context.Background(), "claude", " "+key+"\n")
		if err != nil || unverified != nil {
			t.Fatalf("a Console key must be taken: %v %v", err, unverified)
		}
		if tok.Access != key || tok.Credential != credentialAPIKey || tok.Refresh != "" || tok.ExpiresAt != 0 ||
			tok.Identity == nil || tok.Identity.UUID != "apikey-"+fingerprint(key) {
			t.Fatalf("a Console key is an API key like any other: %+v", tok)
		}
		if n := f.count("/v1/models"); n != 1 {
			t.Fatalf("one question, got %d", n)
		}
		if a := NewAccount(3, "claude", tok); !a.APIKey() || a.Label() != "api key ..."+key[len(key)-4:] {
			t.Fatalf("it makes an account on a key: %v %q", a.APIKey(), a.Label())
		}

		for _, status := range []int{401, 403, 500} {
			f.reply["/v1/models"] = func(*http.Request, map[string]any) (int, any) {
				return status, `{"type":"error","error":{"message":"invalid x-api-key ` + key + `"}}`
			}
			tok, unverified, err := Paste(context.Background(), "claude", key)
			switch {
			case status == 500 && (err != nil || tok == nil || unverified == nil):
				t.Fatalf("500 takes the key unchecked: %+v %v %v", tok, unverified, err)
			case status == 500:
				noSecret(t, "the warning", unverified.Error(), key)
			case tok != nil || !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "refused"):
				t.Fatalf("%d refuses the key: %+v %v", status, tok, err)
			default:
				noSecret(t, "the refusal", err.Error(), key)
			}
		}

		tok, err = PasteLong("claude", key)
		if tok != nil || !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "Console API key") {
			t.Fatalf("a Console key is no setup token: %v", err)
		}
		noSecret(t, "the refusal", err.Error(), key)
	}
}

// A refresh token, a claude.ai session cookie and an Admin API key are none of
// them a key Claude Code runs on nor a setup token, and each is refused by
// its prefix, whatever the case of its kind, in a sentence that names it,
// wherever it is pasted, before it goes anywhere. So is a paste of two
// credentials run together.
func TestWhatIsNeitherAKeyNorASetupTokenIsRefusedBeforeItGoesAnywhere(t *testing.T) {
	f := newFakeServer(t, false)
	setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
	refresh := "this is a refresh token, not a key or a setup token"
	session := "this is a claude.ai session cookie, not a key or a setup token"
	admin := "this is an Admin API key, which cannot run Claude Code; use a Console API key"
	two := "that holds two keys; paste one"
	for in, want := range map[string]string{
		testRefresh:  refresh,
		testSession:  session,
		testAdminKey: admin,
		// Whatever the case of the kind.
		"sk-ant-ORT01-TESTONLY-not-a-real-refresh-token-5555":  refresh,
		"sk-ant-SID01-TESTONLY-not-a-real-session-cookie-6666": session,
		"sk-ant-Admin01-TESTONLY-not-a-real-admin-key-7777":    admin,
		// Two credentials run together, whichever comes first.
		testUserKey + testKey:                    two,
		testKey + "-" + testSetup:                two,
		testSetup + "_" + testKey:                two,
		testSetup + "SK-ANT-api03-TESTONLY-tail": two,
		testRefresh + testKey:                    two,
	} {
		tok, _, pasteErr := Paste(context.Background(), "claude", " "+in+"\n")
		long, longErr := PasteLong("claude", in)
		if tok != nil || long != nil {
			t.Fatalf("%s… must not be taken: %+v %+v", in[:12], tok, long)
		}
		for name, err := range map[string]error{"Paste": pasteErr, "PasteLong": longErr} {
			if !errors.Is(err, ErrInvalidRequest) || err.Error() != want {
				t.Fatalf("%s must refuse %s… by name: %v", name, in[:12], err)
			}
		}
	}
	if n := f.count("/v1/models"); n != 0 {
		t.Fatalf("none of them may go anywhere: %d requests", n)
	}
}

// A setup token is the long-lived credential `rota login --long` would have
// obtained: a year from now, no refresh, no identity of its own, and no
// question asked of anybody. It is never an account's own credential.
func TestClaudePastedSetupTokenIsALongToken(t *testing.T) {
	f := newFakeServer(t, false)
	setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
	tok, unverified, err := Paste(context.Background(), "claude", " "+testSetup+"\n")
	if err != nil || unverified != nil {
		t.Fatal(err, unverified)
	}
	want := nowMS() + claudeLongSeconds*1000
	if tok.Access != testSetup || tok.Credential != credentialSetupToken || tok.Refresh != "" || tok.Identity != nil ||
		tok.ExpiresAt < want-60_000 || tok.ExpiresAt > want+60_000 {
		t.Fatalf("a pasted setup token is a year-long credential and nothing else: %+v", tok)
	}
	if f.count("/v1/models") != 0 {
		t.Fatal("a setup token is not checked against the API's key check")
	}
	a := &Account{ID: 1, Provider: "claude", Email: "a@b.c"}
	a.ApplyLong(tok)
	if a.LongAccess() != testSetup {
		t.Fatal("it is stored where a long login stores its token")
	}
	if n := NewAccount(2, "claude", tok); n.APIKey() || n.Credential != "" {
		t.Fatalf("a setup token makes no account of its own kind: %+v", n.Credential)
	}
}

// PasteLong takes a setup token alone. A Console API key pasted where one
// belongs is refused by its prefix, by name, and never asked about: it was
// not pasted as a key, so it goes nowhere.
func TestClaudePasteLongRefusesAKeyBeforeItGoesAnywhere(t *testing.T) {
	f := newFakeServer(t, false)
	setURL(t, &ClaudeModelsEndpoint, f.URL+"/v1/models")
	for _, s := range []string{testKey, " " + testOtherKey + "\n"} {
		tok, err := PasteLong("claude", s)
		if tok != nil || !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "Console API key") ||
			!strings.Contains(err.Error(), "rota login --key") {
			t.Fatalf("a key must be refused by name: %v", err)
		}
		noSecret(t, "the refusal", err.Error(), testKey, testOtherKey)
	}
	for in, want := range map[string]string{"": "nothing", "sk-proj-TESTONLY": "neither", "sk-ant-oat01 TESTONLY": "letters"} {
		if _, err := PasteLong("claude", in); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: want a refusal naming %q, got %v", in, want, err)
		}
	}
	if _, err := PasteLong("codex", testSetup); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("a provider that takes nothing pasted says so: %v", err)
	}
	tok, err := PasteLong("claude", " "+testSetup+"\n")
	if err != nil || tok.Access != testSetup || tok.Credential != credentialSetupToken || tok.ExpiresAt < nowMS()+claudeLongSeconds*1000-60_000 {
		t.Fatalf("a setup token is taken as Paste takes it: %v %+v", err, tok)
	}
	if n := f.count("/v1/models"); n != 0 {
		t.Fatalf("nothing pasted here is sent anywhere: %d requests", n)
	}
}

func keyAccount(t *testing.T) *Account {
	t.Helper()
	tok := &Token{Access: testKey, Credential: credentialAPIKey, Identity: &Identity{UUID: "apikey-" + fingerprint(testKey)}}
	return NewAccount(7, "claude", tok)
}

// What an account made by a key is: unmetered, named by its last four
// characters unless named, and never asked for usage.
func TestAKeyAccountIsUnmeteredAndNamedByItsEnd(t *testing.T) {
	a := keyAccount(t)
	if !a.APIKey() || a.Credential != credentialAPIKey {
		t.Fatalf("the account must know it runs on a key: %+v", a)
	}
	if a.Label() != "api key ...WXYZ" || a.String() != "claude/api key ...WXYZ" {
		t.Fatalf("label: %q", a.Label())
	}
	a.Name = "work credit"
	if a.Label() != "work credit" {
		t.Fatalf("a name wins: %q", a.Label())
	}
	if !a.APIKey() || !Metered("claude") {
		t.Fatal("a key account has no usage to read; the provider still does")
	}
	f := newFakeServer(t, false)
	setURL(t, &ClaudeEndpoints.Usage, f.URL+"/usage")
	q, err := Usage(context.Background(), a)
	if q != nil || err != nil || f.count("/usage") != 0 {
		t.Fatalf("the OAuth usage endpoint is never asked about a key: %+v %v %d", q, err, f.count("/usage"))
	}
	if a.Expired() {
		t.Fatal("a key does not expire")
	}
	if changed, err := Refresh(context.Background(), a); changed || err != nil || a.Dead {
		t.Fatalf("a key is never refreshed and never dies of it: %v %v %v", changed, err, a.Dead)
	}
	// An ordinary account is untouched by all of this.
	o := &Account{ID: 1, Provider: "claude", Email: "a@b.c"}
	if o.APIKey() || o.Label() != "a@b.c" {
		t.Fatalf("an ordinary account: %v %q", o.APIKey(), o.Label())
	}
}

// A key account launches with the key and nothing else that could
// authenticate: every competing credential is dropped, a long-lived token it
// somehow holds included, and no login is written anywhere.
func TestAKeyAccountLaunchesOnTheKeyAlone(t *testing.T) {
	a := keyAccount(t)
	a.Long = &LongToken{Access: testSetup, ExpiresAt: nowMS() + 1e10}
	home := t.TempDir()
	for name, stage := range map[string]func() (*Command, error){
		"Stage":         func() (*Command, error) { return Stage(a, home) },
		"Stage no home": func() (*Command, error) { return Stage(a, "") },
		"StagePlan": func() (*Command, error) {
			cmd, files, err := StagePlan(context.Background(), a, home)
			if len(files) != 0 {
				t.Fatalf("a key account plans no credential file: %d", len(files))
			}
			return cmd, err
		},
	} {
		cmd, err := stage()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		env := Environ([]string{
			"CLAUDE_CODE_OAUTH_TOKEN=inherited", "ANTHROPIC_API_KEY=inherited", "ANTHROPIC_AUTH_TOKEN=inherited",
			"CLAUDE_CODE_USE_BEDROCK=1", "ANTHROPIC_BASE_URL=https://elsewhere.test", "PATH=/bin",
		}, cmd)
		var creds []string
		for _, e := range env {
			k, _, _ := strings.Cut(e, "=")
			if k == "CLAUDE_CODE_OAUTH_TOKEN" || k == "ANTHROPIC_AUTH_TOKEN" || k == "CLAUDE_CODE_USE_BEDROCK" ||
				k == "ANTHROPIC_BASE_URL" || k == "ANTHROPIC_API_KEY" {
				creds = append(creds, e)
			}
		}
		if !slices.Equal(creds, []string{"ANTHROPIC_API_KEY=" + testKey}) {
			t.Fatalf("%s: the key must be the only credential the child sees: %v", name, creds)
		}
		if slices.Contains(cmd.Drop, "ANTHROPIC_API_KEY") {
			t.Fatalf("%s: the variable the command sets is not one it drops: %v", name, cmd.Drop)
		}
		for _, v := range ClaudeCredentialVars() {
			if v != "ANTHROPIC_API_KEY" && !slices.Contains(cmd.Drop, v) {
				t.Fatalf("%s: %s must be dropped", name, v)
			}
		}
	}
	if StoresLogin(a, home) || JoinHome(a, home) != nil {
		t.Fatal("a key account keeps no login in its home and joins none")
	}
	// A hermetic run gives the command a throwaway home and checks it still
	// carries a credential: one key, not two.
	cmd, _ := Stage(a, "")
	got := withToken(a, cmd)
	n := 0
	for _, e := range got.Env {
		if strings.HasPrefix(e, "ANTHROPIC_API_KEY=") {
			n++
		}
		if strings.HasPrefix(e, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Fatalf("a hermetic key run must not be handed a token: %v", got.Env)
		}
	}
	if n != 1 {
		t.Fatalf("one key, got %d", n)
	}
}

// Remote Control refuses an API key, so the setting is refused by name
// rather than stored to fail later.
func TestAKeyAccountCannotHaveRemoteControl(t *testing.T) {
	a := keyAccount(t)
	a.RemoteControl = true
	err := a.CheckProject()
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("want a refusal naming the API key, got %v", err)
	}
}
