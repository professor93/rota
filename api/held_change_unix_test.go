//go:build linux || darwin

package api

import (
	"bytes"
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
	"syscall"
	"testing"
	"time"

	"github.com/professor93/rota/internal/events"
	"github.com/professor93/rota/internal/holdwire"
)

// These are about resuming and forgetting a held session through PATCH
// /v1/terminals/{id}, on the fake holder (fakeholder_test.go), which runs
// no CLI. The accounts' Remote Control is off unless a case says
// otherwise, so a relaunched session is handed sec-rc's guard --settings at
// both ends of its arguments, with --resume first among the rest.

/* ------------------------------------------------------------ the harness --- */

// heldChangeConv and heldChangeConv2 are conversations, shaped as Claude
// Code's session ids are.
const (
	heldChangeConv  = "0b5c7f1e-6a2d-4e8b-9c3f-2d1a7e6b5c4d"
	heldChangeConv2 = "9d8e7f6a-5b4c-4d3e-8f2a-1b0c9d8e7f6a"
)

// heldChangeRig is withHeld whose fake says it is on heldChangeConv, and
// logs the last request a holder was handed (heldRequest reads it).
func heldChangeRig(t *testing.T, env []string, tune ...func(*Options)) (*terms, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "request.json")
	return withHeld(t, append([]string{"FAKE_HOLDER_CONVERSATION=" + heldChangeConv, "FAKE_HOLDER_LOG=" + log}, env...), tune...), log
}

// heldChangePatch sends one PATCH through h.
func heldChangePatch(h *harness, id string, body map[string]any) (int, map[string]any) {
	h.t.Helper()
	resp, raw := h.do("PATCH", "/v1/terminals/"+id, body)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		h.t.Fatalf("PATCH %s answered %d %q", id, resp.StatusCode, raw)
	}
	return resp.StatusCode, doc
}

// heldChangeWaitStopped waits for a session's record to read stopped.
func heldChangeWaitStopped(t *testing.T, p *terms, id string) holdwire.Record {
	t.Helper()
	var r holdwire.Record
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if r = holdwire.Judge(p.terminals(), id); r.State == holdwire.StateEnded || r.State == holdwire.StateInterrupted {
			return r
		}
	}
	t.Fatalf("session %s never read stopped: %s %v", id, r.State, r.Err)
	return r
}

// heldChangeStop stops a session, as DELETE does, and waits for its record
// to read stopped.
func heldChangeStop(t *testing.T, p *terms, id string) holdwire.Record {
	t.Helper()
	if resp, raw := p.do("DELETE", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE %s: %d %s", id, resp.StatusCode, raw)
	}
	return heldChangeWaitStopped(t, p, id)
}

// heldChangeType attaches as alice, types line, and waits for the fake's
// answer to it.
func heldChangeType(p *terms, id, line string) *term {
	p.tt.Helper()
	tm := p.attach(id, p.alice, "")
	tm.waitType("hello")
	tm.typeIn(line + "\r")
	if !strings.HasPrefix(line, "exit ") {
		tm.waitOut("got:" + line)
	}
	return tm
}

// heldChangeRecord writes a stopped claude session's record on account 1,
// in p.root, on heldChangeConv unless m says otherwise.
func heldChangeRecord(t *testing.T, p *terms, m holdwire.Meta) string {
	t.Helper()
	if m.Kind == "" {
		m.Kind, m.Account, m.Provider = holdwire.KindAccount, 1, "claude"
	}
	if m.Cwd == "" {
		m.Cwd = p.root
	}
	if m.Exit == nil {
		m.Exit, m.Ended = code(0), time.Now().Add(-time.Hour)
	}
	return writeRecord(t, p.terminals(), m)
}

