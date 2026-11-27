//go:build linux || darwin

package hold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/share"
)

// A session taken up where another left off goes on from that one's offset:
// every offset it says, to a link and of its screen, counts from there, so
// that offsets for one id never go backwards.

// offsetRig is newRig for a session whose output goes on from offset.
func offsetRig(t *testing.T, offset int64, c *fakeChild) *rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	r := &rig{c: c, terminals: filepath.Join(dir, "terminals"), exits: make(chan int, 1)}
	sd := holdwire.Dir(r.terminals, testID)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: holdwire.SockPath(sd), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	r.s = Start(Config{
		ID: testID, Terminals: r.terminals, Cols: 80, Rows: 24, Offset: offset,
		Log: func(msg string, args ...any) {
			r.logMu.Lock()
			r.logs = append(r.logs, fmt.Sprintln(append([]any{msg}, args...)...))
			r.logMu.Unlock()
		},
		OnExit: func(code int) { r.exits <- code },
	}, c)
	go r.s.Serve(ln)
	t.Cleanup(func() {
		c.exit(0)
		select {
		case <-r.s.Done():
		case <-time.After(10 * time.Second):
			t.Errorf("the session never finished")
		}
		for _, l := range r.logLines() {
			if strings.Contains(l, "panic") || strings.Contains(l, "retired") {
				t.Errorf("logged: %s", l)
			}
		}
	})
	return r
}

func TestASessionGoesOnFromItsOffset(t *testing.T) {
	r := offsetRig(t, 1000, newFakeChild())
	claim(t, r.terminals)

	p := r.dial(t)
	var w holdwire.WelcomeMsg
	if kind, b := p.next(); kind != holdwire.Welcome || share.Unmarshal(b, &w) != nil {
		t.Fatalf("the holder answered %d %q, not a Welcome", kind, b)
	}
	if w.Oldest != 1000 || w.End != 1000 {
		t.Fatalf("a link's welcome is %+v, want everything from 1000", w)
	}
	p.until(holdwire.State)
	// A screen that has drawn nothing stands for where the output begins.
	if h, _, err := holdwire.ScreenOf(r.s.unpainted(9)); err != nil || h.Offset != 1000 {
		t.Fatalf("a screen with nothing drawn is at %+v (%v), want 1000", h, err)
	}

	r.c.print(t, "hi")
	r.grounded(t, 1002)
	// A Since from before anything this session printed is answered from
	// what it keeps, which begins at 1000.
	p.since(0)
	if got := p.output(1000, 2); got != "hi" {
		t.Fatalf("output from 1000: %q", got)
	}
	h, repaint := p.caughtUp(1, 1002)
	if h.Offset != 1002 || !h.OK || !strings.Contains(repaint, "hi") {
		t.Fatalf("the screen is at %+v with %q, want 1002 with hi", h, repaint)
	}
	if h, _ := p.screen(100); h.Offset != 1002 {
		t.Fatalf("a screen asked for again is at %d, want 1002", h.Offset)
	}

	q := r.dial(t)
	if kind, b := q.next(); kind != holdwire.Welcome || share.Unmarshal(b, &w) != nil {
		t.Fatalf("the holder answered %d %q, not a Welcome", kind, b)
	}
	if w.Oldest != 1000 || w.End != 1002 {
		t.Fatalf("a later link's welcome is %+v, want 1000 to 1002", w)
	}
}

// offsetHolder is a holder of a session at offset on the fake CLI c, its
// record in dir as start makes it, and a channel closed once the ending is
// recorded. Nothing is linked and nothing is served.
func offsetHolder(dir string, offset int64, c *fakeChild) (*holder, <-chan struct{}) {
	h := &holder{
		out: io.Discard, dir: dir, release: func() {}, unlock: func() {},
		child: &ptyChild{cmd: &exec.Cmd{Process: &os.Process{Pid: c.Pid()}}},
		rec:   &metaFile{dir: dir, m: holdwire.Meta{ID: testID, Kind: holdwire.KindAccount, End: offset}},
		logs:  &logFile{path: holdwire.LogPath(dir)},
	}
	h.log = h.logs.logger()
	recorded, made := make(chan struct{}), make(chan struct{})
	h.sess = Start(Config{
		ID: testID, Terminals: filepath.Dir(dir), Cols: 80, Rows: 24, Offset: offset, Log: h.log,
		OnExit: func(code int) { <-made; h.ended(code); close(recorded) },
	}, c)
	close(made)
	return h, recorded
}

