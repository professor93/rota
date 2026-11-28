package sessions

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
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
// 0700 folders. Another conversation's folder beside it stays where it is.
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
	now := time.Now()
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
	handoffSameTree(t, handoffSideOf(dir, 1, id),
		"tool-results/", "tool-results/toolu_01.txt", "tool-results/toolu_02.txt",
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

// A transcript already newest on the target is not copied, and nothing beside
// it is brought either, whether the target's is newer or the same.
func TestNoCopyBringsNothingBesideIt(t *testing.T) {
	for _, name := range []string{"newer", "the same"} {
		t.Run(name, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-00000000540e"
			a, b := handoffClaude(dir, 1, id), handoffClaude(dir, 2, id)
			writeLines(t, a, `{"type":"user"}`, `{"type":"assistant"}`)
			writeLines(t, b, `{"type":"user"}`)
			if name == "the same" {
				writeLines(t, b, `{"type":"user"}`, `{"type":"assistant"}`)
			}
			writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), "tool-results", "toolu_01.txt"), "on B")
			now := time.Now()
			handoffAt(t, a, now)
			handoffAt(t, b, now.Add(-time.Hour))
			before, body := handoffStat(t, a), handoffRead(t, a)

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			handoffUntouched(t, a, before, body)
			if _, err := os.Lstat(handoffSideOf(dir, 1, id)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("nothing beside the transcript may be brought without a copy: %v", err)
			}
			handoffNoWarning(t, warned)
		})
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
// store is warned, what has a plain way still comes, and the transcript is
// copied.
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
			want := []string{}
			if name == "the folder" {
				handoffSymlink(t, outside, to)
			} else {
				handoffSymlink(t, outside, filepath.Join(to, "subagents"))
				want = []string{"subagents", "tool-results/", "tool-results/toolu_01.txt"}
			}

			if err := CopyForResume(s, s.Find(1), id); err != nil {
				t.Fatal(err)
			}
			if got := handoffRead(t, handoffClaude(dir, 1, id)); got != `{"type":"user"}`+"\n" {
				t.Fatalf("the transcript must still be copied, holds %q", got)
			}
			handoffSameTree(t, outside)
			if name != "the folder" {
				handoffSameTree(t, to, want...)
			}
			if len(*warned) != 1 || !strings.Contains((*warned)[0], id[:8]) || !strings.Contains((*warned)[0], s.Find(1).String()) {
				t.Fatalf("the store must be warned once of what was left out: %q", *warned)
			}
		})
	}
}

// Nothing outside the conversation's own folder is named: a path that climbs
// out is refused before anything is read or made, and a conversation whose
// name would make its folder the project, or the folder above, has none.
func TestAPathOutOfTheFolderBesideTheTranscriptIsRefused(t *testing.T) {
	base := t.TempDir()
	from, to := filepath.Join(base, "from", "conv"), filepath.Join(base, "to", "conv")
	writeLines(t, filepath.Join(base, "from", "secret.txt"), "the project's")
	writeLines(t, filepath.Join(from, "x.txt"), "inside")
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../secret.txt", "x.txt/../../secret.txt", "..", "./x.txt", filepath.Join(base, "from", "secret.txt")} {
		if err := handoffSidePut(from, to, filepath.FromSlash(rel)); err == nil {
			t.Fatalf("%s must be refused", rel)
		}
	}
	handoffSameTree(t, filepath.Dir(to)) // a refused path makes nothing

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
// Warn, once for all of them, and the transcript is copied all the same.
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

	// The next copy of the transcript brings them.
	handoffCopy = io.Copy
	handoffAdd(t, handoffClaude(dir, 2, id), `{"type":"assistant"}`)
	now := time.Now()
	handoffAt(t, handoffClaude(dir, 1, id), now.Add(-time.Hour))
	handoffAt(t, handoffClaude(dir, 2, id), now)
	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, to, "subagents/", "subagents/agent-e1.jsonl", "tool-results/", "tool-results/toolu_01.txt")
}