// heldChangeListed is how many times the listing names id.
func heldChangeListed(p *terms, id string) int {
	p.tt.Helper()
	_, raw := p.do("GET", "/v1/terminals", nil)
	var body struct {
		Terminals []map[string]any `json:"terminals"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		p.tt.Fatal(err)
	}
	n := 0
	for _, doc := range body.Terminals {
		if doc["id"] == id {
			n++
		}
	}
	return n
}

// heldChangeOnItsWay waits for a resume of id to be on its way: the session
// claimed (heldChangeClaim), and its next life not listed yet.
func heldChangeOnItsWay(t *testing.T, p *terms, id string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		p.api.termsMu.Lock()
		started, on := p.api.pending[id]
		ts := p.api.terms[id]
		p.api.termsMu.Unlock()
		if on && started && (ts == nil || ts.over()) {
			return
		}
	}
	t.Fatalf("the resume of %s never got on its way", id)
}

// heldChangeLater sends a PATCH in the background, and answers its status
// and document once it is answered.
func heldChangeLater(h *harness, id string, body map[string]any) <-chan map[string]any {
	out := make(chan map[string]any, 1)
	go func() {
		resp, raw := h.do("PATCH", "/v1/terminals/"+id, body)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
		doc["status"] = resp.StatusCode
		out <- doc
	}()
	return out
}

/* ------------------------------------------------------------- resuming --- */

// A stopped session resumed starts again under its own id, on its
// conversation, at the requester's size, its arguments rebuilt: the prompt
// is gone, --resume comes first, and the guard is decided for the account
// as it is now. Its output goes on from where it had got to, and it is
// listed once.
func TestResumeStartsTheSameSessionOnItsConversation(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := p.start(map[string]any{"account": 1, "args": []string{"--model", "opus", "fix it"}})["id"].(string)
	heldChangeType(p, id, "first")
	rec := heldChangeStop(t, p, id)
	if rec.Meta.End == 0 || rec.Meta.Conversation != heldChangeConv {
		t.Fatalf("the stopped record says end %d on %q, want where its output got to on %s", rec.Meta.End, rec.Meta.Conversation, heldChangeConv)
	}
	status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true, "cols": 100, "rows": 30})
	if status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	wants(t, "the resumed session", doc, map[string]any{"id": id, "state": "live", "cols": 100.0, "rows": 30.0, "conversation": heldChangeConv})
	r := heldRequest(t, log)
	want := []string{"--resume", heldChangeConv, "--model", "opus"}
	if r.ID != id || heldGuard(t, p, r) == nil || !slices.Equal(guardRest(r.Args), want) {
		t.Fatalf("the holder was handed %s %q, want %s with the guard around %q", r.ID, r.Args, id, want)
	}
	if r.Conversation != heldChangeConv || r.Offset < rec.Meta.End || r.Cols != 100 || r.Rows != 30 {
		t.Fatalf("the holder was handed conversation %q, offset %d, %dx%d; want %s from %d at 100x30",
			r.Conversation, r.Offset, r.Cols, r.Rows, heldChangeConv, rec.Meta.End)
	}
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("the resumed session is listed %d times", n)
	}

	// With the account's Remote Control on, there is no guard. (The first
	// is stopped again, since the fake says every session is on one
	// conversation.)
	heldChangeStop(t, p, id)
	p.turnOn(3)
	on := p.start(map[string]any{"account": 3, "args": []string{"--model", "opus", "fix it"}})["id"].(string)
	heldChangeStop(t, p, on)
	if status, doc := heldChangePatch(p.harness, on, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume with Remote Control on: %d %v", status, doc)
	}
	if r := heldRequest(t, log); !slices.Equal(r.Args, want) || r.Guard != "" {
		t.Fatalf("with Remote Control on, the holder was handed %q (guard %q), want %q", r.Args, r.Guard, want)
	}
}

// A resumed session is on its conversation from the moment it starts, before
// its CLI says anything, and it is not resumable while it lives.
func TestAResumedSessionKnowsItsConversationAtOnce(t *testing.T) {
	p := withHeld(t, nil) // a fake that never reports a registry
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
	if status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	wants(t, "the answer", doc, map[string]any{"state": "live", "conversation": heldChangeConv, "resumable": false,
		"cols": 120.0, "rows": 40.0})
	wants(t, "its description", p.describe(id), map[string]any{"state": "live", "conversation": heldChangeConv, "resumable": false})
}

// A session that ended and one that was interrupted can both be resumed, as
// this server describes them and as their records do. A codex session
// cannot.
func TestAnEndedAndAnInterruptedSessionAreBothResumable(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	ended := p.start(nil)["id"].(string)
	p.waitFor(ended, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	heldChangeStop(t, p, ended)
	wants(t, "an ended session", p.waitEnded(ended), map[string]any{"state": "ended", "resumable": true})

	cut := p.start(nil)
	cutID := cut["id"].(string)
	p.waitFor(cutID, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	if err := syscall.Kill(int(cut["pid"].(float64)), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	wants(t, "an interrupted session", p.waitFor(cutID, 10*time.Second, func(d map[string]any) bool { return d["state"] == "interrupted" }),
		map[string]any{"resumable": true})

	codex := p.start(map[string]any{"account": 2})["id"].(string)
	heldChangeStop(t, p, codex)
	wants(t, "a codex session", p.waitEnded(codex), map[string]any{"resumable": false})

	// From their records, once this server no longer keeps them.
	for _, id := range []string{ended, cutID, codex} {
		p.api.dropTerminal(id)
	}
	listed := p.list()
	for id, want := range map[string]bool{ended: true, cutID: true, codex: false} {
		if listed[id]["resumable"] != want {
			t.Errorf("session %s from its record: resumable %v, want %v (%v)", id, listed[id]["resumable"], want, listed[id])
		}
	}
	interrupted := writeRecord(t, p.terminals(), holdwire.Meta{Conversation: heldChangeConv2, Cwd: p.root})
	if doc := p.list()[interrupted]; doc["state"] != "interrupted" || doc["resumable"] != true {
		t.Errorf("an interrupted record: %v, want interrupted and resumable", doc)
	}
}

// What cannot be resumed is refused in its own words, and with the reason a
// program reads: a session that runs, a codex session, a shell, a claude
// session whose conversation rota never learned or cannot hand to
// --resume, one whose conversation is elsewhere, one made by a rota this
// one cannot read, an id nobody knows, and any terminal of a server that
// runs its terminals itself.
func TestResumeRefusesWhatItCannot(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	live := p.start(map[string]any{"account": 1, "label": "busy"})["id"].(string)
	for _, c := range []struct {
		what, id   string
		status     int
		reason, is string
	}{
		{"a live session", live, 409, "running", "session busy is running; only a stopped session is resumed or forgotten"},
		{"a codex session", heldChangeRecord(t, p, holdwire.Meta{Kind: holdwire.KindAccount, Account: 2, Provider: "codex", Conversation: heldChangeConv}),
			409, "conversation", "only a Claude Code session resumes: rota knows its conversation from Claude Code's own registry"},
		{"a shell", heldChangeRecord(t, p, holdwire.Meta{Kind: holdwire.KindShell}),
			409, "conversation", "a shell has no conversation to resume"},
		{"no conversation", heldChangeRecord(t, p, holdwire.Meta{Name: "quiet"}),
			409, "conversation", "rota never learned which conversation session quiet was in; rota run 1 --resume <id> resumes one by its id"},
		{"a conversation that is no session id", heldChangeRecord(t, p, holdwire.Meta{Name: "odd", Conversation: "--rc"}),
			409, "conversation", `session odd's conversation, "--rc", is not a Claude Code session id, so rota does not hand it to --resume`},
		{"a cloud session", heldChangeRecord(t, p, holdwire.Meta{Name: "cloud", Conversation: heldChangeConv, Args: []string{"--cloud"}}),
			409, "conversation", "session cloud was started with --cloud, --remote or --teleport, so its conversation is not on this machine to resume"},
		{"an unknown id", "00000000000000ff", 404, "", "no terminal 00000000000000ff"},
		{"a name that is no id", "not-an-id", 404, "", "no terminal not-an-id"},
	} {
		raw, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), c.id)))
		status, doc := heldChangePatch(p.harness, c.id, map[string]any{"resume": true})
		if status != c.status || doc["error"] != c.is || (c.reason != "" && doc["reason"] != c.reason) {
			t.Errorf("%s: %d %v, want %d %s %q", c.what, status, doc, c.status, c.reason, c.is)
		}
		if after, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), c.id))); !bytes.Equal(raw, after) {
			t.Errorf("%s: a refused resume changed the record", c.what)
		}
	}
	foreign, _ := holdOutside(t, p.dir, "FAKE_HOLDER_MAJOR=99")
	if status, doc := heldChangePatch(p.harness, foreign, map[string]any{"resume": true}); status != 409 || doc["reason"] != "foreign" {
		t.Errorf("a session another rota made: %d %v, want 409 foreign", status, doc)
	}
	if status, doc := heldChangePatch(p.harness, foreign, map[string]any{"forget": true}); status != 409 || doc["reason"] != "foreign" {
		t.Errorf("forgetting a session another rota made: %d %v, want 409 foreign", status, doc)
	}
	if _, err := os.Stat(log); err == nil {
		// Only the live session's holder was started.
		if r := heldRequest(t, log); r.ID != live {
			t.Errorf("a refused resume started a holder: %+v", r)
		}
	}

	fg := withTerminals(t)
	if status, doc := heldChangePatch(fg.harness, "0123456789abcdef", map[string]any{"resume": true}); status != 409 || doc["reason"] != "not_held" {
		t.Errorf("a foreground server: %d %v, want 409 not_held", status, doc)
	}
}

