package sessions

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A transcript whose own CLI wrote to it after it was read is not extended,
// and nothing is brought beside it either, not even from a copy that holds a
// start of it.
func TestAnExtensionLeftAloneBringsNothingBesideIt(t *testing.T) {
	s, dir := seedStore(t, handoffClaudes(3))
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000590e"
	a, b, c := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id), handoffClaude(dir, 3, id)
	first, more, cli := `{"type":"user","message":{"content":"one"}}`, `{"type":"user","message":{"content":"on B"}}`, `{"type":"user","message":{"content":"A's CLI"}}`
	writeLines(t, a, first)
	writeLines(t, b, first, more)
	writeLines(t, c, first)
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt"), "on B")
	writeLines(t, filepath.Join(handoffSideOf(dir, 3, id), "tool-results", "toolu_02.txt"), "on C")
	now := time.Now()
	handoffAt(t, c, now.Add(-2*time.Hour))
	handoffAt(t, a, now.Add(-time.Hour))
	handoffAt(t, b, now.Add(-time.Minute))
	open := handoffAppendOpen
	handoffAppendOpen = func(path string) (*os.File, error) {
		handoffAdd(t, path, cli)
		return open(path)
	}
	t.Cleanup(func() { handoffAppendOpen = open })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if got := handoffRead(t, a); got != first+"\n"+cli+"\n" {
		t.Fatalf("A's transcript must be left as its CLI left it:\n%s", got)
	}
	if _, err := os.Lstat(handoffSideOf(dir, 1, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be brought beside a transcript left alone: %v", err)
	}
	handoffNoWarning(t, warned)
}

// A copy the conversation forked into brings nothing beside the target's
// transcript, newer or older.
func TestAForkBringsNothingBesideTheTranscript(t *testing.T) {
	for _, name := range []string{"newer", "older"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-000000005a0e"
			a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
			base := `{"type":"user","message":{"content":"base"}}`
			writeLines(t, a, base, `{"type":"user","message":{"content":"on A"}}`)
			writeLines(t, b, base, `{"type":"user","message":{"content":"on B instead, at more length"}}`)
			writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt"), "on B")
			now := time.Now()
			handoffAt(t, a, now.Add(-time.Hour))
			handoffAt(t, b, now)
			if name == "older" {
				handoffAt(t, b, now.Add(-2*time.Hour))
			}
			before, body := handoffStat(t, a), handoffRead(t, a)

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			handoffUntouched(t, a, before, body)
			if _, err := os.Lstat(handoffSideOf(dir, 1, id)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a fork's files must not be brought: %v", err)
			}
			if name == "newer" {
				handoffForkSaid(t, warned, id, s.Find(1), s.Find(2))
			} else {
				handoffNoWarning(t, warned)
			}
		})
	}
}

// Of a copy that extends the target's and a newer one that forked, only the
// one that extends it brings its files.
func TestOnlyTheCopyThatExtendsBringsItsFiles(t *testing.T) {
	s, dir := seedStore(t, handoffClaudes(3))
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-000000005b0e"
	a, b, c := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id), handoffClaude(dir, 3, id)
	base := `{"type":"user","message":{"content":"base"}}`
	writeLines(t, a, base)
	writeLines(t, b, base, `{"type":"user","message":{"content":"then on B"}}`)
	writeLines(t, c, `{"type":"user","message":{"content":"something else on C"}}`)
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "b.txt"), "B's")
	writeLines(t, filepath.Join(handoffSideOf(dir, 3, id), "tool-results", "c.txt"), "C's")
	now := time.Now()
	handoffAt(t, a, now.Add(-2*time.Hour))
	handoffAt(t, b, now.Add(-time.Hour))
	handoffAt(t, c, now)

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if got := handoffRead(t, a); got != handoffRead(t, b) {
		t.Fatalf("A must take B's copy:\n%s", got)
	}
	handoffSameTree(t, handoffSideOf(dir, 1, id), "tool-results/", "tool-results/b.txt")
	handoffForkSaid(t, warned, id, s.Find(1), s.Find(3))
}

