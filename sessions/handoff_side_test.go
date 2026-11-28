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
// 0700 folders, a subagent's transcript to its last complete line. Another
// conversation's folder beside it stays where it is, and so does a temporary
// file a copy into the sibling is writing.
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
	running := filepath.Join(from, "subagents", "agent-a3.jsonl")
	if err := os.WriteFile(running, []byte(`{"agentId":"a3"}`+"\n"+`{"half`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	to := handoffSideOf(dir, 1, id)
	handoffSameTree(t, to,
		"subagents/", "subagents/agent-a1.jsonl", "subagents/agent-a3.jsonl", "subagents/workflows/", "subagents/workflows/w1/",
		"subagents/workflows/w1/agent-a2.jsonl",
		"tool-results/", "tool-results/toolu_01.txt", "tool-results/nested/",
		"tool-results/nested/toolu_02-structured.json")
	for rel, body := range files {
		if got := handoffRead(t, filepath.Join(to, filepath.FromSlash(rel))); got != body+"\n" {
			t.Fatalf("%s holds %q", rel, got)
		}
	}
	if got := handoffRead(t, filepath.Join(to, "subagents", "agent-a3.jsonl")); got != `{"agentId":"a3"}`+"\n" {
		t.Fatalf("a running subagent's transcript must land to its last complete line, holds %q", got)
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
	if took > time.Minute { // a bound for loaded and slow machines; the log shows the time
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

// A tool result written to while it is copied in is left out rather than
// landing short, the store is told, and the next resume brings it whole.
func TestAToolResultWrittenWhileItIsCopiedIsLeftOut(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000670e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	src := filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt")
	writeLines(t, src, "the start")
	handoffAt(t, src, time.Now().Add(-time.Hour))
	var calls atomic.Int32
	handoffCopy = func(w io.Writer, r io.Reader) (int64, error) {
		if calls.Add(1) == 2 { // the tool result, after the transcript
			handoffAdd(t, src, "and the rest")
		}
		return io.Copy(w, r)
	}
	t.Cleanup(func() { handoffCopy = io.Copy })

	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	to := handoffSideOf(dir, 1, id)
	handoffSameTree(t, to, "tool-results/")
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "changed while it was copied") {
		t.Fatalf("the store must be told what was left out: %q", *warned)
	}

	handoffCopy = io.Copy
	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	if got := handoffRead(t, filepath.Join(to, "tool-results", "toolu_01.txt")); got != "the start\nand the rest\n" {
		t.Fatalf("the next resume must bring it whole, holds %q", got)
	}
}

// A file larger than one resume brings is never brought: each resume says
// so, once, without promising a later one, and the rest still come.
func TestAFileLargerThanAnyResumeBringsIsLeftOut(t *testing.T) {
	size := handoffSideMaxBytes
	t.Cleanup(func() { handoffSideMaxBytes = size })
	handoffSideMaxBytes = 10
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000680e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "tool-results", "big.txt"), "more than ten bytes")
	writeLines(t, filepath.Join(from, "tool-results", "small.txt"), "tiny")

	for i := 1; i <= 2; i++ {
		if err := CopyForResume(s, s.Find(1), id); err != nil {
			t.Fatal(err)
		}
		handoffSameTree(t, handoffSideOf(dir, 1, id), "tool-results/", "tool-results/small.txt")
		if len(*warned) != i {
			t.Fatalf("each resume says it once: %q", *warned)
		}
		msg := (*warned)[i-1]
		if !strings.Contains(msg, "without 1 of the files kept beside it, each larger than one resume brings; they are left out") || strings.Contains(msg, "later") {
			t.Fatalf("the warning %q must say the file is left out, and promise nothing", msg)
		}
	}
}