// One conversation runs in one session at a time: a stopped session on a
// conversation another session is live on is not resumed, and the answer
// names that one.
func TestAConversationRunsInOneSessionAtATime(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	old := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
	busy := p.start(map[string]any{"account": 1, "label": "busy"})["id"].(string)
	p.waitFor(busy, 5*time.Second, func(d map[string]any) bool { return d["conversation"] == heldChangeConv })
	status, doc := heldChangePatch(p.harness, old, map[string]any{"resume": true})
	if want := "session busy is on conversation 0b5c7f1e; attach to it, or m moves it"; status != 409 || doc["reason"] != "conversation" || doc["error"] != want {
		t.Fatalf("resuming beside a live session on its conversation: %d %v, want 409 %q", status, doc, want)
	}
	// And beside a session on it that this server is not linked to.
	p.api.dropTerminal(busy)
	other := heldChangeRecord(t, p, holdwire.Meta{Name: "other", Conversation: heldChangeConv})
	if status, doc := heldChangePatch(p.harness, other, map[string]any{"resume": true}); status != 409 || doc["reason"] != "conversation" {
		t.Fatalf("resuming beside a running record on its conversation: %d %v, want 409 conversation", status, doc)
	}
}

// Saved arguments that ask for Remote Control are taken up again only by
// this machine's own user: from a token the resume is refused before
// anything starts and the account is left as it was; over the socket the
// account is readied and the arguments carry it.
func TestResumeHoldsRemoteControlToTheRule(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	// Accounts 1 and 3 on logins kept in their homes, which Remote Control
	// needs.
	heldLogin(t, p, time.Now().Add(time.Hour))
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "rc", Conversation: heldChangeConv, Args: []string{"--remote-control"}})
	status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
	want := "session rc was started with Remote Control, which is taken up again only from this machine: the TUI, or rota run --attach"
	if status != http.StatusForbidden || doc["error"] != want {
		t.Fatalf("from a token: %d %v, want 403 %q", status, doc, want)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a refused resume started a holder")
	}
	if p.storedRemoteControl(1) {
		t.Fatal("a refused resume turned the account's Remote Control on")
	}
	local := p.door(&localControl)
	if status, doc := heldChangePatch(local.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("over the socket: %d %v", status, doc)
	}
	if !p.storedRemoteControl(1) {
		t.Fatal("a resume over the socket did not ready the account")
	}
	if r := heldRequest(t, log); !slices.Equal(r.Args, []string{"--resume", heldChangeConv, "--remote-control"}) || r.Guard != "" {
		t.Fatalf("over the socket the holder was handed %q (guard %q)", r.Args, r.Guard)
	}
}

// Whether the session is launched behind the guard against Remote Control
// is decided at the resume, for the account as it is then, and from the
// session's own --settings as they read then: never carried over from its
// last launch.
func TestResumeDecidesDisablingAfresh(t *testing.T) {
	t.Run("the setting turned on since", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		id := p.start(map[string]any{"account": 1, "args": []string{"--model", "opus"}})["id"].(string)
		if heldGuard(t, p, heldRequest(t, log)) == nil {
			t.Fatal("the first launch had no guard, so this proves nothing")
		}
		heldChangeStop(t, p, id)
		p.turnOn(1)
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
			t.Fatalf("%d %v", status, doc)
		}
		r := heldRequest(t, log)
		if r.Guard != "" || strings.Contains(strings.Join(r.Args, " "), "disableRemoteControl") ||
			!slices.Equal(r.Args, []string{"--resume", heldChangeConv, "--model", "opus"}) {
			t.Fatalf("resumed with Remote Control on: %q, guard %q", r.Args, r.Guard)
		}
	})
	t.Run("inline settings, the setting turned on since", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		id := p.start(map[string]any{"account": 1, "args": []string{"--settings", `{"model":"x"}`}})["id"].(string)
		heldChangeStop(t, p, id)
		p.turnOn(1)
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
			t.Fatalf("%d %v", status, doc)
		}
		r := heldRequest(t, log)
		if want := []string{"--resume", heldChangeConv, "--settings", `{"model":"x"}`}; !slices.Equal(r.Args, want) || r.Guard != "" {
			t.Fatalf("resumed with Remote Control on: %q, guard %q; want %q", r.Args, r.Guard, want)
		}
	})
	t.Run("a settings file edited since", func(t *testing.T) {
		p, log := heldChangeRig(t, nil)
		file := filepath.Join(p.root, "s.json")
		if err := os.WriteFile(file, []byte(`{"model":"y"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		id := p.start(map[string]any{"account": 1, "cwd": p.root, "args": []string{"--settings", "./s.json"}})["id"].(string)
		if doc := heldGuard(t, p, heldRequest(t, log)); doc == nil || doc["model"] != "y" {
			t.Fatalf("the first launch's guard: %v", doc)
		}
		heldChangeStop(t, p, id)
		if err := os.WriteFile(file, []byte(`{"model":"edited"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
			t.Fatalf("%d %v", status, doc)
		}
		r := heldRequest(t, log)
		if doc := heldGuard(t, p, r); doc == nil || doc["model"] != "edited" || slices.Contains(r.Args, "./s.json") {
			t.Fatalf("resumed: %q with %s, want the guard folding the edited file", r.Args, r.Guard)
		}
	})
}

// env is taken only over the control socket, and an empty one is refused,
// as for a new terminal; what is taken is what the holder starts from.
func TestEnvIsTakenOnlyOverTheSocket(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	env := []string{"PATH=/usr/bin:/bin", "FAKE_ENV_MARK=resumed"}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true, "env": env}); status != http.StatusForbidden || doc["error"] != envLocal {
		t.Fatalf("env from a token: %d %v, want 403 %q", status, doc, envLocal)
	}
	local := p.door(&localControl)
	if status, doc := heldChangePatch(local.harness, id, map[string]any{"resume": true, "env": []string{}}); status != http.StatusBadRequest || doc["error"] != envEmpty {
		t.Fatalf("an empty env: %d %v, want 400 %q", status, doc, envEmpty)
	}
	if status, doc := heldChangePatch(local.harness, id, map[string]any{"resume": true, "env": env}); status != http.StatusOK {
		t.Fatalf("env over the socket: %d %v", status, doc)
	}
	if r := heldRequest(t, log); !slices.Equal(r.Env, env) {
		t.Fatalf("the holder was handed env %q, want %q", r.Env, env)
	}
}

