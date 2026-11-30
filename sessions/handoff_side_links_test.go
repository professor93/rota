package sessions

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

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

// A folder swapped for a link while the files beside a transcript are being
// copied, in the copy's folder or in the target's, leads nowhere outside it:
// nothing outside is read into the target, nothing is written outside, and
// the store is told what was left out.
func TestAFolderSwappedForALinkMidCopyLeadsNowhere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows renames no folder while a file in it is open, so none is swapped mid-copy")
	}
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
