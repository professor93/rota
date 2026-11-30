//go:build linux || darwin

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/professor93/rota/internal/events"
	"github.com/professor93/rota/internal/fakecli"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/sessions"
)

// These are about POST /v1/terminals with resume: a new terminal on a
// Claude Code conversation, on the account that holds it unless one is
// named, never beside another session on it; and about a stop of a session
// whose resume is on its way, which wins. The accounts' Remote Control is
// off unless a case says otherwise, so a relaunched argv starts with
// sec-rc's guard --settings, then --resume (I8).

/* ------------------------------------------------------------ the harness --- */

// terminalsResumeConv is the conversation most cases resume, as the plan
// names it: hex, so it is one of Claude Code's session ids as rota reads one.
const terminalsResumeConv = "c1"

// terminalsResumeSet sets one field of account id in the store's file, or
// removes it for nil.
func terminalsResumeSet(h *harness, id int, key string, value any) {
	h.t.Helper()
	path := filepath.Join(h.dir, "accounts.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		h.t.Fatal(err)
	}
	for _, a := range doc["accounts"].([]any) {
		if a := a.(map[string]any); a["id"] == float64(id) {
			if value == nil {
				delete(a, key)
			} else {
				a[key] = value
			}
		}
	}
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// terminalsResumeOwn makes claude accounts 1 and 3 keep their conversations
// to themselves, each in its own home, as sessions/handoff_test.go's pair
// does: a conversation in one is not in the other until it is copied.
func terminalsResumeOwn(h *harness) {
	terminalsResumeSet(h, 1, "sessions", "own")
	terminalsResumeSet(h, 3, "sessions", "own")
}

// terminalsResumeSpend puts account id over its limit, as a fresh reading
// would.
func terminalsResumeSpend(h *harness, id int) {
	terminalsResumeSet(h, id, "quotaAt", time.Now().UnixMilli())
	terminalsResumeSet(h, id, "quota", map[string]any{"windows": []any{map[string]any{"name": "5h", "percent": 100}}})
}

// terminalsResumeTranscript is where conversation conv is in claude account
// n's own home, laid out as sessions/handoff_test.go lays one out.
func terminalsResumeTranscript(h *harness, n int, conv string) string {
	return filepath.Join(h.dir, "homes", "claude-"+strconv.Itoa(n), "projects", "-tmp-x", conv+".jsonl")
}

// terminalsResumeWrite writes a one-turn transcript of conv into account n's
// home, and answers its path.
func terminalsResumeWrite(t *testing.T, h *harness, n int, conv string) string {
	t.Helper()
	path := terminalsResumeTranscript(h, n, conv)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"` + conv + `","cwd":"/tmp/x","message":{"role":"user","content":"hi"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// terminalsResumePost asks for a terminal, and answers its status and its
// document.
func terminalsResumePost(h *harness, body map[string]any) (int, map[string]any) {
	h.t.Helper()
	resp, raw := h.do("POST", "/v1/terminals", body)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		h.t.Fatalf("POST answered %d %q", resp.StatusCode, raw)
	}
	return resp.StatusCode, doc
}

// terminalsResumeAccount is the id of the account a description says a
// session is on, or 0.
func terminalsResumeAccount(doc map[string]any) float64 {
	a, _ := doc["account"].(map[string]any)
	id, _ := a["id"].(float64)
	return id
}

// terminalsResumeGuarded is a launch's arguments between the guard
// --settings at both ends, which name one file whose document turns Remote
// Control off, and whether they are so guarded.
func terminalsResumeGuarded(t *testing.T, args []string) ([]string, bool) {
	t.Helper()
	n := len(args)
	if n < 4 || args[0] != "--settings" || args[n-2] != "--settings" || args[1] != args[n-1] {
		return nil, false
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatalf("the guard %s: %v", args[1], err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc["disableRemoteControl"] != true {
		return nil, false
	}
	return args[2 : n-2], true
}

// terminalsResumeArgv is what a terminal's CLI was handed, after its name:
// a holder's from the fake's log, and one this server runs from its own
// command, and the document of a held session's guard.
type terminalsResumeArgv func(id string) (args []string, guarded bool)

/* ------------------------------------------------------- a new terminal --- */

// A new terminal resumes a conversation on the account it is given: the
// transcript, only in another account's home, is copied to its own first,
// and its CLI is handed --resume <id> first among its arguments, after the
// guard on an account whose Remote Control is off and with nothing before
// it on one whose Remote Control is on. A held session and one this server
// runs itself take it alike.
func TestANewSessionResumesAConversation(t *testing.T) {
	for name, open := range map[string]func(*testing.T) (*terms, terminalsResumeArgv){
		"a holder": func(t *testing.T) (*terms, terminalsResumeArgv) {
			log := filepath.Join(t.TempDir(), "request.json")
			p := withHeld(t, []string{"FAKE_HOLDER_LOG=" + log})
			return p, func(id string) ([]string, bool) {
				r := heldRequest(t, log)
				if r.ID != id || r.Conversation != terminalsResumeConv {
					t.Fatalf("the holder logged %s on %q, want %s on %s from the start", r.ID, r.Conversation, id, terminalsResumeConv)
				}
				if heldGuard(t, p, r) != nil {
					return guardRest(r.Args), true
				}
				return r.Args, false
			}
		},
		"this server": func(t *testing.T) (*terms, terminalsResumeArgv) {
			p := withTerminals(t)
			return p, func(id string) ([]string, bool) {
				ts := p.api.findTerminal(id)
				if ts == nil {
					t.Fatalf("terminal %s is not listed", id)
				}
				args := ts.back.(*localTerm).cmd.Args[1:]
				if rest, ok := terminalsResumeGuarded(t, args); ok {
					return rest, true
				}
				return args, false
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, argv := open(t)
			terminalsResumeOwn(p.harness)
			from := terminalsResumeWrite(t, p.harness, 1, terminalsResumeConv)
			to := terminalsResumeTranscript(p.harness, 3, terminalsResumeConv)
			if _, err := os.Stat(to); err == nil {
				t.Fatal("B holds the transcript already, so this proves nothing")
			}
			status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv})
			if status != http.StatusCreated || terminalsResumeAccount(doc) != 3 {
				t.Fatalf("resume on B: %d %v", status, doc)
			}
			id := doc["id"].(string)
			want := []string{"--resume", terminalsResumeConv}
			if args, guarded := argv(id); !guarded || !slices.Equal(args, want) {
				t.Fatalf("handed %q (guarded %v), want the guard around %q", args, guarded, want)
			}
			raw, err := os.ReadFile(to)
			if want, _ := os.ReadFile(from); err != nil || string(raw) != string(want) {
				t.Fatalf("the transcript in B's home: %q %v, want A's", raw, err)
			}
			if resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("stopping it: %d %s", resp.StatusCode, raw)
			}
			p.waitEnded(id)
			// A holder holds the conversation until it has recorded its
			// ending, its CLI gone.
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if rec := holdwire.Judge(p.terminals(), id); !rec.Running() {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("session %s's record never read stopped", id)
				}
			}

			// With B's Remote Control on, nothing goes before --resume.
			p.turnOn(3)
			status, doc = terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv, "args": []string{"--model", "opus"}})
			if status != http.StatusCreated {
				t.Fatalf("resume on B with Remote Control on: %d %v", status, doc)
			}
			want = []string{"--resume", terminalsResumeConv, "--model", "opus"}
			if args, guarded := argv(doc["id"].(string)); guarded || !slices.Equal(args, want) {
				t.Fatalf("with Remote Control on, handed %q (guarded %v), want exactly %q", args, guarded, want)
			}
		})
	}
}