// Two resumes of one session at once start one holder: one is answered with
// the session, and the other is told one is under way.
func TestTwoResumesStartOneHolder(t *testing.T) {
	var started atomic.Int32
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=3s"}, func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			started.Add(1)
			return hold()
		}
	})
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	var wg sync.WaitGroup
	answers := make([]map[string]any, 2)
	for i := range answers {
		wg.Go(func() { answers[i] = <-heldChangeLater(p.harness, id, map[string]any{"resume": true}) })
	}
	wg.Wait()
	codes := []any{answers[0]["status"], answers[1]["status"]}
	ok := slices.Index(codes, any(http.StatusOK))
	if ok < 0 || answers[1-ok]["status"] != http.StatusConflict || answers[1-ok]["reason"] != "moving" {
		t.Fatalf("two resumes at once answered %v and %v, want one 200 and one 409 moving", answers[0], answers[1])
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("%d holders were started, want one", n)
	}
}

// A recorded session resumed goes on in the same recording: what it printed
// before and after, once each, in order, with no place it skips to.
func TestAResumeKeepsTheRecordingWhole(t *testing.T) {
	p, _ := heldChangeRig(t, nil, func(o *Options) { o.Terminal.Record = true })
	id := p.start(nil)["id"].(string)
	heldChangeType(p, id, "first").typeIn("exit 0\r")
	heldChangeWaitStopped(t, p, id)
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	heldChangeType(p, id, "second")
	out := filepath.Join(p.terminals(), id+".out")
	want := "got:first\r\ngot:second\r\n"
	var got []byte
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got, _ = os.ReadFile(out); string(got) == want {
			break
		}
	}
	if string(got) != want {
		t.Fatalf("the recording holds %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(p.terminals(), id+".gaps")); !os.IsNotExist(err) {
		t.Fatalf("the recording says it skips somewhere: %v", err)
	}
}

// A daemon that did not see a session end, with nothing recorded, starts it
// again from where its record says its output got to.
func TestAResumeAfterARestartGoesOnFromTheEnd(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	id := p.start(nil)["id"].(string)
	heldChangeType(p, id, "first")
	end := heldChangeStop(t, p, id).Meta.End
	if end != int64(len("got:first\r\n")) {
		t.Fatalf("the record's end is %d", end)
	}
	q := p.restart()
	status, doc := heldChangePatch(q.harness, id, map[string]any{"resume": true})
	if status != http.StatusOK {
		t.Fatalf("resume after a restart: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Offset != end || doc["offset"] != float64(end) {
		t.Fatalf("the new holder goes on from %d, described at %v; want %d", r.Offset, doc["offset"], end)
	}
}

// A session resumed while its last life is still listed as ended replaces
// it once: the old life's leaving the listing later never unlists the new.
func TestAnEndedSessionInMemoryIsReplacedOnce(t *testing.T) {
	p, _ := heldChangeRig(t, nil, func(o *Options) { o.keepEnded = 100 * time.Millisecond })
	id := p.start(nil)["id"].(string)
	old := p.api.findTerminal(id)
	heldChangeStop(t, p, id)
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	p.api.dropTerminalIf(old)
	time.Sleep(300 * time.Millisecond)
	if ts := p.api.findTerminal(id); ts == nil || ts == old || ts.over() {
		t.Fatal("the resumed session is not listed live")
	}
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("listed %d times", n)
	}
}

// A sweep while a resume is on its way leaves the session's directory alone,
// even when its record is long past keep_stopped: the new holder takes it.
func TestASweepLeavesAResumingSessionAlone(t *testing.T) {
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s"}, func(o *Options) { o.Terminal.KeepStopped = time.Minute })
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv, Exit: code(0), Ended: time.Now().Add(-3 * time.Hour)})
	mark := filepath.Join(holdwire.Dir(p.terminals(), id), "mark")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	p.api.sweepRecords()
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("the sweep took the resuming session's directory: %v", err)
	}
	if doc := <-answer; doc["status"] != http.StatusOK {
		t.Fatalf("the resume answered %v", doc)
	}
}

