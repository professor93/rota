package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/logins"
	rota "github.com/professor93/rota/lib"
)

// approver is a fake Claude token endpoint; approving is whoever it is set to
// next, and a blank uuid is an approval that names nobody.
type approver struct{ uuid, email string }

func claudeApproves(t *testing.T) *approver {
	t.Helper()
	who := &approver{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/profile") {
			w.WriteHeader(500)
			return
		}
		doc := map[string]any{"access_token": "NEW-" + who.uuid, "refresh_token": "R-" + who.uuid, "expires_in": 3600}
		if who.uuid != "" {
			doc["account"] = map[string]string{"uuid": who.uuid, "email_address": who.email}
		}
		json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(srv.Close)
	for _, e := range []*string{&rota.ClaudeEndpoints.Token, &rota.ClaudeEndpoints.Profile} {
		old := *e
		t.Cleanup(func() { *e = old })
	}
	rota.ClaudeEndpoints.Token, rota.ClaudeEndpoints.Profile = srv.URL+"/token", srv.URL+"/profile"
	return who
}

// seedTwoClaude is two claude accounts, 12 of them dead, and returns the store.
func seedTwoClaude(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ROTA_HOME", home)
	writeStore(t, home, `{"ordered":true,"nextId":14,"accounts":[
		{"id":12,"provider":"claude","email":"a@b.c","uuid":"u12","order":1,"dead":true,"deadReason":"gone",
		 "token":{"accessToken":"OLD-12","refreshToken":"R12"}},
		{"id":13,"provider":"claude","email":"d@e.f","uuid":"u13","order":2,
		 "token":{"accessToken":"OLD-13","refreshToken":"R13"}}]}`)
	return home
}

type accountsDoc struct {
	NextID   int `json:"nextId"`
	Accounts []struct {
		ID         int    `json:"id"`
		Dead       bool   `json:"dead"`
		DeadReason string `json:"deadReason"`
		Staged     string `json:"staged"`
		Token      struct {
			Access string `json:"accessToken"`
		} `json:"token"`
		Extra map[string]string `json:"extra"`
	} `json:"accounts"`
}

func readAccounts(t *testing.T, home string) accountsDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d accountsDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func loginIDFrom(t *testing.T, out string) string {
	t.Helper()
	m := regexp.MustCompile(`Then: rota login ([0-9a-f]{6}) <code>`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no way to finish it in: %q", out)
	}
	return m[1]
}

// loginThrough begins a login with begin, lets approve set who approves, and
// finishes it with code, and gives what the finish said.
//
// A parked login runs out logins.TTL after the wall time it was stamped with,
// and the wall clock goes on while the machine sleeps and the test does not:
// a suite left running on a laptop that went to sleep between the two calls
// once found its login gone, `no pending login "d2d7a7" (expired?)`, as it
// should be. The wall clock having passed logins.TTL while the test's own
// clock, which stops in a sleep, has not is a sleep or a clock step, never
// the product, so then the login is begun and finished once more; a login
// gone any other way is the answer.
//
// Neither half of that test is pinned on its own, on purpose, as both fail
// safe: without the Round(0) the stamp is measured by the test's clock, which
// never passes the TTL, so nothing is begun again; without the monotonic half
// a test that truly ran past the TTL is begun again too, where its login ran
// out as the product says it should, and no other loss is hidden.
func loginThrough(t *testing.T, begin []string, approve func(), code string) (out, errOut string, rc int) {
	t.Helper()
	for again := false; ; again = true {
		stamped, began := rota.Now().Round(0), time.Now() // the wall time the login is stamped with; the test's clock
		out, _, _ = call(t, begin...)
		id := loginIDFrom(t, out)
		approve()
		out, errOut, rc = call(t, "login", id, code)
		slept := time.Since(stamped) > logins.TTL && time.Since(began) < logins.TTL
		if again || !slept || !strings.Contains(errOut, "no pending login") {
			return out, errOut, rc
		}
		t.Logf("the wall clock passed the login's %s while the test slept, so it ran out; once more", logins.TTL)
	}
}

// A login that ran out while the machine slept between its begin and its
// finish is begun and finished once more, and its answer is the second's.
func TestALoginThatRanOutInASleepIsBegunAgain(t *testing.T) {
	home := seedTwoClaude(t)
	who := claudeApproves(t)
	old := rota.Now
	t.Cleanup(func() { rota.Now = old })
	// The first login is stamped with a wall time a sleep longer than it is
	// kept ago, as one begun before that sleep is when it is finished after.
	rota.Now = func() time.Time { return time.Now().Add(-logins.TTL - time.Minute) }
	approvals := 0
	out, errOut, code := loginThrough(t, []string{"login", "12"}, func() {
		approvals++
		rota.Now = old
		*who = approver{"u12", "a@b.c"}
	}, "CODE")
	if code != 0 || !strings.Contains(out, "Refreshed claude account 12") || approvals != 2 {
		t.Fatalf("%d approvals: %d %q %q", approvals, code, out, errOut)
	}
	if a := readAccounts(t, home).Accounts[0]; a.Dead || a.Token.Access != "NEW-u12" {
		t.Fatalf("not revived: %+v", a)
	}
}

