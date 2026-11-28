//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/fakecli"
	"github.com/professor93/rota/internal/holdwire"
)

// A holder that takes a session up where it left off: it knows the
// conversation it was asked for from the start, goes on from the offset the
// session's output had reached, and records where that output ended.

func TestTheRequestedConversationIsRecordedFromTheStart(t *testing.T) {
	_, terminals := holdStore(t)
	bin := holdFake(t, "claude", fakecli.Spec{})
	req := holdRequest(t)
	req.Args = []string{"--model", "opus"}
	req.Conversation, req.ConversationCwd = "c1", t.TempDir()
	h := startHolderProc(t, terminals, bin, req)
	if !h.ready.OK {
		t.Fatalf("the holder did not start: %+v", h.ready)
	}
	// The fake has written no registry yet: what the record says is the
	// request's.
	if m := h.meta(); m.Conversation != "c1" || m.ConversationCwd != req.ConversationCwd {
		t.Fatalf("meta.json starts on %q in %q, want c1 in %s", m.Conversation, m.ConversationCwd, req.ConversationCwd)
	}

	l := h.link()
	l.wait("ready")
	m := h.meta()
	want := "fake-" + strconv.Itoa(m.ChildPID)
	if got := l.line("registry idle"); got != "registry idle" {
		t.Fatalf("the fake could not write its registry: %q", got)
	}
	within(t, "meta.json names the registry's conversation", 5*time.Second, func() bool { return h.meta().Conversation == want })
	cwd, _ := filepath.EvalSymlinks(req.Cwd)
	if got := h.meta(); got.ConversationCwd != req.Cwd && got.ConversationCwd != cwd {
		t.Fatalf("the registry's folder replaces the request's: %+v", got)
	}
}

func TestTheEndIsRecordedWithTheExit(t *testing.T) {
	_, terminals := holdStore(t)
	bin := t.TempDir()
	// Ten bytes at the terminal: eight, and the line's end, which the
	// terminal makes CR LF.
	fakecli.Install(t, bin, "claude", fakecli.Spec{KeepStdin: true, Stdout: []string{"{{sleep:300ms}}", "12345678"}})
	req := holdRequest(t)
	req.Offset = 50
	h := startHolderProc(t, terminals, bin, req)
	if !h.ready.OK {
		t.Fatalf("the holder did not start: %+v", h.ready)
	}
	if code := h.code(); code != 0 {
		t.Fatalf("the holder exited %d", code)
	}
	m := h.meta()
	if m.Exit == nil || *m.Exit != 0 || m.Ended.IsZero() || m.End != 60 {
		t.Fatalf("meta.json ends with exit %v at %d (ended %v), want exit 0 at 60", m.Exit, m.End, m.Ended)
	}
}

// A session taken up again records from the start that its output reaches
// at least where it goes on from, so a holder killed before its CLI ends
// never has the next life start further back. A new session's record says
// nothing of an end until it has one.
func TestAResumedRecordKnowsWhereItsOutputBegins(t *testing.T) {
	_, terminals := holdStore(t)
	bin := holdFake(t, "claude", fakecli.Spec{})
	req := holdRequest(t)
	req.Offset = 50
	h := startHolderProc(t, terminals, bin, req)
	if !h.ready.OK {
		t.Fatalf("the holder did not start: %+v", h.ready)
	}
	if m := h.meta(); m.End != 50 || m.Exit != nil {
		t.Fatalf("a resumed record starts at end %d, exit %v; want 50 and none", m.End, m.Exit)
	}
	if err := h.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	h.code()
	if m := h.meta(); m.End != 50 || m.Exit != nil {
		t.Fatalf("a killed holder's record says end %d, exit %v; want 50 and none", m.End, m.Exit)
	}

	fresh := startHolderProc(t, terminals, bin, holdRequest(t))
	if !fresh.ready.OK {
		t.Fatalf("the holder did not start: %+v", fresh.ready)
	}
	if raw, err := os.ReadFile(holdwire.MetaPath(fresh.dir)); err != nil || strings.Contains(string(raw), `"end"`) {
		t.Fatalf("a new session's record says an end before it has one: %s %v", raw, err)
	}
}

// A consumer check of sec-rc round 3c, kept here so that phase 4 notices if
// it ever goes: a session on a claude account whose Remote Control is off
// runs behind the guard, launched as the daemon launches it, and its record
// keeps the arguments from before the guard, which every later launch
// decides afresh.
func TestTheRecordKeepsTheArgumentsBeforeTheGuard(t *testing.T) {
	_, terminals := holdStore(t)
	bin := holdFake(t, "claude", fakecli.Spec{})
	req := holdRequest(t)
	asked := []string{"--settings", `{"model":"x"}`}
	guarded, doc, err := holdwire.GuardRemoteControl(asked, req.Cwd, holdwire.GuardFile(holdwire.Dir(terminals, req.ID)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "disableRemoteControl") || slices.Equal(guarded, asked) {
		t.Fatalf("the daemon's guard is %q over %q", doc, guarded)
	}
	req.Args, req.Keep, req.Guard = guarded, asked, string(doc)
	h := startHolderProc(t, terminals, bin, req)
	if !h.ready.OK {
		t.Fatalf("the holder did not start: %+v", h.ready)
	}
	m := h.meta()
	if !slices.Equal(m.Args, asked) || strings.Contains(strings.Join(m.Args, " "), "disableRemoteControl") {
		t.Fatalf("the record keeps %q, want %q", m.Args, asked)
	}
}

func TestANegativeOffsetIsRefused(t *testing.T) {
	_, terminals := holdStore(t)
	bin := holdFake(t, "claude", fakecli.Spec{})
	req := holdRequest(t)
	req.Offset = -1
	h := startHolderProc(t, terminals, bin, req)
	if h.ready.OK || !strings.Contains(h.ready.Error, "the request's offset is negative") {
		t.Fatalf("the holder answered %+v", h.ready)
	}
	if code := h.code(); code != 1 {
		t.Fatalf("the holder exited %d", code)
	}
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Fatalf("a refused holder left its directory: %v", err)
	}
}