// A conversation whose folder is gone is not resumed, and its record is left
// as it was.
func TestAResumeIntoAFolderThatIsGoneIsRefused(t *testing.T) {
	p, log := heldChangeRig(t, nil)
	gone := filepath.Join(p.root, "wt")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "wt", Conversation: heldChangeConv, ConversationCwd: gone})
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id)))
	status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
	want := fmt.Sprintf("the folder session wt's conversation was in, %s, is gone; rota run 1 --resume %s resumes it from another", gone, heldChangeConv)
	if status != http.StatusBadRequest || doc["error"] != want {
		t.Fatalf("%d %v, want 400 %q", status, doc, want)
	}
	if after, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id))); !bytes.Equal(before, after) {
		t.Fatal("the refused resume changed the record")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a refused resume started a holder")
	}
}

// A resume whose holder cannot start says so, and leaves the session stopped
// and resumable, as it was.
func TestAResumeThatCannotStartLeavesTheRecord(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_FAIL_IF=" + flag})
	id := p.start(nil)["id"].(string)
	heldChangeStop(t, p, id)
	before, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id)))
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusInternalServerError {
		t.Fatalf("a holder that fails: %d %v, want 500", status, doc)
	}
	wants(t, "after a failed resume", p.list()[id], map[string]any{"state": "ended", "resumable": true})
	if after, _ := os.ReadFile(holdwire.MetaPath(holdwire.Dir(p.terminals(), id))); !bytes.Equal(before, after) {
		t.Fatal("a failed resume changed the record")
	}
	// It can be resumed once the holder can start.
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resumed again: %d %v", status, doc)
	}
}

/* ----------------------------------------------------------- forgetting --- */

// Forgetting a stopped session takes its record away and nothing else: its
// folder and its recording stay. A session that runs is not forgotten.
func TestForgetTakesTheRecordAway(t *testing.T) {
	p, _ := heldChangeRig(t, nil, func(o *Options) { o.Terminal.Record = true })
	folder := filepath.Join(p.root, "proj")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	id := p.start(map[string]any{"account": 1, "cwd": folder})["id"].(string)
	heldChangeType(p, id, "first")
	heldChangeStop(t, p, id)
	status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true})
	if status != http.StatusOK || doc["ok"] != true || len(doc) != 1 {
		t.Fatalf("forget: %d %v, want 200 {\"ok\":true}", status, doc)
	}
	if resp, raw := p.do("GET", "/v1/terminals/"+id, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a forgotten session is still described: %d %s", resp.StatusCode, raw)
	}
	if _, err := os.Stat(holdwire.Dir(p.terminals(), id)); !os.IsNotExist(err) {
		t.Fatalf("its directory is still there: %v", err)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Fatalf("its folder went: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(p.terminals(), id+".out")); err != nil || string(raw) != "got:first\r\n" {
		t.Fatalf("its recording: %q %v", raw, err)
	}
	live := p.start(map[string]any{"account": 1, "label": "busy"})["id"].(string)
	if status, doc := heldChangePatch(p.harness, live, map[string]any{"forget": true}); status != 409 || doc["reason"] != "running" {
		t.Fatalf("forgetting a live session: %d %v, want 409 running", status, doc)
	}
	if status, doc := heldChangePatch(p.harness, "00000000000000ff", map[string]any{"forget": true}); status != 404 {
		t.Fatalf("forgetting an unknown id: %d %v, want 404", status, doc)
	}
}

// A forget while a resume of the same session is on its way is refused, and
// the resume goes on.
func TestForgetDuringAResumeIsRefused(t *testing.T) {
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s"})
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true}); status != 409 || doc["reason"] != "moving" {
		t.Fatalf("a forget during a resume: %d %v, want 409 moving", status, doc)
	}
	if doc := <-answer; doc["status"] != http.StatusOK {
		t.Fatalf("the resume answered %v", doc)
	}
}

// A stop while a resume is on its way wins: the holder started for it is
// hung up as soon as it is ready, the resume is answered that it was
// stopped, and the session reads stopped and resumable, ended by its own
// holder. Its output ends exactly where the last life's did, and its
// conversation's transcript is as it was.
func TestACancelledResumeHangsItsHolderUp(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s", "FAKE_HOLDER_PIDFILE=" + pidfile})
	terminalsResumeOwn(p.harness)
	transcript := terminalsResumeWrite(t, p.harness, 1, heldChangeConv)
	before, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	const end = 37
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv, End: end})
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	pid := 0
	for deadline := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		raw, _ := os.ReadFile(pidfile)
		pid, _ = strconv.Atoi(string(raw))
	}
	if pid == 0 {
		t.Fatal("no holder was started for the resume")
	}
	if !p.api.cancelPending(id, "alice") {
		t.Fatal("the resume on its way was not cancelled")
	}
	doc := <-answer
	if want := "a stop by alice ended the resume; the session is stopped"; doc["status"] != http.StatusConflict || doc["reason"] != "moving" || doc["error"] != want {
		t.Fatalf("the cancelled resume answered %v, want 409 moving %q", doc, want)
	}
	if !gone(pid) {
		t.Fatalf("the hung-up holder %d is still running", pid)
	}
	rec := heldChangeWaitStopped(t, p, id)
	if rec.Meta.HolderPID != pid || rec.State != holdwire.StateEnded || rec.ExitCode() != 129 || !rec.Resumable() {
		t.Fatalf("after the cancel the record reads %s, exit %d, holder %d, resumable %v; want ended by holder %d's hang-up, resumable",
			rec.State, rec.ExitCode(), rec.Meta.HolderPID, rec.Resumable(), pid)
	}
	if rec.Meta.End != end {
		t.Fatalf("after the cancel the record ends at %d, want the last life's %d", rec.Meta.End, end)
	}
	if after, err := os.ReadFile(transcript); err != nil || string(after) != string(before) {
		t.Fatalf("the conversation's transcript changed: %q %v, was %q", after, err, before)
	}
	if p.api.cancelPending(id, "alice") {
		t.Fatal("a session no longer on its way was cancelled")
	}
	if p.api.findTerminal(id) != nil {
		t.Fatal("the cancelled session is listed as this server's")
	}
	// Nothing of the cancel is left over: the next resume starts.
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("a resume after a cancelled one: %d %v", status, doc)
	}
}

