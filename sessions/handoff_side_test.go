package sessions

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// handoffSideOf is the folder Claude Code keeps beside a conversation's
// transcript in a claude account's home.
func handoffSideOf(dir string, account int, id string) string {
	return strings.TrimSuffix(handoffClaude(dir, account, id), ".jsonl")
}

// handoffTree lists every entry under root by its slash path inside it, a
// folder's with a trailing slash; none when root is not there.
func handoffTree(t *testing.T, root string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p == root {
				return filepath.SkipDir
			}
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		got = append(got, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func handoffSameTree(t *testing.T, root string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := handoffTree(t, root); !slices.Equal(got, want) {
		t.Fatalf("%s holds %q, want %q", root, got, want)
	}
}

// A claude transcript copied to an account that does not hold it brings the
// folder Claude Code keeps beside it: the subagents' transcripts, however
// deep, and the tool output stored apart, each at the same path, 0600 in
// 0700 folders. Another conversation's folder beside it stays where it is,
// and so does a temporary file a copy into the sibling is writing.
func TestACopiedTranscriptBringsTheFilesBesideIt(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000510e"
	other := "01a00000-0000-7000-8000-0000000051ff"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user","sessionId":"`+id+`"}`)
	from := handoffSideOf(dir, 2, id)
	files := map[string]string{
		"subagents/agent-a1.jsonl":                     `{"type":"user","agentId":"a1"}`,
		"subagents/workflows/w1/agent-a2.jsonl":        `{"type":"user","agentId":"a2"}`,
		"tool-results/toolu_01.txt":                    "a large tool output",
		"tool-results/nested/toolu_02-structured.json": `{"big":true}`,
	}
	for rel, body := range files {
		writeLines(t, filepath.Join(from, filepath.FromSlash(rel)), body)
	}
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, other), "tool-results", "x.txt"), "not this one")
	writeLines(t, filepath.Join(from, "tool-results", ".rota-x.tmp"), "rota's own, half written")

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	to := handoffSideOf(dir, 1, id)
	handoffSameTree(t, to,
		"subagents/", "subagents/agent-a1.jsonl", "subagents/workflows/", "subagents/workflows/w1/",
		"subagents/workflows/w1/agent-a2.jsonl",
		"tool-results/", "tool-results/toolu_01.txt", "tool-results/nested/",
		"tool-results/nested/toolu_02-structured.json")
	for rel, body := range files {
		if got := handoffRead(t, filepath.Join(to, filepath.FromSlash(rel))); got != body+"\n" {
			t.Fatalf("%s holds %q", rel, got)
		}
	}
	if _, err := os.Lstat(handoffSideOf(dir, 1, other)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("another conversation's folder must not come along: %v", err)
	}
	if runtime.GOOS != "windows" {
		_ = filepath.WalkDir(to, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			info, _ := d.Info()
			want := os.FileMode(0o600)
			if d.IsDir() {
				want = 0o700
			}
			if info.Mode().Perm() != want {
				t.Fatalf("%s is %v, want %v", p, info.Mode().Perm(), want)
			}
			return nil
		})
	}
	handoffNoWarning(t, warned)
}