// A terminal this server runs has let go of its conversation by the time
// anybody can read it ended, so a resume asked for the moment it reads so
// is not refused as on a conversation the ended terminal still holds. The
// order is pinned by holding termsMu, which letting go of the conversation
// takes, from the moment the terminal starts to finish: while it is held,
// the terminal must not read ended, and must not hold its own lock while
// it waits, which would be termsMu taken inside ts.mu, the wrong way round.
func TestAnEndedTerminalHasLetGoOfItsConversation(t *testing.T) {
	p := withTerminals(t)
	terminalsResumeOwn(p.harness)
	terminalsResumeWrite(t, p.harness, 1, terminalsResumeConv)
	status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv})
	if status != http.StatusCreated {
		t.Fatalf("resume on B: %d %v", status, doc)
	}
	id := doc["id"].(string)
	ts := p.api.findTerminal(id)
	if ts == nil {
		t.Fatalf("terminal %s is not listed", id)
	}
	held := make(chan struct{})
	var once sync.Once
	terminalFinishing = func(got string) {
		if got == id {
			once.Do(func() {
				p.api.termsMu.Lock()
				close(held)
			})
		}
	}
	t.Cleanup(func() { terminalFinishing = func(string) {} })
	unheld := sync.OnceFunc(func() { p.api.termsMu.Unlock() })
	stopped := make(chan int, 1)
	// Asked beside the test, which holds termsMu meanwhile: the stop may
	// need it before it answers.
	go func() {
		req, _ := http.NewRequest("DELETE", p.srv.URL+"/v1/terminals/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+p.token)
		code := 0
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
			code = resp.StatusCode
		}
		stopped <- code
	}()
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		t.Fatal("the terminal never started to finish")
	}
	for until := time.Now().Add(200 * time.Millisecond); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		over := make(chan bool, 1)
		go func() { over <- ts.over() }()
		select {
		case ended := <-over:
			if ended {
				unheld()
				t.Fatal("the terminal read ended before it let go of its conversation")
			}
		case <-time.After(2 * time.Second):
			unheld()
			t.Fatal("the terminal held its own lock while it waited to let go of its conversation")
		}
	}
	unheld()
	if code := <-stopped; code != http.StatusOK {
		t.Fatalf("stopping it answered %d", code)
	}
	p.waitEnded(id)
	if status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv}); status != http.StatusCreated {
		t.Fatalf("a resume once it read ended: %d %v", status, doc)
	}
}

// With no account named, a conversation goes to the account whose home
// holds it, not to the rotation's choice; with that account over its limit,
// it goes to the rotation's choice, and the answer says which account that
// is. So does one whose only holder cannot take it: one that needs signing
// in again, or one out of credit.
func TestAResumeStaysOnItsOwnAccount(t *testing.T) {
	p := withHeld(t, nil)
	terminalsResumeOwn(p.harness)
	terminalsResumeWrite(t, p.harness, 3, terminalsResumeConv) // A is account 3; the rotation's choice is 1
	status, doc := terminalsResumePost(p.harness, map[string]any{"resume": terminalsResumeConv})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 3 {
		t.Fatalf("a conversation only account 3 holds: %d %v, want it on 3", status, doc)
	}
	heldChangeStop(t, p, doc["id"].(string))

	terminalsResumeSpend(p.harness, 3)
	status, doc = terminalsResumePost(p.harness, map[string]any{"resume": terminalsResumeConv})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 1 || doc["account"].(map[string]any)["label"] == "" {
		t.Fatalf("with account 3 over its limit: %d %v, want the rotation's choice, account 1, named", status, doc)
	}
	if _, err := os.Stat(terminalsResumeTranscript(p.harness, 1, terminalsResumeConv)); err != nil {
		t.Fatalf("the transcript did not follow it to account 1: %v", err)
	}
	heldChangeStop(t, p, doc["id"].(string))

	// A holder that needs signing in again: dead account 4.
	terminalsResumeSet(p.harness, 4, "sessions", "own")
	terminalsResumeWrite(t, p.harness, 4, "c2")
	status, doc = terminalsResumePost(p.harness, map[string]any{"resume": "c2"})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 1 {
		t.Fatalf("a conversation only a dead account holds: %d %v, want the rotation's choice, account 1", status, doc)
	}
	heldChangeStop(t, p, doc["id"].(string))

	// A holder out of credit: account 3, under its limit again.
	terminalsResumeSet(p.harness, 3, "quota", nil)
	terminalsResumeSet(p.harness, 3, "noCreditUntil", time.Now().Add(time.Hour).UnixMilli())
	terminalsResumeWrite(t, p.harness, 3, "c3")
	status, doc = terminalsResumePost(p.harness, map[string]any{"resume": "c3"})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 1 {
		t.Fatalf("a conversation only an account out of credit holds: %d %v, want the rotation's choice, account 1", status, doc)
	}
}