// offsetReached waits until the session's ring has reached end.
func offsetReached(s *Session, end int64) error {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		s.mu.Lock()
		at := s.ring.End()
		s.mu.Unlock()
		if at >= end {
			return nil
		}
	}
	return fmt.Errorf("the session never reached %d", end)
}

// The ending records how far the output had got when the CLI exited, so
// that a holder killed while it reads the rest leaves an end no earlier
// than that.
func TestTheEndingRecordsWhereTheOutputHadGot(t *testing.T) {
	dir := t.TempDir()
	c := newFakeChild()
	h, recorded := offsetHolder(dir, 50, c)
	if err := h.rec.update(func(*holdwire.Meta) {}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.exit(0)
		<-h.sess.Done()
		h.logs.close()
	})
	c.print(t, "0123456789")
	if err := offsetReached(h.sess, 60); err != nil {
		t.Fatal(err)
	}
	// The terminal stays open, as one a helper of the CLI's holds does:
	// the session is still reading it when the ending is recorded.
	c.exitKeep(0)
	select {
	case <-recorded:
	case <-time.After(10 * time.Second):
		t.Fatal("the ending was never recorded")
	}
	m, err := holdwire.ReadMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Exit == nil || *m.Exit != 0 || m.End != 60 {
		t.Fatalf("the ending recorded exit %v at %d, want exit 0 at 60", m.Exit, m.End)
	}
}

// TestHelperOffsetHolds is a holder in a process of its own, since hold
// points standard output and error at /dev/null: its CLI prints ten bytes
// from offset 50, exits, and prints six more into the terminal it left
// open before that closes.
func TestHelperOffsetHolds(t *testing.T) {
	dir := os.Getenv("ROTA_HOLD_TEST_OFFSET_DIR")
	if dir == "" {
		t.Skip("a helper process")
	}
	c := newFakeChild()
	h, recorded := offsetHolder(dir, 50, c)
	if err := h.rec.update(func(*holdwire.Meta) {}); err != nil {
		t.Fatal(err)
	}
	h.unsignal = h.sess.stopOnSignals()
	go func() {
		_, _ = c.outW.Write([]byte("0123456789"))
		if offsetReached(h.sess, 60) != nil {
			os.Exit(3)
		}
		c.exitKeep(0)
		<-recorded
		_, _ = c.outW.Write([]byte("abcdef"))
		c.outW.Close()
	}()
	if code := h.hold(); code != 0 {
		os.Exit(code)
	}
}

// Once the CLI has ended and the output it left in its terminal has been
// read, the record says exactly where that output ended: the ending is
// recorded before the last of it is read.
func TestHoldRecordsTheEndOnceTheTerminalIsRead(t *testing.T) {
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperOffsetHolds$")
	cmd.Env = append(os.Environ(), "ROTA_HOLD_TEST_OFFSET_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		log, _ := os.ReadFile(holdwire.LogPath(dir))
		t.Fatalf("the helper failed: %v\n%s\n%s", err, out, log)
	}
	m, err := holdwire.ReadMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Exit == nil || *m.Exit != 0 || m.End != 66 {
		t.Fatalf("the record ends with exit %v at %d, want exit 0 at 66", m.Exit, m.End)
	}
}

// A holder taking up a stopped session works in that session's own
// directory. When it cannot start, the record of the life before stays as
// it was: it is what keeps the session listed and resumable.
func TestAResumedHolderThatFailsLeavesTheLastRecord(t *testing.T) {
	dir := t.TempDir()
	zero := 0
	if err := holdwire.WriteMeta(dir, &holdwire.Meta{ID: testID, Kind: holdwire.KindAccount, Name: "last life", Exit: &zero, End: 60}); err != nil {
		t.Fatal(err)
	}
	h := &holder{out: io.Discard, dir: dir, rec: &metaFile{dir: dir, m: holdwire.Meta{ID: testID, End: 60}}}
	h.fail(errors.New("no space left on device"))
	m, err := holdwire.ReadMeta(dir)
	if err != nil || m.Name != "last life" || m.Exit == nil || m.End != 60 {
		t.Fatalf("the last life's record is %+v (%v)", m, err)
	}
}
