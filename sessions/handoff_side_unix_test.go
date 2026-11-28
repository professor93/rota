//go:build unix

package sessions

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe swapped in for a file beside the transcript, after it was found a
// plain file and before it is opened, is refused at once rather than waited
// on for a writer that never comes; one there when the folder is walked is
// not copied either.
func TestAPipeBesideTheTranscriptIsNeverWaitedOn(t *testing.T) {
	base := t.TempDir()
	side := filepath.Join(base, "p", "conv")
	writeLines(t, filepath.Join(side, "plain.txt"), "plain")
	if err := syscall.Mkfifo(filepath.Join(side, "pipe"), 0o600); err != nil {
		t.Skipf("no pipes here: %v", err)
	}
	root, err := handoffSideOpen(filepath.Join(base, "p", "conv.jsonl"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	plain := handoffStat(t, filepath.Join(side, "plain.txt"))
	done := make(chan error, 1)
	go func() {
		f, err := handoffSideRead(root, "pipe", plain)
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe must be refused")
		}
	case <-time.After(5 * time.Second):
		// Free the opener before failing, so the test can end.
		if w, err := os.OpenFile(filepath.Join(side, "pipe"), os.O_WRONLY, 0); err == nil {
			w.Close()
		}
		t.Fatal("opening a pipe waited for a writer")
	}

	// Walked into, the pipe is passed over and the plain file comes.
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	id := "01a00000-0000-7000-8000-00000000660e"
	writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
	from := handoffSideOf(dir, 2, id)
	writeLines(t, filepath.Join(from, "tool-results", "toolu_01.txt"), "plain")
	if err := syscall.Mkfifo(filepath.Join(from, "tool-results", "toolu_02.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyForResume(s, s.Find(1), id); err != nil {
		t.Fatal(err)
	}
	handoffSameTree(t, handoffSideOf(dir, 1, id), "tool-results/", "tool-results/toolu_01.txt")
	handoffNoWarning(t, warned)
}