// A resumed session says it started again, and why.
func TestAResumeIsSaidAsResumed(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, e := range sessOf(p.api, events.SessionStarted, id) {
			if e.Reason == whyResumed && strings.HasPrefix(e.Text, "was resumed on ") {
				return
			}
		}
	}
	t.Fatalf("no session.started with reason resumed: %+v", sessOf(p.api, events.SessionStarted, id))
}

/* ------------------------------------------------- one at a time, round 1 --- */

// Two stopped sessions on one conversation resumed at the same moment start
// one CLI between them, never two: each claims the conversation as it
// claims its session, in one step.
func TestTwoSessionsOnOneConversationStartOne(t *testing.T) {
	p := withHeld(t, nil)
	for i := range 100 {
		conv := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
		ids := []string{
			heldChangeRecord(t, p, holdwire.Meta{Name: "a", Conversation: conv}),
			heldChangeRecord(t, p, holdwire.Meta{Name: "b", Conversation: conv}),
		}
		start := make(chan struct{})
		answers := make([]map[string]any, 2)
		var wg sync.WaitGroup
		for j, id := range ids {
			wg.Go(func() {
				<-start
				answers[j] = <-heldChangeLater(p.harness, id, map[string]any{"resume": true})
			})
		}
		close(start)
		wg.Wait()
		won := 0
		for j, doc := range answers {
			switch {
			case doc["status"] == http.StatusOK:
				won++
				heldChangeStop(t, p, ids[j])
			case doc["status"] != http.StatusConflict || doc["reason"] != "conversation":
				t.Fatalf("try %d: a resume answered %v, want 200 or 409 conversation", i, doc)
			}
		}
		if won != 1 {
			t.Fatalf("try %d: %d of two resumes on one conversation started (%v, %v), want exactly one", i, won, answers[0], answers[1])
		}
	}
}

// A resume on its way holds its conversation: another session on it is not
// resumed meanwhile.
func TestAPendingResumeHoldsItsConversation(t *testing.T) {
	p := withHeld(t, []string{"FAKE_HOLDER_SLOW=1s"})
	a := heldChangeRecord(t, p, holdwire.Meta{Name: "a", Conversation: heldChangeConv})
	b := heldChangeRecord(t, p, holdwire.Meta{Name: "b", Conversation: heldChangeConv})
	answer := heldChangeLater(p.harness, a, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, a)
	status, doc := heldChangePatch(p.harness, b, map[string]any{"resume": true})
	if want := "session a is on conversation 0b5c7f1e; attach to it, or m moves it"; status != 409 || doc["reason"] != "conversation" || doc["error"] != want {
		t.Fatalf("b while a is on its way: %d %v, want 409 %q", status, doc, want)
	}
	if doc := <-answer; doc["status"] != http.StatusOK {
		t.Fatalf("a answered %v", doc)
	}
}

// A session on its way back stays listed, as resuming, under its id: the
// listing and GET name it, a send is told it is being resumed, and a forget
// is not taken while the resume is under way. (A stop cancels the resume:
// terminals_resume_test.go.)
func TestAResumingSessionStaysListed(t *testing.T) {
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s"})
	id := p.start(map[string]any{"account": 1, "label": "back"})["id"].(string)
	heldChangeStop(t, p, id)
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	wants(t, "GET while it resumes", p.describe(id), map[string]any{"state": "resuming", "resumable": false})
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("listed %d times while it resumes", n)
	}
	if resp, raw := p.do("POST", "/v1/terminals/"+id+"/messages", map[string]any{"text": "hi"}); resp.StatusCode != http.StatusConflict ||
		heldChangeReason(string(raw)) != "moving" || errorOf(string(raw)) != "terminal back is being resumed" {
		t.Fatalf("a send while it resumes: %d %s", resp.StatusCode, raw)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true}); status != 409 || doc["reason"] != "moving" ||
		doc["error"] != "session back is being resumed or moved already; wait for that to finish" {
		t.Fatalf("forget while it resumes: %d %v", status, doc)
	}
	if doc := <-answer; doc["status"] != http.StatusOK || doc["state"] != "live" {
		t.Fatalf("the resume answered %v", doc)
	}
}

// A resume that does not start leaves the session exactly as it was,
// listed as it was and with the output it had got to, so the next resume
// goes on from there: an interrupted session's record knows only where its
// last life began.
func TestAFailedResumeKeepsWhereTheSessionGotTo(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	p, log := heldChangeRig(t, []string{"FAKE_HOLDER_FAIL_IF=" + flag})
	cut := p.start(nil)
	id := cut["id"].(string)
	heldChangeType(p, id, "first")
	if err := syscall.Kill(int(cut["pid"].(float64)), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	p.waitFor(id, 10*time.Second, func(d map[string]any) bool { return d["state"] == "interrupted" })
	if rec := heldChangeWaitStopped(t, p, id); rec.Meta.End != 0 {
		t.Fatalf("the interrupted record says end %d, so this proves nothing", rec.Meta.End)
	}
	const end = 11.0 // got:first\r\n
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusInternalServerError {
		t.Fatalf("a holder that fails: %d %v", status, doc)
	}
	wants(t, "after the failed resume", p.describe(id), map[string]any{"state": "interrupted", "resumable": true, "offset": end})
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true}); status != http.StatusOK || doc["offset"] != end {
		t.Fatalf("resumed after the failure: %d %v, want offset %v", status, doc, end)
	}
	if r := heldRequest(t, log); r.Offset != int64(end) {
		t.Fatalf("the holder goes on from %d, want %v", r.Offset, end)
	}
}