// A transcript already newest on the target has what is missing beside it
// filled from a copy that holds the same conversation or a start of it, as
// one moved before rota brought these files: nothing the target has is
// written over, and its transcript is left as it is.
func TestANewestTranscriptHasWhatIsMissingBesideItFilled(t *testing.T) {
	for _, name := range []string{"the same", "the same, written later", "a start of it"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-000000005c0e"
			a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
			first, more := `{"type":"user","message":{"content":"one"}}`, `{"type":"user","message":{"content":"two"}}`
			writeLines(t, a, first, more)
			if name == "a start of it" {
				writeLines(t, b, first)
			} else {
				writeLines(t, b, first, more)
			}
			from, to := handoffSideOf(dir, 2, id), handoffSideOf(dir, 1, id)
			writeLines(t, filepath.Join(from, "subagents", "agent-f1.jsonl"), `{"agentId":"f1"}`)
			writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "B's")
			writeLines(t, filepath.Join(from, "tool-results", "mine.txt"), "B's, different")
			mine := filepath.Join(to, "tool-results", "mine.txt")
			writeLines(t, mine, "A's own")
			now := time.Now()
			handoffAt(t, a, now.Add(-time.Hour))
			handoffAt(t, b, now.Add(-2*time.Hour))
			if name == "the same, written later" {
				handoffAt(t, b, now)
			}
			before, body := handoffStat(t, a), handoffRead(t, a)
			kept := handoffStat(t, mine)

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			handoffUntouched(t, a, before, body)
			handoffUntouched(t, mine, kept, "A's own\n")
			handoffSameTree(t, to, "subagents/", "subagents/agent-f1.jsonl",
				"tool-results/", "tool-results/mine.txt", "tool-results/toolu_01.txt")
			handoffNoWarning(t, warned)
		})
	}
}