// A transcript extended from a newer copy brings the files beside it that
// the target lacks, and leaves the ones it has as they are, even where the
// newer copy's differ.
func TestAnExtendedTranscriptBringsOnlyTheFilesTheTargetLacks(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000520e"
	a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
	first, more := `{"type":"user","message":{"content":"on A"}}`, `{"type":"user","message":{"content":"on B"}}`
	writeLines(t, a, first)
	writeLines(t, b, first, more)
	mine := filepath.Join(handoffSideOf(dir, 1, id), "tool-results", "toolu_01.txt")
	writeLines(t, mine, "A's own")
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt"), "B's, different")
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_02.txt"), "only on B")
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "subagents", "agent-b1.jsonl"), `{"agentId":"b1"}`)
	old, young := filepath.Join(filepath.Dir(mine), ".rota-old.tmp"), filepath.Join(filepath.Dir(mine), ".rota-young.tmp")
	writeLines(t, old, "a copy that stopped")
	writeLines(t, young, "a copy being written")
	now := time.Now()
	handoffAt(t, old, now.Add(-2*time.Hour))
	handoffAt(t, a, now.Add(-time.Hour))
	handoffAt(t, b, now.Add(-time.Minute))
	before := handoffStat(t, mine)

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if got := handoffRead(t, a); got != first+"\n"+more+"\n" {
		t.Fatalf("A's transcript was not extended:\n%s", got)
	}
	handoffUntouched(t, mine, before, "A's own\n")
	// A temporary file an hour old in a folder written to is swept.
	handoffSameTree(t, handoffSideOf(dir, 1, id),
		"tool-results/", "tool-results/toolu_01.txt", "tool-results/toolu_02.txt", "tool-results/.rota-young.tmp",
		"subagents/", "subagents/agent-b1.jsonl")
	if got := handoffRead(t, filepath.Join(handoffSideOf(dir, 1, id), "subagents", "agent-b1.jsonl")); got != `{"agentId":"b1"}`+"\n" {
		t.Fatalf("the subagent's transcript holds %q", got)
	}
	handoffNoWarning(t, warned)
}

// A transcript a copy left part-way through a record is finished from a copy
// that extends it, and the files beside it that copy has come along.
func TestFinishingACopyCutShortBringsTheFilesBesideIt(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000530e"
	a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
	first, more := `{"type":"user","message":{"content":"one"}}`, `{"type":"user","message":{"content":"two"}}`
	writeLines(t, b, first, more)
	if err := os.MkdirAll(filepath.Dir(a), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, []byte(first+"\n"+more[:7]), 0o600); err != nil {
		t.Fatal(err)
	}
	writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "subagents", "agent-c1.jsonl"), `{"agentId":"c1"}`)
	now := time.Now()
	handoffAt(t, b, now.Add(-time.Hour))
	handoffAt(t, a, now.Add(-time.Minute)) // newer only for having been cut short

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if got := handoffRead(t, a); got != handoffRead(t, b) {
		t.Fatalf("A's transcript was not finished:\n%s", got)
	}
	handoffSameTree(t, handoffSideOf(dir, 1, id), "subagents/", "subagents/agent-c1.jsonl")
	handoffNoWarning(t, warned)
}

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

// A link in the copy's folder, to a file or to a folder, is neither followed
// nor copied, and is no failure.
func TestALinkBesideTheTranscriptIsNotFollowed(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000550e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
	outside := filepath.Join(dir, "outside")
	writeLines(t, filepath.Join(outside, "secret.txt"), "not the conversation's")
	handoffSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(from, "tool-results", "toolu_02.txt"))
	handoffSymlink(t, outside, filepath.Join(from, "subagents"))

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, handoffSideOf(dir, 1, id), "tool-results/", "tool-results/toolu_01.txt")
	handoffNoWarning(t, warned)
}