// terminalsResumeTop sets one top-level field of the store's file.
func terminalsResumeTop(h *harness, key string, value any) {
	h.t.Helper()
	path := filepath.Join(h.dir, "accounts.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		h.t.Fatal(err)
	}
	doc[key] = value
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// terminalsResumeQueue puts the accounts into the rotation in this order,
// and takes every other one out of it.
func terminalsResumeQueue(h *harness, ids ...int) {
	h.t.Helper()
	terminalsResumeTop(h, "ordered", true)
	for _, id := range []int{1, 2, 3, 4} {
		order := 0
		for i, q := range ids {
			if q == id {
				order = i + 1
			}
		}
		terminalsResumeSet(h, id, "order", order)
	}
}

// A conversation in a folder accounts share, the person's own ~/.claude
// above all, is nobody's: it goes to the rotation's choice, never to an
// account the owner took out of the rotation because it reads that folder.
func TestAResumeInASharedFolderFollowsTheRotation(t *testing.T) {
	p := withHeld(t, nil)
	terminalsResumeQueue(p.harness, 3, 1) // 1 is in it, after 3; 4 and 2 are out
	st, err := p.api.openStore()
	if err != nil {
		t.Fatal(err)
	}
	home, shared := sessions.ConfigHome(st.Find(1), st.Home(st.Find(1)))
	st.Close()
	// TestMain's own CLAUDE_CONFIG_DIR, a temporary directory, and never
	// the person's.
	if !shared || home != os.Getenv("CLAUDE_CONFIG_DIR") || !strings.HasPrefix(filepath.Base(home), "rota-claude") {
		t.Fatalf("account 1 reads %s (shared %v), not this test's own folder", home, shared)
	}
	const conv = "5a000000-0000-4000-8000-000000000001"
	path := filepath.Join(home, "projects", "-tmp-shared", conv+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(path)) })
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	terminalsResumeQueue(p.harness, 3, 1)
	status, doc := terminalsResumePost(p.harness, map[string]any{"resume": conv})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 3 {
		t.Fatalf("a conversation in the shared folder: %d %v, want the rotation's first, account 3", status, doc)
	}
	heldChangeStop(t, p, doc["id"].(string))
	terminalsResumeQueue(p.harness, 1, 3)
	status, doc = terminalsResumePost(p.harness, map[string]any{"resume": conv})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 1 {
		t.Fatalf("with 1 first in the rotation: %d %v, want account 1", status, doc)
	}
}

// With no account named and no holder that can take it, the conversation
// goes to the rotation's first claude account, past another provider's
// ahead of it; with none, the rotation's refusal says so.
func TestAResumeNeverFallsToAnotherProvider(t *testing.T) {
	p := withHeld(t, nil)
	terminalsResumeOwn(p.harness)
	terminalsResumeQueue(p.harness, 2, 1, 3) // codex first
	terminalsResumeWrite(t, p.harness, 3, terminalsResumeConv)
	terminalsResumeSpend(p.harness, 3)
	status, doc := terminalsResumePost(p.harness, map[string]any{"resume": terminalsResumeConv})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 1 {
		t.Fatalf("with codex first in the rotation: %d %v, want claude account 1", status, doc)
	}
	heldChangeStop(t, p, doc["id"].(string))
	if status, doc := terminalsResumePost(p.harness, map[string]any{"resume": "c9"}); status != http.StatusCreated || terminalsResumeAccount(doc) != 1 {
		t.Fatalf("a conversation no home holds: %d %v, want claude account 1", status, doc)
	}
	terminalsResumeSpend(p.harness, 1)
	status, doc = terminalsResumePost(p.harness, map[string]any{"resume": "c8"})
	if want := "no claude account can resume conversation c8 now: each is spent, out of credit, running already or needs signing in again; name one with account"; status != http.StatusConflict ||
		doc["error"] != want {
		t.Fatalf("with every claude account spent: %d %v, want 409 %q", status, doc, want)
	}
}

// A conversation a live held session is on is not started again in a new
// terminal, however its id is spelled: two CLIs on one transcript would
// fork it.
func TestANewTerminalOnALiveConversationIsRefused(t *testing.T) {
	p := withHeld(t, []string{"FAKE_HOLDER_CONVERSATION=" + terminalsResumeConv})
	first := p.start(map[string]any{"account": 1, "label": "first"})["id"].(string)
	p.waitFor(first, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == terminalsResumeConv })
	for _, conv := range []string{terminalsResumeConv, "C1"} {
		status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": conv})
		if want := "session first is on conversation c1; attach to it, or m moves it"; status != http.StatusConflict ||
			doc["reason"] != "conversation" || doc["error"] != want {
			t.Fatalf("a resume of %s, a live session's conversation: %d %v, want 409 conversation %q", conv, status, doc, want)
		}
	}
}

// A terminal this server runs itself holds its conversation for as long as
// it runs, as a held session does: a second one on it is refused until the
// first has ended.
func TestAServerRunTerminalHoldsItsConversation(t *testing.T) {
	p := withTerminals(t)
	status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": terminalsResumeConv, "label": "first"})
	if status != http.StatusCreated {
		t.Fatalf("the first: %d %v", status, doc)
	}
	first := doc["id"].(string)
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv})
	if want := "session first is on conversation c1; attach to it, or m moves it"; status != http.StatusConflict ||
		doc["reason"] != "conversation" || doc["error"] != want {
		t.Fatalf("a second while the first runs: %d %v, want 409 conversation %q", status, doc, want)
	}
	if resp, raw := p.do("DELETE", "/v1/terminals/"+first, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("stopping the first: %d %s", resp.StatusCode, raw)
	}
	p.waitEnded(first)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		p.api.termsMu.Lock()
		_, held := p.api.resumeClaims[terminalsResumeConv]
		p.api.termsMu.Unlock()
		if !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the conversation is still held after its terminal ended")
		}
	}
	if status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv}); status != http.StatusCreated {
		t.Fatalf("a second once the first has ended: %d %v", status, doc)
	}
}

