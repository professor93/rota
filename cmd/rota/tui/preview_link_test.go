package tui

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/professor93/rota/cmd/rota/client"
)

// previewClosed says st is closed within a second: the preview closes its
// stream on a goroutine of its own, off the program's.
func previewClosed(st *fakeStream) bool {
	for deadline := time.Now().Add(time.Second); st.Closes() == 0; {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// previewEnded waits for l's reader to end.
func previewEnded(t *testing.T, l *previewLink) {
	t.Helper()
	select {
	case <-l.done:
	case <-time.After(2 * time.Minute):
		t.Fatal("the reader never ended")
	}
}

// A session printing what takes the screen seconds to draw never holds up
// the program: View and moving the selection away do not wait for the
// screen.
func TestThePreviewNeverWaitsOnTheScreen(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 200, Rows: 60}}
	r := previewOn(t, Options{}, st)
	r.h.w, r.h.h = 80, 20
	st.output("ready")
	r.follow(t, previewSession("s1", "busy"))
	r.until(t, "the session", func(v string) bool { return strings.Contains(v, "ready") })
	l := r.h.p.link
	scr, _, _, _ := l.state()
	// Insert characters and lines, delete lines: each costs the emulator a
	// screen's worth of work. Frames come for as long as the test looks, so
	// the screen is busy throughout.
	heavy := []byte(strings.Repeat("\x1b[1;1H\x1b[200@\x1b[60L\x1b[60Mxx\r\n", 32<<10/30))
	stop, fed := make(chan struct{}), make(chan struct{})
	st.init()
	go func() {
		defer close(fed)
		for {
			select {
			case <-stop:
				return
			case st.queue <- p4FakesNext{frame: client.Frame{Output: heavy}}:
			}
		}
	}()
	defer func() {
		close(stop)
		<-fed
		previewEnded(t, l)
	}()
	// The screen's own lock is held for 100 ms or more at a time, as the
	// views are timed: else this test would prove nothing.
	window := time.Now().Add(time.Second)
	busy := make(chan time.Duration, 1)
	go func() {
		var most time.Duration
		for time.Now().Before(window) {
			time.Sleep(50 * time.Millisecond)
			at := time.Now()
			scr.Size()
			most = max(most, time.Since(at))
		}
		busy <- most
	}()
	var worst time.Duration
	for time.Now().Before(window) {
		at := time.Now()
		r.h.p.View(80, 20)
		r.h.p.View(81, 21) // a pane of another size asks for a crop
		worst = max(worst, time.Since(at))
		time.Sleep(20 * time.Millisecond)
	}
	at := time.Now()
	cmd := r.h.p.follow(nil)
	away := time.Since(at)
	most := <-busy
	t.Logf("View took at most %v and moving away %v; the screen's lock waited at most %v", worst, away, most)
	if most < 100*time.Millisecond {
		t.Errorf("the screen was never busy (its lock waited at most %v): the test proves nothing", most)
	}
	// Whatever waits on the screen waits about as long as its lock is
	// held, a second or more here; a pause a loaded machine puts anywhere
	// is far shorter, and is not waiting on the screen.
	bound := max(50*time.Millisecond, most/4)
	if worst > bound {
		t.Errorf("View waited %v for the screen, whose lock waited at most %v", worst, most)
	}
	if away > bound {
		t.Errorf("moving away waited %v for the screen, whose lock waited at most %v", away, most)
	}
	run(t, r.h, tea.BatchMsg{cmd})
}

// previewRaceStream answers a too-large hello and, on its first Next,
// lets the test close the preview before it answers a resize that fits.
type previewRaceStream struct {
	mu      sync.Mutex
	calls   int
	closing chan struct{}
	closed  chan struct{}
	shut    chan struct{}
	once    sync.Once
}

func (s *previewRaceStream) Hello() client.Hello {
	return client.Hello{ID: "s1", Cols: 1000, Rows: 1000}
}

func (s *previewRaceStream) Next() (client.Frame, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.mu.Unlock()
	if n == 1 {
		close(s.closing)
		<-s.closed
		return client.Frame{Doc: &client.Doc{Type: "resized", Cols: 80, Rows: 24}}, nil
	}
	<-s.shut
	return client.Frame{}, net.ErrClosed
}

func (s *previewRaceStream) Close() error { s.once.Do(func() { close(s.shut) }); return nil }