// A copy whose folder beside the transcript is itself a link brings nothing
// from it.
func TestALinkedFolderBesideTheTranscriptIsNotRead(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000560e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	outside := filepath.Join(dir, "outside")
	writeLines(t, filepath.Join(outside, "tool-results", "toolu_01.txt"), "elsewhere")
	handoffSymlink(t, outside, handoffSideOf(dir, 2, id))

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(handoffClaude(dir, 1, id)); err != nil {
		t.Fatalf("the transcript must still be copied: %v", err)
	}
	if _, err := os.Lstat(handoffSideOf(dir, 1, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may come through a linked folder: %v", err)
	}
	handoffNoWarning(t, warned)
}

// A link on the way in the target, the folder beside the transcript or one
// inside it, is not written through: what would go there is refused and the
// store is warned once, what has a plain way still comes, and the transcript
// is copied.
func TestALinkOnTheWayInTheTargetIsNotWrittenThrough(t *testing.T) {
	for _, name := range []string{"the folder", "a folder inside it"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-00000000570e"
			writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
			from := handoffSideOf(dir, 2, id)
			writeLines(t, filepath.Join(from, "subagents", "agent-d1.jsonl"), `{"agentId":"d1"}`)
			writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
			outside := filepath.Join(dir, "outside")
			if err := os.MkdirAll(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			to := handoffSideOf(dir, 1, id)
			lost := "2 of the files"
			if name == "the folder" {
				handoffSymlink(t, outside, to)
			} else {
				handoffSymlink(t, outside, filepath.Join(to, "subagents"))
				lost = "1 of the files"
			}

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			if got := handoffRead(t, handoffClaude(dir, 1, id)); got != `{"type":"user"}`+"\n" {
				t.Fatalf("the transcript must still be copied, holds %q", got)
			}
			handoffSameTree(t, outside)
			if name != "the folder" {
				handoffSameTree(t, to, "subagents", "tool-results/", "tool-results/toolu_01.txt")
			}
			if len(*warned) != 1 {
				t.Fatalf("the store must be warned once of what was left out: %q", *warned)
			}
			for _, want := range []string{id[:8], s.Find(1).String(), lost} {
				if !strings.Contains((*warned)[0], want) {
					t.Fatalf("the warning %q does not say %q", (*warned)[0], want)
				}
			}
		})
	}
}

// Nothing outside the conversation's own folder is named: a path that climbs
// out is refused before anything is read or made, and a conversation whose
// name would make its folder the project, or the folder above, has none.
func TestAPathOutOfTheFolderBesideTheTranscriptIsRefused(t *testing.T) {
	base := t.TempDir()
	writeLines(t, filepath.Join(base, "p", "secret.txt"), "the project's")
	writeLines(t, filepath.Join(base, "p", "conv", "x.txt"), "inside")
	if err := os.MkdirAll(filepath.Join(base, "q"), 0o700); err != nil {
		t.Fatal(err)
	}
	from, err := handoffSideOpen(filepath.Join(base, "p", "conv.jsonl"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	r := &handoffSideRun{on: true}
	to := &handoffSideTarget{transcript: filepath.Join(base, "q", "conv.jsonl")}
	defer to.close()
	refused := []string{"../secret.txt", "x.txt/../../secret.txt", "..", ".", "./x.txt", "/x.txt", ""}
	for _, rel := range refused {
		r.put(from, to, rel)
	}
	if r.failed != len(refused) || r.files != 0 {
		t.Fatalf("every path out must be refused: %d refused, %d copied", r.failed, r.files)
	}
	handoffSameTree(t, filepath.Join(base, "q")) // a refused path makes nothing

	for _, name := range []string{".jsonl", "..jsonl", "...jsonl", "x.json", "x"} {
		if root, ok := handoffSideRoot(filepath.Join(base, "p", name)); ok {
			t.Fatalf("%s has no folder beside it, got %s", name, root)
		}
	}
	if root, ok := handoffSideRoot(filepath.Join(base, "p", "abc.jsonl")); !ok || root != filepath.Join(base, "p", "abc") {
		t.Fatalf("abc.jsonl's folder is %q, %v", root, ok)
	}

	// A conversation named "..", whose folder would be the projects folder
	// itself, is copied alone.
	s, dir := seedStore(t, handoffPair)
	writeLines(t, handoffClaude(dir, 2, ".."), `{"type":"user"}`)
	writeLines(t, filepath.Join(dir, "homes", "claude-2", "projects", "-tmp-y", "other.jsonl"), `{"type":"user"}`)
	if err := CopyForResume(s, s.Find(1), ".."); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, filepath.Join(dir, "homes", "claude-1", "projects"), "-tmp-x/", "-tmp-x/...jsonl")
}

// A file beside the transcript that cannot be copied is told to the store's
// Warn, once for all of them, and the transcript is copied all the same; the
// next resume brings it.
func TestASideFileThatFailsWarnsAndTheTranscriptStillCopies(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000580e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "subagents", "agent-e1.jsonl"), `{"agentId":"e1"}`)
	writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
	broke := errors.New("disk full")
	var calls atomic.Int32
	handoffCopy = func(w io.Writer, r io.Reader) (int64, error) {
		if calls.Add(1) > 1 {
			return 0, broke
		}
		return io.Copy(w, r)
	}
	t.Cleanup(func() { handoffCopy = io.Copy })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatalf("a file beside the transcript does not fail its copy: %v", err)
	}
	if got := handoffRead(t, handoffClaude(dir, 1, id)); got != `{"type":"user"}`+"\n" {
		t.Fatalf("the transcript holds %q", got)
	}
	to := handoffSideOf(dir, 1, id)
	handoffSameTree(t, to, "subagents/", "tool-results/") // no file, and no temporary one left
	if len(*warned) != 1 {
		t.Fatalf("the store must be warned once, was %q", *warned)
	}
	for _, want := range []string{id[:8], s.Find(1).String(), "2 of the files", "disk full"} {
		if !strings.Contains((*warned)[0], want) {
			t.Fatalf("the warning %q does not say %q", (*warned)[0], want)
		}
	}

	handoffCopy = io.Copy
	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, to, "subagents/", "subagents/agent-e1.jsonl", "tool-results/", "tool-results/toolu_01.txt")
	if len(*warned) != 1 {
		t.Fatalf("the resume that brings them warns of nothing: %q", *warned)
	}
}