// A new terminal whose arguments name a conversation by its id is on it as
// one asked to resume it is: claimed as it starts, so a second on it is
// refused 409 conversation however either names it, and held while it
// runs. Arguments that pick one without naming it, and a fork, which
// writes a new conversation, claim none. A held session and one this
// server runs itself take it alike.
func TestArgumentsThatNameAConversationClaimIt(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *terms{
		"a holder":    func(t *testing.T) *terms { return withHeld(t, nil) },
		"this server": func(t *testing.T) *terms { return withTerminals(t) },
	} {
		t.Run(name, func(t *testing.T) {
			p := open(t)
			status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "label": "first", "args": []string{"--model", "opus", "-r", "C1"}})
			if status != http.StatusCreated {
				t.Fatalf("the first: %d %v", status, doc)
			}
			first := doc["id"].(string)
			if name == "a holder" && doc["conversation"] != terminalsResumeConv {
				t.Fatalf("the first is not on its conversation from the start: %v", doc)
			}
			want := "session first is on conversation c1; attach to it, or m moves it"
			for _, body := range []map[string]any{
				{"account": 3, "resume": terminalsResumeConv},
				{"account": 3, "args": []string{"--resume", terminalsResumeConv}},
				{"account": 3, "args": []string{"--resume=" + terminalsResumeConv}},
				{"account": 3, "args": []string{"-pr" + terminalsResumeConv}},
				{"account": 3, "args": []string{"--session-id", terminalsResumeConv}},
			} {
				status, doc := terminalsResumePost(p.harness, body)
				if status != http.StatusConflict || doc["reason"] != "conversation" || doc["error"] != want {
					t.Errorf("%v while the first runs: %d %v, want 409 conversation %q", body, status, doc, want)
				}
			}
			for _, args := range [][]string{{"-c"}, {"--continue"}, {"--resume"}, {"--resume", terminalsResumeConv, "--fork-session"}} {
				status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "args": args})
				if status != http.StatusCreated {
					t.Errorf("%q, which names no conversation it runs on: %d %v", args, status, doc)
					continue
				}
				if resp, raw := p.do("DELETE", "/v1/terminals/"+doc["id"].(string), nil); resp.StatusCode != http.StatusOK {
					t.Fatalf("stopping %q: %d %s", args, resp.StatusCode, raw)
				}
			}
			if resp, raw := p.do("DELETE", "/v1/terminals/"+first, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("stopping the first: %d %s", resp.StatusCode, raw)
			}
			p.waitEnded(first)
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "args": []string{"--resume", terminalsResumeConv}})
				if status == http.StatusCreated {
					break
				}
				if status != http.StatusConflict || doc["reason"] != "conversation" || time.Now().After(deadline) {
					t.Fatalf("a second once the first has ended: %d %v", status, doc)
				}
			}
		})
	}
}

// Arguments that name two different conversations are refused before
// anything starts, naming both; the same one twice is one claim.
func TestArgumentsThatNameTwoConversationsAreRefused(t *testing.T) {
	p := withHeld(t, nil)
	want := "the arguments name two conversations, c1 and c2; give one"
	for _, args := range [][]string{
		{"--resume", "c1", "--resume", "c2"},
		{"--resume", "c1", "--session-id", "c2"},
		{"-pr" + "c1", "--session-id=c2"},
	} {
		status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "args": args})
		if status != http.StatusBadRequest || doc["error"] != want {
			t.Errorf("%q: %d %v, want 400 %q", args, status, doc, want)
		}
	}
	if n := len(p.api.everyTerminal()); n != 0 {
		t.Fatalf("%d terminals were started", n)
	}
	status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "label": "twice", "args": []string{"--resume", "c1", "--session-id", "C1"}})
	if status != http.StatusCreated {
		t.Fatalf("the same conversation twice: %d %v", status, doc)
	}
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv})
	if want := "session twice is on conversation c1; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
		t.Fatalf("a resume of the conversation named twice: %d %v, want 409 %q", status, doc, want)
	}
	// A fork of c1 into c2 writes c2 and leaves c1 alone: it starts beside
	// the session on c1, and holds c2.
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 3, "label": "fork",
		"args": []string{"--resume", "c1", "--fork-session", "--session-id", "c2"}})
	if status != http.StatusCreated {
		t.Fatalf("a fork of c1 into c2: %d %v", status, doc)
	}
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": "c2"})
	if want := "session fork is on conversation c2; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
		t.Fatalf("a resume of the fork's conversation: %d %v, want 409 %q", status, doc, want)
	}
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 1, "args": []string{"--resume", "c3", "--fork-session", "--session-id", "c1"}})
	if want := "session twice is on conversation c1; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
		t.Fatalf("a fork into c1 while a session is on it: %d %v, want 409 %q", status, doc, want)
	}
}

// Claude Code's flags name Claude Code's conversations. A terminal on an
// account named as a codex one, whose arguments read like a claude resume,
// is on no conversation and claims none: a claude terminal resumes that
// conversation beside it, and arguments that would name two are not refused.
func TestACodexTerminalClaimsNoConversationFromItsArguments(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *terms{
		"a holder":    func(t *testing.T) *terms { return withHeld(t, nil) },
		"this server": func(t *testing.T) *terms { return withTerminals(t) },
	} {
		t.Run(name, func(t *testing.T) {
			p := open(t)
			bin := t.TempDir()
			fakecli.Install(t, bin, "codex", fakecli.Spec{Tty: true})
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			status, doc := terminalsResumePost(p.harness, map[string]any{"account": 2, "label": "cdx",
				"args": []string{"--resume", terminalsResumeConv}})
			if status != http.StatusCreated {
				t.Fatalf("the codex terminal: %d %v", status, doc)
			}
			if conv, _ := doc["conversation"].(string); conv != "" {
				t.Errorf("the codex terminal is on conversation %q", conv)
			}
			p.api.termsMu.Lock()
			_, held := p.api.resumeClaims[terminalsResumeConv]
			p.api.termsMu.Unlock()
			if held {
				t.Errorf("the codex terminal claimed conversation %s", terminalsResumeConv)
			}
			if d := p.describe(doc["id"].(string)); d["state"] == "ended" {
				t.Fatalf("the codex terminal ended before the claude one was asked for: %v", d)
			}
			status, doc = terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": terminalsResumeConv})
			if status != http.StatusCreated {
				t.Errorf("a claude resume beside the codex terminal: %d %v, want 201", status, doc)
			}
			status, doc = terminalsResumePost(p.harness, map[string]any{"account": 2,
				"args": []string{"--resume", "c2", "--session-id", "c3"}})
			// The codex account may be refused as busy, the first terminal
			// still running on its credential file; never for the arguments.
			if status == http.StatusBadRequest {
				t.Errorf("codex arguments that read as two conversations: %d %v, want them taken", status, doc)
			}
		})
	}
}