// With nothing in memory and a record that knows only where its last life
// began, a resume goes on from where the recording got to.
func TestAResumeGoesOnFromTheRecording(t *testing.T) {
	p, log := heldChangeRig(t, nil, func(o *Options) { o.Terminal.Record = true })
	cut := p.start(nil)
	id := cut["id"].(string)
	heldChangeType(p, id, "first")
	if err := syscall.Kill(int(cut["pid"].(float64)), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	p.waitFor(id, 10*time.Second, func(d map[string]any) bool { return d["state"] == "interrupted" })
	q := p.restart()
	if status, doc := heldChangePatch(q.harness, id, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, doc)
	}
	if r := heldRequest(t, log); r.Offset != int64(len("got:first\r\n")) {
		t.Fatalf("the holder goes on from %d, want where the recording got to", r.Offset)
	}
}

// A session started with --cloud is not resumable, as this server describes
// it, whether it started it or took it up from a daemon before.
func TestACloudSessionInMemoryIsNotResumable(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	started := p.start(map[string]any{"account": 1, "args": []string{"--cloud"}})["id"].(string)
	adopted := p.start(map[string]any{"account": 3, "args": []string{"--cloud"}})["id"].(string)
	heldChangeStop(t, p, started)
	wants(t, "a cloud session this server started", p.waitEnded(started), map[string]any{"resumable": false})
	q := p.restart()
	q.waitFor(adopted, 5*time.Second, func(d map[string]any) bool { return d["state"] == "live" })
	if q.api.findTerminal(adopted) == nil {
		t.Fatal("the restarted server did not take the session up")
	}
	heldChangeStop(t, q, adopted)
	wants(t, "a cloud session taken up", q.waitEnded(adopted), map[string]any{"resumable": false})
}

// A running session this daemon is not linked to is neither resumed nor
// forgotten.
func TestAnUnlinkedRunningSessionIsLeftAlone(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	id, _ := holdOutside(t, p.dir)
	for _, body := range []map[string]any{{"resume": true}, {"forget": true}} {
		if status, doc := heldChangePatch(p.harness, id, body); status != 409 || doc["reason"] != "running" {
			t.Errorf("%v on an unlinked running session: %d %v, want 409 running", body, status, doc)
		}
	}
}

// A stop that comes before the holder is started starts none; one that
// comes in the moment before the new life is listed stops it as listed. Each
// answers that the stop ended the resume, and the session reads stopped and
// resumable.
func TestAStopBeforeTheHolderOrTheListingWins(t *testing.T) {
	var started atomic.Int32
	p, _ := heldChangeRig(t, nil, func(o *Options) {
		hold := o.HoldCommand
		o.HoldCommand = func() *exec.Cmd {
			started.Add(1)
			return hold()
		}
	})
	before := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv})
	if err := p.api.heldChangeClaim(before, "", true); err != nil {
		t.Fatal(err)
	}
	if !p.api.cancelPending(before, "alice") {
		t.Fatal("not cancelled")
	}
	list, err := p.api.reserveTerminal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.api.startHeldAs(sessAs(), termKindAccount, &termRequest{Account: 1}, p.root, list, &heldAs{id: before, conversation: heldChangeConv})
	list(nil)
	p.api.heldChangeDone(before)
	if want := "a stop by alice ended the resume; the session is stopped"; err == nil || err.Error() != want || started.Load() != 0 {
		t.Fatalf("a stop before the holder: %v, %d holders started; want %q and none", err, started.Load(), want)
	}

	listing := heldChangeRecord(t, p, holdwire.Meta{Conversation: heldChangeConv2})
	was := heldChangeListing
	heldChangeListing = func(id string) { p.api.cancelPending(id, "bob") }
	t.Cleanup(func() { heldChangeListing = was })
	status, doc := heldChangePatch(p.harness, listing, map[string]any{"resume": true})
	if want := "a stop by bob ended the resume; the session is stopped"; status != 409 || doc["reason"] != "moving" || doc["error"] != want {
		t.Fatalf("a stop before the listing: %d %v, want 409 %q", status, doc, want)
	}
	heldChangeListing = was
	rec := heldChangeWaitStopped(t, p, listing)
	if rec.ExitCode() != 129 || !rec.Resumable() || started.Load() != 1 {
		t.Fatalf("after a stop before the listing: exit %d, resumable %v, %d holders; want stopped, resumable, one",
			rec.ExitCode(), rec.Resumable(), started.Load())
	}
	p.waitEnded(listing)
	if said := sessOf(p.api, events.SessionStarted, listing); len(said) > 0 {
		t.Fatalf("a resume a stop ended was said to have started: %+v", said)
	}
	if status, doc := heldChangePatch(p.harness, listing, map[string]any{"resume": true}); status != http.StatusOK {
		t.Fatalf("a resume after the stop: %d %v", status, doc)
	}
}

// A session being forgotten is not resumed meanwhile, and is said to be
// being forgotten; a forget's mark is not a resume a stop can cancel.
func TestASessionBeingForgottenIsNotResumed(t *testing.T) {
	p, _ := heldChangeRig(t, nil)
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "gone", Conversation: heldChangeConv})
	if err := p.api.heldChangeClaim(id, "", false); err != nil {
		t.Fatal(err)
	}
	status, doc := heldChangePatch(p.harness, id, map[string]any{"resume": true})
	cancelled := p.api.cancelPending(id, "alice")
	p.api.heldChangeDone(id)
	if status != 409 || doc["reason"] != "moving" || doc["error"] != "session gone is being forgotten" {
		t.Fatalf("a resume during a forget: %d %v", status, doc)
	}
	if cancelled {
		t.Fatal("a forget's mark was taken for a resume on its way")
	}
}

/* ------------------------------------------------------------ round 2 --- */