// A folder beside the transcript that cannot be read is told to the store's
// Warn, and the rest still comes.
func TestAnUnreadableFolderBesideTheTranscriptIsWarned(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder its owner cannot read")
	}
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000600e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
	locked := filepath.Join(from, "subagents")
	writeLines(t, filepath.Join(locked, "agent-i1.jsonl"), `{"agentId":"i1"}`)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, handoffSideOf(dir, 1, id), "tool-results/", "tool-results/toolu_01.txt")
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "1 of the files") {
		t.Fatalf("the store must be warned of the folder it could not read: %q", *warned)
	}
}

// One resume brings so many files beside its transcripts, or so many bytes;
// the store's Warn is told how many it left, and later resumes bring them.
func TestOneResumeBringsSoMuchBesideItsTranscript(t *testing.T) {
	for _, name := range []string{"files", "bytes"} {
		t.Run(name, func(t *testing.T) {
			files, size := handoffSideMaxFiles, handoffSideMaxBytes
			t.Cleanup(func() { handoffSideMaxFiles, handoffSideMaxBytes = files, size })
			left := 2
			if name == "files" {
				handoffSideMaxFiles = 3
			} else {
				handoffSideMaxBytes = 10 // one file of six bytes, not two
				left = 4
			}
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-00000000610e"
			writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
			from := handoffSideOf(dir, 2, id)
			for i := range 5 {
				writeLines(t, filepath.Join(from, "tool-results", fmt.Sprintf("toolu_%d.txt", i)), "abcde")
			}

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(handoffSideOf(dir, 1, id), "tool-results")
			if got := len(handoffTree(t, to)); got != 5-left {
				t.Fatalf("one resume brought %d files, want %d", got, 5-left)
			}
			if len(*warned) != 1 || !strings.Contains((*warned)[0], fmt.Sprintf("without %d more of the files", left)) || !strings.Contains((*warned)[0], "later resume") {
				t.Fatalf("the store must be told how many were left: %q", *warned)
			}

			for range 4 {
				if err := CopyForResume(s, s.Find(1), id); err != nil {
					t.Fatal(err)
				}
			}
			if got := len(handoffTree(t, to)); got != 5 {
				t.Fatalf("later resumes brought the rest but %d files", got)
			}
		})
	}
}