// A terminal this server runs, left to the rotation, that lands on a codex
// account lets go of what its claude-looking arguments seemed to name as soon
// as the account is chosen: a claude terminal resumes that conversation
// beside it while it runs.
func TestARotationChosenCodexTerminalLetsGoOfItsConversation(t *testing.T) {
	p := withTerminals(t)
	bin := t.TempDir()
	fakecli.Install(t, bin, "codex", fakecli.Spec{Tty: true})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	terminalsResumeQueue(p.harness, 2) // codex alone
	status, doc := terminalsResumePost(p.harness, map[string]any{"label": "cdx", "args": []string{"--resume", terminalsResumeConv}})
	if status != http.StatusCreated || terminalsResumeAccount(doc) != 2 {
		t.Fatalf("the terminal left to the rotation: %d %v, want it on codex account 2", status, doc)
	}
	p.api.termsMu.Lock()
	_, held := p.api.resumeClaims[terminalsResumeConv]
	p.api.termsMu.Unlock()
	if held {
		t.Errorf("the codex terminal holds conversation %s", terminalsResumeConv)
	}
	if d := p.describe(doc["id"].(string)); d["state"] == "ended" {
		t.Fatalf("the codex terminal ended before the claude one was asked for: %v", d)
	}
	codex := doc["id"].(string)
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": terminalsResumeConv, "label": "cl"})
	if status != http.StatusCreated {
		t.Fatalf("a claude resume beside the codex terminal: %d %v, want 201", status, doc)
	}
	// The codex terminal's end lets go of nothing more: the claude
	// terminal's claim on the conversation stands.
	if resp, raw := p.do("DELETE", "/v1/terminals/"+codex, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("stopping the codex terminal: %d %s", resp.StatusCode, raw)
	}
	p.waitEnded(codex)
	status, doc = terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": terminalsResumeConv})
	if want := "session cl is on conversation c1; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
		t.Errorf("a second claude resume once the codex terminal ended: %d %v, want 409 %q", status, doc, want)
	}
}

// resume is for a claude account's CLI: a shell has no conversation, another
// provider's CLI resumes with its own arguments, and an id that is not a
// Claude Code session id is not put on a command line.
func TestResumeIsClaudeOnlyAndNotForAShell(t *testing.T) {
	p := withHeld(t, nil, func(o *Options) { o.Terminal.Shell = true })
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"kind": "shell", "resume": terminalsResumeConv}, "a shell has no conversation to resume"},
		{map[string]any{"account": 2, "resume": terminalsResumeConv}, "resume names a Claude Code conversation; a codex account resumes with its own CLI's arguments"},
		{map[string]any{"account": 1, "resume": "--rc"}, `resume is a Claude Code session id, and "--rc" is not one`},
	} {
		if status, doc := terminalsResumePost(p.harness, c.body); status != http.StatusBadRequest || doc["error"] != c.want {
			t.Errorf("%v: %d %v, want 400 %q", c.body, status, doc, c.want)
		}
	}
	if n := len(p.api.everyTerminal()); n != 0 {
		t.Fatalf("%d terminals were started", n)
	}
}

// Arguments that pick a conversation themselves, or a session elsewhere, are
// refused beside resume, in every spelling Claude Code reads, bundles of
// short flags included, and one with a letter rota does not know; each
// refusal names the flag. A word that is only another flag's value, or
// comes after "--", is taken.
func TestResumeBesideAConversationFlagIsRefused(t *testing.T) {
	p := withHeld(t, nil)
	for _, c := range []struct {
		args []string
		flag string
	}{
		{[]string{"-c"}, "-c"}, {[]string{"--continue"}, "--continue"}, {[]string{"--resume", "x"}, "--resume"},
		{[]string{"--resume=x"}, "--resume"}, {[]string{"-r"}, "-r"}, {[]string{"-rx"}, "-r"},
		{[]string{"--session-id", "x"}, "--session-id"}, {[]string{"--fork-session"}, "--fork-session"},
		{[]string{"--from-pr", "7"}, "--from-pr"}, {[]string{"--model", "opus", "-c"}, "-c"},
		{[]string{"-pc"}, "-c"}, {[]string{"-pr", "other"}, "-r"}, {[]string{"-prother"}, "-r"},
		{[]string{"--teleport"}, "--teleport"}, {[]string{"--cloud", "a task"}, "--cloud"},
		{[]string{"--remote", "a task"}, "--remote"}, {[]string{"-xc"}, "-xc"}, {[]string{"-pxc"}, "-pxc"},
		{[]string{"-yc"}, "-yc"},
	} {
		want := "resume picks the conversation; its arguments may not pick another (" + c.flag + ")"
		if status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": terminalsResumeConv, "args": c.args}); status != http.StatusBadRequest || doc["error"] != want {
			t.Errorf("args %q: %d %v, want 400 %q", c.args, status, doc, want)
		}
	}
	for _, args := range [][]string{
		{"--model", "opus", "--", "-c"},
		{"--append-system-prompt", "-c is a flag"},
		{"--model", "-rfoo"},
	} {
		status, doc := terminalsResumePost(p.harness, map[string]any{"account": 1, "resume": terminalsResumeConv, "args": args})
		if status != http.StatusCreated {
			t.Fatalf("args %q pick no conversation: %d %v", args, status, doc)
		}
		heldChangeStop(t, p, doc["id"].(string))
	}
}