// A login gone with no sleep to account for it is the answer as it is: it
// is not begun again.
func TestALoginGoneWithoutASleepIsTheAnswer(t *testing.T) {
	home := seedTwoClaude(t)
	who := claudeApproves(t)
	approvals := 0
	_, errOut, code := loginThrough(t, []string{"login", "12"}, func() {
		approvals++
		*who = approver{"u12", "a@b.c"}
		if err := os.Remove(filepath.Join(home, "homes", "pending.json")); err != nil {
			t.Fatal(err)
		}
	}, "CODE")
	if code == 0 || !strings.Contains(errOut, "no pending login") || approvals != 1 {
		t.Fatalf("%d approvals: %d %q", approvals, code, errOut)
	}
}

func parked(t *testing.T, home string) string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(home, "homes", "pending.json"))
	return string(raw)
}

// boundTo is the account the store says the parked login with this id was
// begun for, zero for none.
func boundTo(t *testing.T, home, id string) int {
	t.Helper()
	var m map[string]struct {
		Account int `json:"account"`
	}
	if raw, err := os.ReadFile(filepath.Join(home, "homes", "pending-for.json")); err == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("the bindings: %v %s", err, raw)
		}
	}
	return m[id].Account
}

func TestLoginByAccountIDStartsALoginBoundToIt(t *testing.T) {
	home := seedTwoClaude(t)
	out, errOut, code := call(t, "login", "12")
	if code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if !strings.Contains(out, "a@b.c") || !strings.Contains(out, "account 12") {
		t.Fatalf("which account to approve as: %q", out)
	}
	if !regexp.MustCompile(`(?m)^  \S+\?\S+$`).MatchString(out) {
		t.Fatalf("no URL: %q", out)
	}
	id := loginIDFrom(t, out)
	if p := parked(t, home); !strings.Contains(p, id) || boundTo(t, home, id) != 12 {
		t.Fatalf("not bound: %s", p)
	}

	// --json is the login, as a login that starts anywhere else prints it.
	out, _, code = call(t, "--json", "login", "13")
	var l logins.Reply
	if err := json.Unmarshal([]byte(out), &l); code != 0 || err != nil || l.Account != 13 || l.URL == "" || l.Kind != "code" {
		t.Fatalf("%d %v %q", code, err, out)
	}
	if boundTo(t, home, l.ID) != 13 {
		t.Fatal("not bound")
	}
}

// What a login keeps for its second half, the PKCE verifier above all, stays
// with the parked login; --json prints what to open and how to finish it.
func TestLoginJSONKeepsTheLoginsStateToItself(t *testing.T) {
	home := seedTwoClaude(t)
	for _, args := range [][]string{{"--json", "login"}, {"--json", "login", "12"}, {"--json", "login", "--long"}} {
		out, errOut, code := call(t, args...)
		var doc map[string]any
		err := json.Unmarshal([]byte(out), &doc)
		id, _ := doc["id"].(string)
		url, _ := doc["url"].(string)
		created, _ := doc["createdAt"].(float64)
		if code != 0 || err != nil || id == "" || url == "" || created <= 0 || doc["kind"] != "code" {
			t.Fatalf("%v: %d %v %q %q", args, code, err, out, errOut)
		}
		if _, ok := doc["state"]; ok || strings.Contains(out, "verifier") {
			t.Fatalf("%v: the state went out: %s", args, out)
		}
		// This login's own state, not an earlier one's.
		var m map[string]rota.Login
		if err := json.Unmarshal([]byte(parked(t, home)), &m); err != nil || m[id].State["verifier"] == "" {
			t.Fatalf("%v: the state must still be parked: %v %s", args, err, parked(t, home))
		}
	}
}

func TestLoginByAccountIDFinishedAsThatAccountRevivesIt(t *testing.T) {
	home := seedTwoClaude(t)
	who := claudeApproves(t)
	out, errOut, code := loginThrough(t, []string{"login", "12"}, func() { *who = approver{"u12", "a@b.c"} }, "CODE")
	if code != 0 || !strings.Contains(out, "Refreshed claude account 12") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	d := readAccounts(t, home)
	if len(d.Accounts) != 2 || d.NextID != 14 {
		t.Fatalf("an account was added: %+v", d)
	}
	if a := d.Accounts[0]; a.ID != 12 || a.Dead || a.DeadReason != "" || a.Token.Access != "NEW-u12" {
		t.Fatalf("not revived: %+v", a)
	}
	if b := d.Accounts[1]; b.Token.Access != "OLD-13" {
		t.Fatalf("the other moved: %+v", b)
	}
}