// No screen is kept, and no goroutine left, by a preview closed while a
// resize brings its session back to a size a screen is kept for.
func TestTheScreenIsNeverLeftOpen(t *testing.T) {
	t.Run("closed during a resize", func(t *testing.T) {
		st := &previewRaceStream{closing: make(chan struct{}), closed: make(chan struct{}), shut: make(chan struct{})}
		f := &fakeSessions{WatchFn: func(context.Context, string) (termStream, error) { return st, nil }}
		e := newP4Env(t, Options{Sessions: f}, "control", Listing{})
		p := newPreview(e)
		p.s, p.name = previewSession("s1", "api"), "api"
		cmd := p.open()
		l := p.link
		answered := make(chan tea.Msg, 1)
		go func() { answered <- cmd() }()
		<-st.closing
		p.close()
		close(st.closed)
		previewEnded(t, l)
		<-answered
		if scr, _, _, _ := l.state(); scr != nil && scr.OK() {
			t.Error("after close, the link holds a live screen nobody will close")
		}
	})
	t.Run("twenty cycles", func(t *testing.T) {
		base := runtime.NumGoroutine()
		for range 20 {
			t.Run("cycle", func(t *testing.T) {
				a := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
				b := &fakeStream{T: t, Hi: client.Hello{ID: "s2", Cols: 1000, Rows: 1000}}
				r := previewOn(t, Options{}, a, b)
				a.output("x")
				r.follow(t, previewSession("s1", "api"))
				a.doc(client.Doc{Type: "resized", Cols: 2000, Rows: 2000})
				a.doc(client.Doc{Type: "resized", Cols: 80, Rows: 24})
				r.follow(t, previewSession("s2", "b"))
				b.doc(client.Doc{Type: "resized", Cols: 80, Rows: 24})
				b.output("y")
			})
		}
		deadline := time.Now().Add(5 * time.Second)
		for runtime.NumGoroutine() > base+2 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if n := runtime.NumGoroutine(); n > base+2 {
			buf := make([]byte, 1<<20)
			t.Errorf("goroutines %d -> %d after 20 cycles\n%s", base, n, buf[:runtime.Stack(buf, true)])
		}
	})
}

// What the preview reads is drawn at most every 100 ms however fast it
// comes.
func TestThePreviewDrawsAtMostEveryTenthOfASecond(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	f := &fakeSessions{WatchFn: func(context.Context, string) (termStream, error) { return st, nil }}
	e := newP4Env(t, Options{Sessions: f}, "control", Listing{})
	p := newPreview(e)
	p.s, p.name = previewSession("s1", "api"), "api"
	// The commands are run here, one after the other, as Bubble Tea runs
	// each wait once the one before has answered.
	cmd := p.open()
	l, gen := p.link, p.gen
	defer previewEnded(t, l)
	defer p.close()
	st.output("first")
	cmd()
	stop := make(chan struct{})
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				st.output(fmt.Sprintf("%d\r\n", i))
			}
		}
	}()
	window := 400 * time.Millisecond
	n := 0
	for start := time.Now(); time.Since(start) < window; n++ {
		l.wait(gen)()
	}
	close(stop)
	<-fed
	if most := int(window/previewEvery) + 2; n > most {
		t.Errorf("%d crops in %v, want at most %d", n, window, most)
	}
	if n == 0 {
		t.Error("nothing was drawn")
	}
}

// What an older stream says never reaches the preview of the newer one.
func TestAnOlderStreamIsNotHeard(t *testing.T) {
	t.Run("another session", func(t *testing.T) {
		a := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		b := &fakeStream{T: t, Hi: client.Hello{ID: "s2", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, a, b)
		r.h.w = 60
		r.follow(t, previewSession("s1", "old"))
		old := r.h.p.gen
		b.output("new")
		r.follow(t, previewSession("s2", "new"))
		run(t, r.h, previewMsg{gen: old, ended: "old ended, exit 9"}, previewMsg{gen: old, lost: previewLost})
		v := r.until(t, "the new session", func(v string) bool { return strings.Contains(v, "new") })
		if strings.Contains(v, "old ended") || strings.Contains(v, previewLost) {
			t.Errorf("the older stream's end is drawn over the newer:\n%s", v)
		}
	})
	t.Run("a dial before the open", func(t *testing.T) {
		st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, st)
		r.h.w = 60
		run(t, r.h, tea.BatchMsg{r.h.p.follow(previewSession("s1", "api"))})
		before := r.h.p.gen
		r.advance(t, previewRest)
		st.output("live")
		run(t, r.h, previewMsg{gen: before, lost: previewLost})
		r.advance(t, previewRedial)
		v := r.until(t, "the session", func(v string) bool { return strings.Contains(v, "live") })
		if strings.Contains(v, previewLost) || r.watches() != 1 {
			t.Errorf("a message from before the open was heard (%d watches):\n%s", r.watches(), v)
		}
	})
}