// Thousands of files beside a transcript are copied in well under the time
// a person waits for a resume.
func TestManyFilesBesideATranscriptAreCopiedQuickly(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000620e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := filepath.Join(handoffSideOf(dir, 2, id), "tool-results")
	if err := os.MkdirAll(from, 0o700); err != nil {
		t.Fatal(err)
	}
	const n = 2000
	for i := range n {
		if err := os.WriteFile(filepath.Join(from, fmt.Sprintf("toolu_%04d.txt", i)), []byte("a stored tool result\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("%d files in %v", n, took)
	if got := len(handoffTree(t, filepath.Join(handoffSideOf(dir, 1, id), "tool-results"))); got != n {
		t.Fatalf("%d files copied, want %d", got, n)
	}
	if took > 10*time.Second {
		t.Fatalf("%d files took %v", n, took)
	}
	handoffNoWarning(t, warned)
}

// A filesystem that makes no hard links still gets the files beside the
// transcript, made by a create that never replaces one there, and no
// temporary file is left.
func TestAFilesystemWithoutHardLinksStillGetsTheFilesBesideIt(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000630e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "subagents", "agent-j1.jsonl"), `{"agentId":"j1"}`)
	writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
	link := handoffSideLink
	handoffSideLink = func(r *os.Root, old, new string) error {
		return &os.LinkError{Op: "link", Old: old, New: new, Err: syscall.EXDEV}
	}
	t.Cleanup(func() { handoffSideLink = link })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	to := handoffSideOf(dir, 1, id)
	handoffSameTree(t, to, "subagents/", "subagents/agent-j1.jsonl", "tool-results/", "tool-results/toolu_01.txt")
	if got := handoffRead(t, filepath.Join(to, "tool-results", "toolu_01.txt")); got != "plain\n" {
		t.Fatalf("the file holds %q", got)
	}
	handoffNoWarning(t, warned)
}

// A folder swapped for a link while the files beside a transcript are being
// copied, in the copy's folder or in the target's, leads nowhere outside it:
// nothing outside is read into the target, nothing is written outside, and
// the store is told what was left out.
func TestAFolderSwappedForALinkMidCopyLeadsNowhere(t *testing.T) {
	for _, name := range []string{"in the copy's folder", "in the target's folder"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-00000000640e"
			writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
			from, to := handoffSideOf(dir, 2, id), handoffSideOf(dir, 1, id)
			writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "first")
			writeLines(t, filepath.Join(from, "tool-results", "toolu_02.txt"), "second")
			outside := filepath.Join(dir, "outside")
			writeLines(t, filepath.Join(outside, "toolu_02.txt"), "not the conversation's")
			handoffSymlink(t, outside, filepath.Join(dir, "probe")) // skips where links cannot be made
			swapped := filepath.Join(from, "tool-results")
			if name == "in the target's folder" {
				swapped = filepath.Join(to, "tool-results")
			}
			var calls atomic.Int32
			handoffCopy = func(w io.Writer, r io.Reader) (int64, error) {
				if calls.Add(1) == 2 { // the first file beside the transcript
					if err := os.Rename(swapped, swapped+".moved"); err != nil {
						t.Error(err)
					}
					if err := os.Symlink(outside, swapped); err != nil {
						t.Error(err)
					}
				}
				return io.Copy(w, r)
			}
			t.Cleanup(func() { handoffCopy = io.Copy })

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			if got := handoffRead(t, handoffClaude(dir, 1, id)); got != `{"type":"user"}`+"\n" {
				t.Fatalf("the transcript must still be copied, holds %q", got)
			}
			handoffSameTree(t, outside, "toolu_02.txt")
			if got := handoffRead(t, filepath.Join(outside, "toolu_02.txt")); got != "not the conversation's\n" {
				t.Fatalf("the outside file was written: %q", got)
			}
			_ = filepath.WalkDir(to, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() && handoffRead(t, p) == "not the conversation's\n" {
					t.Fatalf("%s was read in from outside", p)
				}
				return nil
			})
			if len(*warned) != 1 || !strings.Contains((*warned)[0], id[:8]) {
				t.Fatalf("the store must be told what was left out: %q", *warned)
			}
		})
	}
}