// The case the command exists for: an account whose login has ended, with
// everything rota remembered about that login, signed in anew. Nothing of the
// old grant may outlive it.
func TestLoginByAccountIDGivesAnEndedAccountANewGrant(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ROTA_HOME", home)
	past := time.Now().Add(-time.Hour).UnixMilli()
	writeStore(t, home, fmt.Sprintf(`{"ordered":true,"nextId":13,"accounts":[
		{"id":12,"provider":"claude","email":"a@b.c","uuid":"u12","order":1,"dead":true,"deadReason":"its login ended",
		 "staged":"abcd","token":{"accessToken":"OLD","refreshToken":"R","expiresAt":1},
		 "extra":{"refresh_token_expires_at":"%[1]d","login_ends_at":"%[1]d","refused_grant":"fp",
		 "last_refusal":"{\"at\":1}","pending_refusal":"{\"at\":1}"}}]}`, past))
	who := claudeApproves(t)
	out, errOut, code := loginThrough(t, []string{"login", "12"}, func() { *who = approver{"u12", "a@b.c"} }, "CODE")
	if code != 0 || !strings.Contains(out, "Refreshed claude account 12") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	a := readAccounts(t, home).Accounts[0]
	if a.Dead || a.DeadReason != "" || a.Token.Access != "NEW-u12" || a.Staged != "-" {
		t.Fatalf("not signed in anew: %+v", a)
	}
	end, err := strconv.ParseInt(a.Extra["refresh_token_expires_at"], 10, 64)
	if err != nil || time.Until(time.UnixMilli(end)) < 29*24*time.Hour {
		t.Fatalf("a new grant ends thirty days out: %q %v", a.Extra["refresh_token_expires_at"], err)
	}
	for _, k := range []string{"login_ends_at", "refused_grant", "last_refusal", "pending_refusal"} {
		if v, ok := a.Extra[k]; ok {
			t.Errorf("%s belonged to the login this one replaces: %q", k, v)
		}
	}
}

func TestLoginByAccountIDRefusesApprovalAsAnotherAccount(t *testing.T) {
	home := seedTwoClaude(t)
	who := claudeApproves(t)
	out, _, _ := call(t, "login", "12")
	id := loginIDFrom(t, out)
	before := readAccounts(t, home)

	*who = approver{"u13", "d@e.f"}
	_, errOut, code := call(t, "login", id, "CODE")
	if code == 0 || !strings.Contains(errOut, "d@e.f") || !strings.Contains(errOut, "account 13") ||
		!strings.Contains(errOut, "account 12") || !strings.Contains(errOut, "a@b.c") {
		t.Fatalf("%d %q", code, errOut)
	}
	if strings.Contains(errOut, "NEW-u13") || strings.Contains(errOut, "R-u13") {
		t.Fatalf("a token in the refusal: %q", errOut)
	}
	if u := regexp.MustCompile(`(?m)^  (\S+\?\S+)$`).FindStringSubmatch(out); u == nil || !strings.Contains(errOut, u[1]) {
		t.Fatalf("the page to approve at again: %q", errOut)
	}
	after := readAccounts(t, home)
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("changed:\n%+v\n%+v", before, after)
	}
	if !strings.Contains(parked(t, home), id) {
		t.Fatal("the parked login must stay")
	}

	// Approving again as the right account finishes the same login.
	*who = approver{"u12", "a@b.c"}
	out, errOut, code = call(t, "login", id, "CODE2")
	if code != 0 || !strings.Contains(out, "Refreshed claude account 12") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if d := readAccounts(t, home); d.Accounts[0].Dead || d.Accounts[1].Token.Access != "OLD-13" {
		t.Fatalf("%+v", d)
	}
}

func TestLoginByAccountIDRefusesAnUnknownOrNamelessApproval(t *testing.T) {
	for _, c := range []struct {
		name string
		who  approver
		word string
	}{
		{"an account rota does not hold", approver{"u-new", "new@x.y"}, "new@x.y"},
		{"nobody", approver{}, "named no account"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := seedTwoClaude(t)
			who := claudeApproves(t)
			_, errOut, code := loginThrough(t, []string{"login", "12"}, func() { *who = c.who }, "CODE")
			if code == 0 || !strings.Contains(errOut, c.word) {
				t.Fatalf("%d %q", code, errOut)
			}
			if d := readAccounts(t, home); len(d.Accounts) != 2 || d.NextID != 14 || !d.Accounts[0].Dead {
				t.Fatalf("%+v", d)
			}
		})
	}
}

