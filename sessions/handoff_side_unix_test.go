//go:build unix

package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// handoffPromptly runs f, and fails the test when it has not returned within
// a few seconds; free then lets a stuck f go.
func handoffPromptly(t *testing.T, what string, f func(), free func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		free()
		<-done
		t.Fatalf("%s waited on a pipe", what)
	}
}

// handoffFree opens a pipe's other end and closes it, letting an open of
// its first end that waits go on.
func handoffFree(fifo string, flag int) func() {
	return func() {
		if f, err := os.OpenFile(fifo, flag, 0); err == nil {
			f.Close()
		}
	}
}

// A folder swapped for a pipe is refused when it is listed, not waited on.
func TestAPipeForAFolderBesideTheTranscriptIsNeverWaitedOn(t *testing.T) {
	base := t.TempDir()
	side := filepath.Join(base, "p", "conv")
	if err := os.MkdirAll(side, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(side, "subagents")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("no pipes here: %v", err)
	}
	root, err := handoffSideOpen(filepath.Join(base, "p", "conv.jsonl"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var listed error
	handoffPromptly(t, "listing a folder", func() { _, listed = handoffSideList(root, "subagents") }, handoffFree(fifo, os.O_WRONLY))
	if listed == nil {
		t.Fatal("a pipe must not be listed as a folder")
	}
}

// A target's file swapped for a pipe once what it lacks has been read is
// refused when it is opened to be added to, not waited on: a log and a file
// that is not one.
func TestAPipeForATargetFileBesideTheTranscriptIsNeverWaitedOn(t *testing.T) {
	for _, rel := range []string{"subagents/agent-k1.jsonl", "tool-results/toolu_01.txt"} {
		t.Run(rel, func(t *testing.T) {
			s, dir := seedStore(t, handoffPair)
			warned := handoffWarnings(s)
			id := "01a00000-0000-7000-8000-00000000690e"
			writeLines(t, handoffClaude(dir, 1, id), `{"type":"user"}`)
			writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
			mine := filepath.Join(handoffSideOf(dir, 1, id), filepath.FromSlash(rel))
			writeLines(t, mine, `{"n":1}`)
			writeLines(t, filepath.Join(handoffSideOf(dir, 2, id), filepath.FromSlash(rel)), `{"n":1}`, `{"n":2}`)
			handoffSideReadHook = func(string) {
				if err := os.Remove(mine); err != nil {
					t.Error(err)
				}
				if err := syscall.Mkfifo(mine, 0o600); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { handoffSideReadHook = nil })

			handoffPromptly(t, "a resume", func() {
				if err := CopyForResume(s, s.Find(1), id); err != nil {
					t.Error(err)
				}
			}, handoffFree(mine, os.O_RDONLY|syscall.O_NONBLOCK))
			if len(*warned) != 1 || !strings.Contains((*warned)[0], "1 of the files") {
				t.Fatalf("the store must be told of the file left out: %q", *warned)
			}
		})
	}
}

// Thousands of files beside a transcript cost each about what one does: the
// processor time a copy takes grows with the files in step, not as their
// square, as it did while each file swept its folder again (5,000 files in
// 2m18s). Processor time, not the clock, which a loaded machine stretches
// without bound; and a ratio between two sizes copied in the same run,
// interleaved, the cheaper copy of each counting, so neither a slow machine
// nor a busy moment moves it far.
func TestManyFilesBesideATranscriptAreCopiedQuickly(t *testing.T) {
	s, dir := seedStore(t, handoffPair)
	warned := handoffWarnings(s)
	const small, large = 100, 1600
	run := 0
	copyOf := func(n int) time.Duration {
		run++
		id := fmt.Sprintf("01a00000-0000-7000-8000-0000000062%02x", run)
		writeLines(t, handoffClaude(dir, 2, id), `{"type":"user"}`)
		from := filepath.Join(handoffSideOf(dir, 2, id), "tool-results")
		if err := os.MkdirAll(from, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if err := os.WriteFile(filepath.Join(from, fmt.Sprintf("toolu_%04d.txt", i)), []byte("a stored tool result\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		runtime.GC()
		before, began := handoffCPU(t), time.Now()
		if err := CopyForResume(s, s.Find(1), id); err != nil {
			t.Fatal(err)
		}
		took := handoffCPU(t) - before
		t.Logf("%d files: %v of processor time, %v on the clock", n, took, time.Since(began))
		if got := len(handoffTree(t, filepath.Join(handoffSideOf(dir, 1, id), "tool-results"))); got != n {
			t.Fatalf("%d files copied, want %d", got, n)
		}
		return took
	}
	s1, l1 := copyOf(small), copyOf(large)
	s2, l2 := copyOf(small), copyOf(large)
	few, many := min(s1, s2), min(l1, l2)
	// In step is 16 times. The folder swept again for each file made it
	// some 75 times, its square showing through each file's own cost; twice
	// in step leaves room for noise on either side.
	if ratio := float64(many) / float64(max(few, time.Millisecond)); ratio > 2*large/small {
		t.Fatalf("%d files took %v and %d took %v: %.1f times for %d times the files", small, few, large, many, ratio, large/small)
	}
	handoffNoWarning(t, warned)
}

// handoffCPU is the processor time this process has used, its own and the
// system's on its behalf.
func handoffCPU(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