// A resume refused for its arguments copies nothing, whatever refuses it:
// Remote Control asked for from a token, or over the socket a --settings
// that cannot be folded into the guard. The transcript stays out of the
// target's home, and its Remote Control setting is as it was.
func TestARefusedResumeCopiesNothing(t *testing.T) {
	p := withHeld(t, nil)
	terminalsResumeOwn(p.harness)
	terminalsResumeWrite(t, p.harness, 1, terminalsResumeConv)
	for _, c := range []struct {
		via    *harness
		args   []string
		status int
		want   string
	}{
		{p.harness, []string{"--remote-control"}, http.StatusForbidden, remoteArgsLocal},
		{p.harness.socket(), []string{"--settings", filepath.Join(p.root, "missing.json")}, http.StatusBadRequest, guardUnread},
	} {
		status, doc := terminalsResumePost(c.via, map[string]any{"account": 3, "resume": terminalsResumeConv, "args": c.args})
		if status != c.status || doc["error"] != c.want {
			t.Fatalf("%q: %d %v, want %d %q", c.args, status, doc, c.status, c.want)
		}
		if _, err := os.Stat(terminalsResumeTranscript(p.harness, 3, terminalsResumeConv)); err == nil {
			t.Fatalf("the resume refused for %q copied the transcript to account 3", c.args)
		}
	}
	if p.storedRemoteControl(3) {
		t.Fatal("a refused resume turned account 3's Remote Control on")
	}
	if n := len(p.api.everyTerminal()); n != 0 {
		t.Fatalf("%d terminals were started", n)
	}
}

/* ------------------------------------------- one conversation, one session --- */

// A PATCH resume of a stopped session and a new terminal on the same
// conversation never both start: each claims the conversation in one step
// with its check, whichever comes first. Each order is shown with the first
// held on its way, and then both are raced, a hundred times.
func TestAResumeAndANewTerminalOnOneConversationStartOne(t *testing.T) {
	t.Run("a resume on its way first", func(t *testing.T) {
		p := withHeld(t, []string{"FAKE_HOLDER_SLOW=1s"})
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
		answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
		heldChangeOnItsWay(t, p, id)
		status, doc := terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": heldChangeConv})
		if want := "session old is on conversation 0b5c7f1e; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
			t.Fatalf("a new terminal while a resume is on its way: %d %v, want 409 %q", status, doc, want)
		}
		if doc := <-answer; doc["status"] != http.StatusOK {
			t.Fatalf("the resume answered %v", doc)
		}
	})
	t.Run("a new terminal on its way first", func(t *testing.T) {
		p := withHeld(t, []string{"FAKE_HOLDER_SLOW=1s"})
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
		posted := make(chan int, 1)
		go func() {
			resp, _ := p.do("POST", "/v1/terminals", map[string]any{"account": 3, "resume": heldChangeConv, "label": "new"})
			posted <- resp.StatusCode
		}()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			p.api.termsMu.Lock()
			_, claimed := p.api.resumeClaims[heldChangeConv]
			p.api.termsMu.Unlock()
			if claimed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the new terminal never claimed its conversation")
			}
		}
		status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
		if want := "session new is on conversation 0b5c7f1e; attach to it, or m moves it"; status != http.StatusConflict || doc["error"] != want {
			t.Fatalf("a resume while a new terminal is on its way: %d %v, want 409 %q", status, doc, want)
		}
		if got := <-posted; got != http.StatusCreated {
			t.Fatalf("the new terminal answered %d", got)
		}
		// Listed on its conversation, it holds it still.
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusConflict || doc["reason"] != "conversation" {
			t.Fatalf("a resume once the new terminal is live: %d %v", status, doc)
		}
	})
	t.Run("raced", func(t *testing.T) {
		p := withHeld(t, nil)
		for i := range 100 {
			conv := fmt.Sprintf("%08x-0000-4000-8000-000000000001", i)
			id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: conv})
			start := make(chan struct{})
			var (
				wg        sync.WaitGroup
				patched   map[string]any
				posted    int
				postedDoc map[string]any
			)
			patch := func() { patched = <-heldChangeLater(p.harness, id, map[string]any{"resume": true}) }
			post := func() {
				posted, postedDoc = terminalsResumePost(p.harness, map[string]any{"account": 3, "resume": conv})
			}
			first, second := patch, post
			if i%2 == 1 {
				first, second = post, patch
			}
			wg.Go(func() { <-start; first() })
			wg.Go(func() { <-start; second() })
			close(start)
			wg.Wait()
			won := 0
			if patched["status"] == http.StatusOK {
				won++
				heldChangeStop(t, p, id)
			} else if patched["status"] != http.StatusConflict || patched["reason"] != "conversation" {
				t.Fatalf("try %d: the resume answered %v", i, patched)
			}
			if posted == http.StatusCreated {
				won++
				heldChangeStop(t, p, postedDoc["id"].(string))
			} else if posted != http.StatusConflict || postedDoc["reason"] != "conversation" {
				t.Fatalf("try %d: the new terminal answered %d %v", i, posted, postedDoc)
			}
			if won != 1 {
				t.Fatalf("try %d: %d of a resume and a new terminal on one conversation started (%v, %d %v)", i, won, patched, posted, postedDoc)
			}
		}
		p.api.termsMu.Lock()
		left := len(p.api.resumeClaims)
		p.api.termsMu.Unlock()
		if left != 0 {
			t.Fatalf("%d claims on conversations are left over", left)
		}
	})
}

/* ------------------------------------------------- a stop wins a resume --- */