// With no vendor CLI to pass them to, what follows the id is a mistake, and is
// not repeated: it may be a credential typed in the wrong place.
func TestLoginByAccountIDTakesNothingElse(t *testing.T) {
	home := seedTwoClaude(t)
	_, errOut, code := call(t, "login", "12", "hunter2", "--region", "global")
	if code != 2 || !strings.Contains(errOut, "usage") || strings.Contains(errOut, "hunter2") {
		t.Fatalf("%d %q", code, errOut)
	}
	if p := parked(t, home); p != "" {
		t.Fatalf("parked: %s", p)
	}
}

func TestLoginByAccountIDOnAKeySaysHowAKeyIsGiven(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ROTA_HOME", home)
	writeStore(t, home, `{"ordered":true,"nextId":3,"accounts":[
		{"id":1,"provider":"claude","uuid":"key-1","credential":"apikey","token":{"accessToken":"sk-ant-api-xxxxWXYZ"}},
		{"id":2,"provider":"grok","uuid":"key-2","token":{"accessToken":"xai-abc"}}]}`)
	_, errOut, code := call(t, "login", "1")
	if code != 1 || !strings.Contains(errOut, "rota login --key") || strings.Contains(errOut, "signed in already") {
		t.Fatalf("%d %q", code, errOut)
	}
	_, errOut, code = call(t, "login", "2")
	if code != 1 || !strings.Contains(errOut, "rota login grok") || strings.Contains(errOut, "xai-abc") {
		t.Fatalf("%d %q", code, errOut)
	}
	if p := parked(t, home); p != "" {
		t.Fatalf("parked: %s", p)
	}
}

// The login that names nobody goes on matching by who approved, and is still
// what makes an account.
func TestBareLoginStillMatchesByIdentityAndAdds(t *testing.T) {
	home := seedTwoClaude(t)
	who := claudeApproves(t)
	out, _, _ := call(t, "login")
	if p := parked(t, home); strings.Contains(p, `"account"`) {
		t.Fatalf("a bare login is bound: %s", p)
	}
	*who = approver{"u13", "d@e.f"}
	if out, errOut, code := call(t, "login", loginIDFrom(t, out), "CODE"); code != 0 || !strings.Contains(out, "Refreshed claude account 13") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	out, _, _ = call(t, "login")
	*who = approver{"u-new", "new@x.y"}
	if out, errOut, code := call(t, "login", loginIDFrom(t, out), "CODE"); code != 0 || !strings.Contains(out, "Added claude account 14") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if d := readAccounts(t, home); len(d.Accounts) != 3 {
		t.Fatalf("%+v", d)
	}
}

// remedyID is the account the sentence tells somebody to log in again.
func remedyID(t *testing.T, sentence string) string {
	t.Helper()
	m := regexp.MustCompile(`rota login (\d+) makes a new`).FindStringSubmatch(sentence)
	if m == nil {
		t.Fatalf("no command in %q", sentence)
	}
	if _, err := strconv.Atoi(m[1]); err != nil {
		t.Fatal(err)
	}
	return m[1]
}

// The words an account is left dead with are a command, and the command works.
func TestTheDeadAccountRemediesStartALoginWhenFollowed(t *testing.T) {
	t.Run("the login's end", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("ROTA_HOME", home)
		writeStore(t, home, fmt.Sprintf(`{"ordered":true,"nextId":8,"accounts":[
			{"id":7,"provider":"claude","email":"a@b.c","uuid":"u7","order":1,
			 "token":{"accessToken":"t","refreshToken":"R","expiresAt":1},
			 "extra":{"refresh_token_expires_at":"%d"}}]}`, time.Now().Add(-time.Hour).UnixMilli()))
		call(t, "list", "-r")
		d := readAccounts(t, home)
		if !d.Accounts[0].Dead {
			t.Fatalf("not dead: %+v", d)
		}
		id := remedyID(t, d.Accounts[0].DeadReason)
		if out, errOut, code := call(t, "login", id); code != 0 || !strings.Contains(out, "account 7") {
			t.Fatalf("%d %q %q", code, out, errOut)
		}
	})
	t.Run("an older copy", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("ROTA_HOME", home)
		const why = "Claude Code's refresh was refused and rota's copy is older than the home's last look, " +
			"so rota did not present it; rota login 7 makes a new login"
		raw, _ := json.Marshal(why)
		writeStore(t, home, fmt.Sprintf(`{"ordered":true,"nextId":8,"accounts":[
			{"id":7,"provider":"claude","email":"a@b.c","uuid":"u7","order":1,"dead":true,"deadReason":%s,
			 "token":{"accessToken":"t","refreshToken":"R"}}]}`, raw))
		id := remedyID(t, readAccounts(t, home).Accounts[0].DeadReason)
		if out, errOut, code := call(t, "login", id); code != 0 || !strings.Contains(out, "account 7") {
			t.Fatalf("%d %q %q", code, out, errOut)
		}
	})
}