// A watch the daemon refuses says why, and is not dialled again.
// A refusal that a later dial may not get (a holder not answering yet, too
// many requests) is said too, and dialled again 2 s later.
func TestARefusedPreviewSaysWhy(t *testing.T) {
	for _, c := range []struct {
		status int
		said   string
		again  bool
	}{
		{404, "no terminal \x1b[31ms1", false},
		{403, "watching needs an invite", false},
		{409, "terminal s1 has ended", false},
		{409, "session s1 is running, but its holder is not answering; it is tried again within 30s", true},
		{429, "too many requests", true},
		{408, "the request took too long", true},
	} {
		t.Run(fmt.Sprintf("%d %s", c.status, c.said), func(t *testing.T) {
			r := previewOn(t, Options{})
			r.h.w = 120
			r.f.WatchFn = func(context.Context, string) (termStream, error) {
				return nil, &client.Refusal{Status: c.status, Message: c.said}
			}
			r.follow(t, previewSession("s1", "api"))
			want := "the preview: " + clean(c.said)
			v := r.until(t, "the refusal", func(v string) bool { return strings.Contains(v, want) })
			if strings.Contains(v, "\x1b[31m") {
				t.Errorf("the refusal is drawn uncleaned: %q", v)
			}
			r.advance(t, previewRedial-time.Millisecond)
			if n := r.watches(); n != 1 {
				t.Fatalf("%d watches before 2 s, want 1", n)
			}
			r.advance(t, time.Millisecond)
			want2 := 1
			if c.again {
				want2 = 2
			}
			if n := r.watches(); n != want2 {
				t.Errorf("%d watches 2 s after a %d, want %d", n, c.status, want2)
			}
		})
	}
}

// Each burst gets its own budget of repeats: a session repeating a
// character all day is still drawn at the end of it.
func TestEveryBurstGetsItsRepeats(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 10, Rows: 3}}
	r := previewOn(t, Options{}, st)
	r.h.w, r.h.h = 10, 3
	// Each REP repeats 15 past a row's worth, a quarter of the 60 a burst
	// may: forty of them spend ten bursts' worth.
	for range 40 {
		st.output("\x1b[H\x1b[2Jq\x1b[25b")
	}
	st.output("\x1b[H\x1b[2Jz\x1b[25b")
	r.follow(t, previewSession("s1", "api"))
	r.until(t, "the last repeat", func(v string) bool {
		l := previewLines(v)
		return len(l) == 3 && l[0] == "zzzzzzzzzz" && l[1] == "zzzzzzzzzz"
	})
}

// A pane of another size is cropped for again.
func TestThePreviewCropsForItsPane(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	st.output(previewThirty() + " " + strings.Repeat("w", 60))
	r.follow(t, previewSession("s1", "api"))
	r.until(t, "L30", func(v string) bool { return strings.Contains(v, "L30") })
	r.h.w, r.h.h = 70, 4
	v := r.until(t, "the wider pane", func(v string) bool { return strings.Contains(v, strings.Repeat("w", 60)) })
	lines := strings.Split(v, "\n")
	if len(lines) != 4 || previewLines(v)[0] != "L27" {
		t.Errorf("the 70×4 pane draws:\n%s", v)
	}
	for _, l := range lines {
		if w := textWidth(l); w != 70 {
			t.Errorf("a row is %d cells in 70: %q", w, l)
		}
	}
}

func TestOnlyPenSettingEscapesKeepTheirColours(t *testing.T) {
	for _, c := range []struct {
		row  string
		want bool
	}{
		{"\x1b[0mplain\x1b[0m", true},
		{"\x1b[0m\x1b[38;2;1;2;3;48:5:4mrgb\x1b[m\x1b[0m", true},
		{"漢字 ok", true},
		{"\x1b]8;;http://x/\x1b\\link\x1b]8;;\x1b\\", false},
		{"\x1b[Hmoved", false},
		{"\x1b[?4mprivate", false},
		{"\x1b[>4;2mmodkeys", false},
		{"lone \x1b escape", false},
		{"ends in \x1b", false},
		{"ends in \x1b[31", false},
		{"c1 \x9b31m", false},
		{"c1 \u009b31m", false},
		{"bell \x07", false},
		{"del \x7f", false},
	} {
		if got := previewSGROnly(c.row); got != c.want {
			t.Errorf("previewSGROnly(%q) = %v, want %v", c.row, got, c.want)
		}
	}
}