// A stop of a stopped session whose resume is on its way wins: the DELETE
// is answered at once, the resume is answered that the stop ended it, and
// the session reads stopped and resumable, never said to have started and
// never listed live, with nothing of the resume left over. Meanwhile a send
// and an attach are told the session is being resumed. So for a session
// this server still has in memory, and for one known only from its record.
// The name is the plan's: a stopped session's move takes the same way
// (startStopped), and Task 6 adds its own case.
func TestAStopDuringAStoppedMoveWins(t *testing.T) {
	for name, stopped := range map[string]func(*testing.T, *terms) string{
		"in memory": func(t *testing.T, p *terms) string {
			id := p.start(map[string]any{"account": 1, "label": "back"})["id"].(string)
			heldChangeStop(t, p, id)
			return id
		},
		"from its record": func(t *testing.T, p *terms) string {
			return heldChangeRecord(t, p, holdwire.Meta{Name: "back", Conversation: heldChangeConv})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s"})
			id := stopped(t, p)
			answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
			heldChangeOnItsWay(t, p, id)
			for _, c := range []struct{ method, path string }{
				{"POST", "/v1/terminals/" + id + "/messages"},
				{"GET", "/v1/terminals/" + id + "/ws"},
			} {
				var body any
				if c.method == "POST" {
					body = map[string]any{"text": "hi"}
				}
				if resp, raw := p.do(c.method, c.path, body); resp.StatusCode != http.StatusConflict || errorOf(string(raw)) != "terminal back is being resumed" {
					t.Errorf("%s %s while it resumes: %d %s", c.method, c.path, resp.StatusCode, raw)
				}
			}
			if resp, raw := p.as(p.alice, "DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("DELETE while it resumes: %d %s, want 200", resp.StatusCode, raw)
			}
			doc := <-answer
			if want := "a stop by alice ended the resume; the session is stopped"; doc["status"] != http.StatusConflict ||
				doc["reason"] != "moving" || doc["error"] != want {
				t.Fatalf("the resume answered %v, want 409 moving %q", doc, want)
			}
			rec := heldChangeWaitStopped(t, p, id)
			if !rec.Resumable() {
				t.Fatalf("the record reads %s, not resumable", rec.State)
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if d := p.describe(id); (d["state"] == "ended" || d["state"] == "interrupted") && d["resumable"] == true {
					break
				} else if time.Now().After(deadline) {
					t.Fatalf("the session reads %v, want stopped and resumable", d)
				}
			}
			if ts := p.api.findTerminal(id); ts != nil && !ts.over() {
				t.Fatal("the session is listed live")
			}
			if said := sessOf(p.api, events.SessionStarted, id); len(said) > 1 || (name == "from its record" && len(said) > 0) {
				t.Fatalf("a resume a stop ended was said to have started: %+v", said)
			}
			p.api.termsMu.Lock()
			_, pending := p.api.pending[id]
			_, cancelled := p.api.cancelled[id]
			_, claimed := p.api.resumingRecords[id]
			p.api.termsMu.Unlock()
			if pending || cancelled || claimed {
				t.Fatalf("left over: pending %v, cancelled %v, claimed record %v", pending, cancelled, claimed)
			}
			// And the next resume starts.
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
				t.Fatalf("a resume after the stop: %d %v", status, doc)
			}
		})
	}
}

// A stop that comes once the resume has got there stops the session it
// started, as any stop of a live session does.
func TestAStopAfterTheResumeStopsTheSession(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "back", Conversation: heldChangeConv})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	if p.api.cancelPending(id, "alice") {
		t.Fatal("a live session's resume was cancelled")
	}
	heldChangeStop(t, p, id)
	wants(t, "after the stop", p.waitEnded(id), map[string]any{"resumable": true})
}

/* ------------------------------------------- which home holds it (I9) --- */