// A copy older than the target's that holds more of the conversation fills
// nothing beside it: what the target dropped since is not brought back.
func TestAnOlderCopyThatGoesFurtherFillsNothing(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-000000005d0e"
	a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
	first := `{"type":"user","message":{"content":"one"}}`
	writeLines(t, a, first)
	writeLines(t, b, first, `{"type":"user","message":{"content":"two"}}`)
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt"), "B's")
	now := time.Now()
	handoffAt(t, a, now)
	handoffAt(t, b, now.Add(-time.Hour))

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(handoffSideOf(dir, 1, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be filled from a copy that goes further: %v", err)
	}
	handoffNoWarning(t, warned)
}

// A target with nothing missing beside its transcript is not written to at
// all.
func TestNothingMissingBesideTheTranscriptTouchesNothing(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-000000005e0e"
	writeLines(t, handoffClaude(dir, 1, id), `{"type":"user"}`)
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	for _, account := range []int{1, 2} {
		writeLines(t, filepath.Join(handoffSideOf(dir, account, id), "subagents", "agent-h1.jsonl"), `{"agentId":"h1"}`)
		writeLines(t, filepath.Join(handoffSideOf(dir, account, id), "tool-results", "toolu_01.txt"), "the same")
	}
	to := handoffSideOf(dir, 1, id)
	folders := []string{to, filepath.Join(to, "subagents"), filepath.Join(to, "tool-results")}
	then := time.Now().Add(-time.Hour)
	for _, p := range folders {
		handoffAt(t, p, then)
	}
	file := filepath.Join(to, "subagents", "agent-h1.jsonl")
	before := handoffStat(t, file)

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	for _, p := range folders {
		if at := handoffStat(t, p).ModTime(); !at.Equal(then.Truncate(time.Second)) {
			t.Fatalf("%s was written to: %v", p, at)
		}
	}
	handoffUntouched(t, file, before, `{"agentId":"h1"}`+"\n")
	handoffNoWarning(t, warned)
}

// A file beside the conversation's transcript that the target holds a start
// of is extended, in place: a subagent's transcript to the copy's last
// complete line, as the transcript is, and a stored tool result whole, as a
// copy cut short or taken while it was written leaves one. A file the two
// differ in otherwise is left as the target has it.
func TestAFileBesideItThatTheTargetHoldsAStartOfIsExtended(t *testing.T) {
	for _, name := range []string{"with the transcript", "filling in"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-000000005f0e"
			a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
			first, more := `{"type":"user","message":{"content":"one"}}`, `{"type":"user","message":{"content":"two"}}`
			writeLines(t, a, first)
			writeLines(t, b, first)
			if name == "with the transcript" {
				writeLines(t, b, first, more)
			}
			from, to := handoffSideOf(dir, 2, id), handoffSideOf(dir, 1, id)
			grows := filepath.Join(to, "subagents", "agent-g1.jsonl")
			writeLines(t, grows, `{"n":1}`)
			writeLines(t, filepath.Join(from, "subagents", "agent-g1.jsonl"), `{"n":1}`)
			if err := os.WriteFile(filepath.Join(from, "subagents", "agent-g1.jsonl"), []byte(`{"n":1}`+"\n"+`{"n":2}`+"\n"+`{"n":3, half`), 0o600); err != nil {
				t.Fatal(err)
			}
			forked := filepath.Join(to, "subagents", "agent-g2.jsonl")
			writeLines(t, forked, `{"on":"A"}`)
			writeLines(t, filepath.Join(from, "subagents", "agent-g2.jsonl"), `{"on":"B, longer"}`, `{"more":1}`)
			plain := filepath.Join(to, "tool-results", "t.txt")
			writeLines(t, plain, "short")
			writeLines(t, filepath.Join(from, "tool-results", "t.txt"), "short, and then much longer")
			cut := filepath.Join(to, "tool-results", "cut.json")
			whole := `{"output":"a tool result, at some length"}`
			if err := os.WriteFile(cut, []byte(whole[:12]), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(from, "tool-results", "cut.json"), []byte(whole), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			handoffAt(t, a, now.Add(-time.Hour))
			handoffAt(t, b, now.Add(-2*time.Hour))
			if name == "with the transcript" {
				handoffAt(t, b, now)
			}
			before, forkedAt, plainAt, cutAt := handoffStat(t, grows), handoffStat(t, forked), handoffStat(t, plain), handoffStat(t, cut)

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			if got := handoffRead(t, grows); got != `{"n":1}`+"\n"+`{"n":2}`+"\n" {
				t.Fatalf("the subagent's transcript must go on to the copy's last complete line:\n%s", got)
			}
			if !os.SameFile(before, handoffStat(t, grows)) {
				t.Fatal("the subagent's transcript must be extended in place")
			}
			handoffUntouched(t, forked, forkedAt, `{"on":"A"}`+"\n")
			handoffUntouched(t, plain, plainAt, "short\n")
			if got := handoffRead(t, cut); got != whole {
				t.Fatalf("a tool result cut short must be finished, holds %q", got)
			}
			if !os.SameFile(cutAt, handoffStat(t, cut)) {
				t.Fatal("a tool result cut short must be finished in place")
			}
			handoffNoWarning(t, warned)
		})
	}
}

// A tool result beside the transcript that changes while what the target
// lacks of it is read is left as the target has it, and the store is told.
func TestAToolResultThatChangesWhileItIsFinishedIsLeftAlone(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000650e"
	writeLines(t, handoffClaude(dir, 1, id), `{"type":"user"}`)
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from, to := handoffSideOf(dir, 2, id), handoffSideOf(dir, 1, id)
	cut, src := filepath.Join(to, "tool-results", "cut.txt"), filepath.Join(from, "tool-results", "cut.txt")
	writeLines(t, src, "the whole of it")
	if err := os.MkdirAll(filepath.Dir(cut), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cut, []byte("the wh"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	handoffAt(t, handoffClaude(dir, 1, id), now)
	handoffAt(t, handoffClaude(dir, 2, id), now.Add(-time.Hour))
	handoffAt(t, src, now.Add(-time.Hour))
	before := handoffStat(t, cut)
	// The copy's file grows once its tail has been read: its CLI is still
	// writing it.
	handoffSideReadHook = func(rel string) {
		if rel == "tool-results/cut.txt" {
			handoffAdd(t, src, "and more")
		}
	}
	t.Cleanup(func() { handoffSideReadHook = nil })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffUntouched(t, cut, before, "the wh")
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "changed while it was copied") {
		t.Fatalf("the store must be told what was left: %q", *warned)
	}
}