// A session known only from its record, as every session is after a
// restart or once keepEnded has passed, stays listed while it resumes, as
// resuming, from the record it was claimed with; a send is told it is being
// resumed. A resume of it that fails leaves it listed as it was.
func TestARecordOnlySessionStaysListedWhileItResumes(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=1s", "FAKE_HOLDER_FAIL_IF=" + flag})
	id := heldChangeRecord(t, p, holdwire.Meta{Name: "old", Conversation: heldChangeConv})
	if p.api.findTerminal(id) != nil {
		t.Fatal("the session is in memory, so this proves nothing")
	}
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	wants(t, "GET while it resumes", p.describe(id), map[string]any{"state": "resuming", "resumable": false, "ended": true, "name": "old"})
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("listed %d times while it resumes", n)
	}
	if resp, raw := p.do("POST", "/v1/terminals/"+id+"/messages", map[string]any{"text": "hi"}); resp.StatusCode != http.StatusConflict ||
		heldChangeReason(string(raw)) != "moving" || errorOf(string(raw)) != "terminal old is being resumed" {
		t.Fatalf("a send while it resumes: %d %s", resp.StatusCode, raw)
	}
	if doc := <-answer; doc["status"] != http.StatusOK || doc["state"] != "live" {
		t.Fatalf("the resume answered %v", doc)
	}
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("listed %d times once resumed", n)
	}

	failing := heldChangeRecord(t, p, holdwire.Meta{Name: "fails", Conversation: heldChangeConv2})
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if status, doc := heldChangePatch(p.harness, failing, map[string]any{"resume": true}); status != http.StatusInternalServerError {
		t.Fatalf("a holder that fails: %d %v", status, doc)
	}
	if n := heldChangeListed(p, failing); n != 1 {
		t.Fatalf("listed %d times after a failed resume", n)
	}
	wants(t, "after a failed resume", p.describe(failing), map[string]any{"state": "ended", "resumable": true})
}

// A session ended a moment ago stays listed while it resumes even when its
// listing's time runs out meanwhile; a resume of it that fails leaves it
// listed as it was, for keepEnded from then, after which it is described
// from its record.
func TestKeepEndedWaitsForAResume(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	p, _ := heldChangeRig(t, []string{"FAKE_HOLDER_SLOW=2500ms", "FAKE_HOLDER_FAIL_IF=" + flag}, func(o *Options) { o.keepEnded = time.Second })
	id := p.start(nil)["id"].(string)
	old := p.api.findTerminal(id)
	heldChangeStop(t, p, id)
	ended := time.Now()
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	answer := heldChangeLater(p.harness, id, map[string]any{"resume": true})
	heldChangeOnItsWay(t, p, id)
	if p.api.findTerminal(id) != old {
		t.Fatal("the ended session left memory before its resume was claimed, so this proves nothing")
	}
	// Its listing's time runs out while the resume is on its way.
	time.Sleep(time.Until(ended.Add(1500 * time.Millisecond)))
	if p.api.findTerminal(id) != old {
		t.Fatal("the ended session left memory while its resume was on its way")
	}
	wants(t, "while it resumes", p.describe(id), map[string]any{"state": "resuming"})
	if doc := <-answer; doc["status"] != http.StatusInternalServerError {
		t.Fatalf("the failing resume answered %v", doc)
	}
	if p.api.findTerminal(id) != old {
		t.Fatal("the session is not in memory as it was after the failed resume")
	}
	wants(t, "after the failed resume", p.describe(id), map[string]any{"state": "ended", "resumable": true})
	for deadline := time.Now().Add(5 * time.Second); p.api.findTerminal(id) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the session stays in memory for good after a failed resume")
		}
	}
	if n := heldChangeListed(p, id); n != 1 {
		t.Fatalf("listed %d times from its record", n)
	}
}

// A forget lets go of the session last, once its directory is gone: one
// refused because the session's lock is held elsewhere, and one whose
// directory cannot be removed, leave the session listed as it was.
func TestAForgetThatFailsUnlistsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a directory whatever its mode")
	}
	p, _ := heldChangeRig(t, nil)
	id := p.start(nil)["id"].(string)
	heldChangeStop(t, p, id)
	dir := holdwire.Dir(p.terminals(), id)
	release, err := holdwire.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true})
	release()
	if status != 409 || doc["reason"] != "running" {
		t.Fatalf("forget with the lock held elsewhere: %d %v, want 409 running", status, doc)
	}
	if p.api.findTerminal(id) == nil || heldChangeListed(p, id) != 1 {
		t.Fatal("a refused forget unlisted the session")
	}
	stuck := filepath.Join(dir, "stuck")
	if err := os.MkdirAll(filepath.Join(stuck, "in"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	if status, doc := heldChangePatch(p.harness, id, map[string]any{"forget": true}); status != http.StatusInternalServerError {
		t.Fatalf("forget of a directory that cannot be removed: %d %v, want 500", status, doc)
	}
	if p.api.findTerminal(id) == nil {
		t.Fatal("a forget that failed unlisted the session")
	}
}

// A change of a new session still on its way, not listed yet, is told it
// is starting: it is neither resumed nor moved.
func TestAChangeOfANewSessionOnItsWaySaysItIsStarting(t *testing.T) {
	p := withHeld(t, []string{"FAKE_HOLDER_SLOW=1s"})
	posted := make(chan int, 1)
	go func() {
		resp, _ := p.do("POST", "/v1/terminals", map[string]any{"account": 1, "label": "new"})
		posted <- resp.StatusCode
	}()
	id := ""
	for deadline := time.Now().Add(10 * time.Second); id == ""; time.Sleep(time.Millisecond) {
		p.api.termsMu.Lock()
		for k, started := range p.api.pending {
			if started && p.api.terms[k] == nil {
				id = k
			}
		}
		p.api.termsMu.Unlock()
		if id == "" && time.Now().After(deadline) {
			t.Fatal("the new session was never on its way")
		}
	}
	for _, body := range []map[string]any{{"resume": true}, {"forget": true}, {"account": 3, "confirm": true}} {
		status, doc := heldChangePatch(p.harness, id, body)
		said, _ := doc["error"].(string)
		if status != http.StatusConflict || doc["reason"] != "moving" ||
			(said != "session new is starting; wait for that to finish" && said != "session "+id+" is starting; wait for that to finish") {
			t.Errorf("PATCH %v of a new session on its way: %d %v", body, status, doc)
		}
	}
	if got := <-posted; got != http.StatusCreated {
		t.Fatalf("the new session answered %d", got)
	}
}
