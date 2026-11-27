//go:build linux || darwin

package hold

import (
	"net"
	"os"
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
			r.logs = append(r.logs, msg)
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