// Which accounts hold a conversation is what sessions.In lists for their
// homes, by a stat per project folder rather than by opening every
// transcript: a copy in a project folder, none, a project folder that is a
// link to outside the home, a transcript named in upper case, a folder
// several accounts name (one of them through a link to it), and two copies
// of which the newer wins. A conversation no home holds goes to the
// rotation's first claude account, 1.
func TestTheHolderLookupAgreesWithSessionsIn(t *testing.T) {
	h := newHarness(t, Options{})
	shared := filepath.Join(t.TempDir(), "shared")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, link); err != nil {
		t.Fatal(err)
	}
	terminalsResumeOwn(h)
	write := func(home, folder, conv string, at time.Time, size int) {
		path := filepath.Join(home, "projects", folder, conv+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	home := func(n int) string { return filepath.Join(h.dir, "homes", "claude-"+strconv.Itoa(n)) }
	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	const (
		only   = "0a000000-0000-4000-8000-000000000001" // in 1's home
		none   = "0a000000-0000-4000-8000-000000000002" // nowhere
		linked = "0a000000-0000-4000-8000-000000000003" // in 3's, through a linked project folder
		both   = "0a000000-0000-4000-8000-000000000004" // in 1's, and newer in 3's
		same   = "0a000000-0000-4000-8000-000000000005" // in 1's and 3's, as new and as large
		upper  = "0a000000-0000-4000-8000-000000000006" // in 3's, its file named in upper case
	)
	write(home(1), "-tmp-x", only, then, 10)
	outside := filepath.Join(t.TempDir(), "outside")
	write(outside, "-tmp-y", linked, then, 10)
	if err := os.MkdirAll(filepath.Join(home(3), "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "projects", "-tmp-y"), filepath.Join(home(3), "projects", "-tmp-y")); err != nil {
		t.Fatal(err)
	}
	write(home(1), "-tmp-x", both, then, 10)
	write(home(3), "-tmp-z", both, then.Add(time.Minute), 10)
	write(home(1), "-tmp-x", same, then, 10)
	write(home(3), "-tmp-x", same, then, 10)
	write(home(3), "-tmp-x", strings.ToUpper(upper), then, 10)

	// What sessions.In lists for each account's home, against the lookup.
	agree := func(what string, wantChoice map[string]int, spent bool) {
		t.Helper()
		st, err := h.api.openStore()
		if err != nil {
			t.Fatal(err)
		}
		inChoice := map[string]int{}
		for _, conv := range []string{only, none, linked, both, same, upper} {
			var newest time.Time
			for _, a := range st.Accounts {
				if a.Provider != "claude" || a.Dead {
					continue
				}
				dir, _ := sessions.ConfigHome(a, st.Home(a))
				found, _, err := sessions.In(a, dir, 0)
				if err != nil {
					t.Fatal(err)
				}
				var listed *sessions.Session
				for i := range found {
					if strings.EqualFold(found[i].ID, conv) {
						listed = &found[i]
					}
				}
				if mine := terminalsTranscript(dir, conv); (mine != nil) != (listed != nil) {
					t.Errorf("%s: account %d, %s: the lookup says held %v, sessions.In %v", what, a.ID, conv, mine != nil, listed != nil)
				}
				if listed != nil && listed.At.After(newest) {
					newest, inChoice[conv] = listed.At, a.ID
				}
			}
		}
		st.Close()
		for conv, want := range wantChoice {
			got, err := h.api.terminalsHolder(sessAs(), conv)
			if err != nil || got != want || (inChoice[conv] != 0 && !spent && inChoice[conv] != want) {
				t.Errorf("%s: %s goes to account %d (%v), sessions.In's newest is %d; want %d", what, conv, got, err, inChoice[conv], want)
			}
		}
	}
	agree("own homes", map[string]int{only: 1, none: 1, linked: 1, both: 3, same: 1, upper: 3}, false)

	// Accounts 1 and 3 name one folder, 3 through a link to it: one home,
	// read once, and its conversation goes to the first of them.
	write(shared, "-tmp-x", only, then, 10)
	terminalsResumeSet(h, 1, "sessions", shared)
	terminalsResumeSet(h, 3, "sessions", link)
	agree("a shared folder", map[string]int{only: 1, none: 1}, false)
	terminalsResumeSpend(h, 1)
	agree("a shared folder, 1 over its limit", map[string]int{only: 3}, true)
}

/* --------------------------------------- what changed before the claim --- */

// terminalsResumeWindow runs in, once, in the moment a resume of id has read
// the session's record and has not yet claimed it. A resume in may itself
// make passes through that moment, and is let through.
func terminalsResumeWindow(t *testing.T, id string, in func()) {
	t.Helper()
	was := heldChangeBeforeClaim
	var ran atomic.Bool
	heldChangeBeforeClaim = func(got string) {
		if got == id && ran.CompareAndSwap(false, true) {
			in()
		}
	}
	t.Cleanup(func() { heldChangeBeforeClaim = was })
}

// terminalsResumeMeta changes a stopped session's record in place.
func terminalsResumeMeta(t *testing.T, p *terms, id string, change func(*holdwire.Meta)) {
	t.Helper()
	dir := holdwire.Dir(p.terminals(), id)
	m, err := holdwire.ReadMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	change(m)
	if err := holdwire.WriteMeta(dir, m); err != nil {
		t.Fatal(err)
	}
}

// A resume reads the session's record again once it has claimed it, since
// it was read before: one forgotten, started again, moved to another
// conversation or to another account in that moment starts nothing and is
// refused saying which; one resumed and stopped again in that moment goes on
// from where that life got to, never from further back.
func TestAResumeReadsItsSessionAgainOnceClaimed(t *testing.T) {
	for _, c := range []struct {
		name           string
		in             func(t *testing.T, p *terms, id string)
		status         int
		reason, answer string
	}{
		{"forgotten", func(t *testing.T, p *terms, id string) {
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true}); status != http.StatusOK {
				t.Fatalf("forget: %d %v", status, doc)
			}
		}, http.StatusNotFound, "not_found", "session old was forgotten while the resume was asked for"},
		{"started again", func(t *testing.T, p *terms, id string) {
			release, err := holdwire.Lock(holdwire.Dir(p.terminals(), id))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
		}, http.StatusConflict, "running", "session old started again while the resume was asked for; stop it first"},
		{"another conversation", func(t *testing.T, p *terms, id string) {
			terminalsResumeMeta(t, p, id, func(m *holdwire.Meta) { m.Conversation = heldChangeConv2 })
		}, http.StatusConflict, "moving", "session old is on another conversation now; ask again"},
		{"another account", func(t *testing.T, p *terms, id string) {
			terminalsResumeMeta(t, p, id, func(m *holdwire.Meta) { m.Account = 3 })
		}, http.StatusConflict, "moving", "session old moved to account 3 while the resume was asked for; ask again"},
		{"no longer resumable", func(t *testing.T, p *terms, id string) {
			terminalsResumeMeta(t, p, id, func(m *holdwire.Meta) { m.Args = []string{"--cloud", "a task"} })
		}, http.StatusConflict, "conversation", "session old was started with --cloud, --remote or --teleport, so its conversation is not on this machine to resume"},
		{"unreadable", func(t *testing.T, p *terms, id string) {
			if err := os.WriteFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id)), []byte("not a record"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "foreign", "session old's record cannot be read any more, so the resume is not made"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var holders atomic.Int32
			p, _ := heldChangeRig(t, nil, func(o *Options) {
				hold := o.HoldCommand
				o.HoldCommand = func() *exec.Cmd {
					holders.Add(1)
					return hold()
				}
			})
			id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
			terminalsResumeWindow(t, id, func() { c.in(t, p, id) })
			status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
			if status != c.status || doc["reason"] != c.reason || doc["error"] != c.answer {
				t.Fatalf("the resume answered %d %v, want %d %s %q", status, doc, c.status, c.reason, c.answer)
			}
			if n := holders.Load(); n != 0 {
				t.Fatalf("%d holders were started", n)
			}
			p.api.termsMu.Lock()
			_, pending := p.api.pending[id]
			_, claimed := p.api.resumingRecords[id]
			p.api.termsMu.Unlock()
			if pending || claimed {
				t.Fatalf("left over: pending %v, claimed record %v", pending, claimed)
			}
		})
	}

	t.Run("resumed and stopped", func(t *testing.T) {
		const printed = "a life in between printed thirty-nine.." // 39 bytes
		p, log := heldChangeRig(t, []string{"FAKE_HOLDER_PRINT=" + printed})
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
		terminalsResumeWindow(t, id, func() {
			if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
				t.Fatalf("the resume in between: %d %v", status, doc)
			}
			p.waitOffset(id, len(printed))
			if rec := heldChangeStop(t, p, id); rec.Meta.End != int64(len(printed)) {
				t.Fatalf("the life in between ended at %d, want %d", rec.Meta.End, len(printed))
			}
		})
		status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
		if status != http.StatusOK {
			t.Fatalf("the resume answered %d %v", status, doc)
		}
		if r := heldRequest(t, log); r.Offset != int64(len(printed)) {
			t.Fatalf("the holder goes on from %d, want %d, where the life in between got to", r.Offset, len(printed))
		}
	})

	// A life in between that this server never held, as another daemon's
	// would be: only its record says where it got to.
	t.Run("a record that got further", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
		terminalsResumeWindow(t, id, func() {
			terminalsResumeMeta(t, p, id, func(m *holdwire.Meta) { m.End = 39 })
		})
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
			t.Fatalf("the resume answered %d %v", status, doc)
		}
		if r := heldRequest(t, log); r.Offset != 39 {
			t.Fatalf("the holder goes on from %d, want 39, where the record says the session got to", r.Offset)
		}
	})
}
