package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/professor93/rota/cmd/rota/client"
)

// previewHost holds a preview alone, drawn at w×h, as the Sessions tab
// would: every message the tab hears reaches it.
type previewHost struct {
	p    *preview
	w, h int
}

func (h *previewHost) Init() tea.Cmd                           { return nil }
func (h *previewHost) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return h, h.p.Update(msg) }
func (h *previewHost) View() tea.View                          { return tea.NewView(h.p.View(h.w, h.h)) }

// previewRig is a preview over a fakeSessions whose Watch answers the
// streams in order, one per call, on a clock the test moves.
type previewRig struct {
	h     *previewHost
	f     *fakeSessions
	ticks *fakeTicks

	mu      sync.Mutex
	streams []*fakeStream
	watched int
}

// previewOn is a preview of 40×10 whose Watch answers streams, made with
// o's other options.
func previewOn(t *testing.T, o Options, streams ...*fakeStream) *previewRig {
	t.Helper()
	r := &previewRig{streams: streams, ticks: &fakeTicks{clock: p4FakesNow}}
	r.f = &fakeSessions{WatchFn: func(ctx context.Context, id string) (termStream, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.watched >= len(r.streams) {
			return nil, errors.New("fake: no stream left")
		}
		r.watched++
		return r.streams[r.watched-1], nil
	}}
	o.Sessions, o.Tick = r.f, r.ticks.tick
	e := newP4Env(t, o, "control", Listing{})
	r.h = &previewHost{p: newPreview(e), w: 40, h: 10}
	// After the driver's own cleanup is set, so it runs first: the driver
	// then finds every command ended.
	harnessDriverOf(t)
	t.Cleanup(func() { r.done(t) })
	return r
}

// previewSession is the session the tests preview.
func previewSession(id, name string) *client.Session {
	return &client.Session{ID: id, Name: name, Kind: "account", State: "live", Provider: "claude", Cols: 100, Rows: 30}
}

// follow follows s and lets the rest pass.
func (r *previewRig) follow(t *testing.T, s *client.Session) {
	t.Helper()
	run(t, r.h, tea.BatchMsg{r.h.p.follow(s)})
	rest := previewRest
	if r.h.p.e.o.Remote {
		rest = previewRestRemote
	}
	r.advance(t, rest)
}

// advance moves the clock by d and delivers whatever came due.
func (r *previewRig) advance(t *testing.T, d time.Duration) {
	t.Helper()
	run(t, r.h, r.ticks.advance(d)...)
}

// watches is how many streams were opened.
func (r *previewRig) watches() int {
	n := 0
	for _, c := range r.f.calls() {
		if strings.HasPrefix(c, "Watch(") {
			n++
		}
	}
	return n
}

// until waits for the view to satisfy ok, delivering what the preview's
// commands answer meanwhile.
func (r *previewRig) until(t *testing.T, what string, ok func(v string) bool) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := r.h.p.View(r.h.w, r.h.h)
		if ok(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("the preview never showed %s; it shows:\n%s", what, v)
		}
		await(t, r.h)
	}
}

// done closes the preview and lets every command it left end.
func (r *previewRig) done(t *testing.T) {
	r.h.p.close()
	for len(harnessDriverOf(t).leftover()) > 0 {
		await(t, r.h)
	}
}

// previewLines is the view's rows, each without its padding.
func previewLines(v string) []string {
	lines := strings.Split(v, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	return lines
}

// previewThirty is thirty lines, L01 to L30, the last with no newline.
func previewThirty() string {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		if i > 1 {
			b.WriteString("\r\n")
		}
		fmt.Fprintf(&b, "L%02d", i)
	}
	return b.String()
}

func TestThePreviewShowsTheBottomOfTheScreen(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	st.output(previewThirty())
	r.follow(t, previewSession("s1", "api"))
	v := r.until(t, "L30", func(v string) bool { return strings.Contains(v, "L30") })
	lines := strings.Split(v, "\n")
	if len(lines) != 10 {
		t.Fatalf("the preview drew %d rows in 10:\n%s", len(lines), v)
	}
	for i, l := range previewLines(v) {
		if want := fmt.Sprintf("L%02d", 21+i); l != want {
			t.Errorf("row %d reads %q, want %q", i, l, want)
		}
		if w := textWidth(lines[i]); w > 40 {
			t.Errorf("row %d is %d cells wide in 40: %q", i, w, lines[i])
		}
	}
}

func TestThePreviewFollowsTheCursorUp(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	st.output(previewThirty())
	st.output("\x1b[5;1H")
	r.follow(t, previewSession("s1", "api"))
	v := r.until(t, "the cursor's row on top", func(v string) bool { return strings.HasPrefix(v, "L05") })
	lines := previewLines(v)
	if len(lines) != 10 {
		t.Fatalf("the preview drew %d rows in 10:\n%s", len(lines), v)
	}
	for i, l := range lines {
		if want := fmt.Sprintf("L%02d", 5+i); l != want {
			t.Errorf("row %d reads %q, want %q", i, l, want)
		}
	}
}

// The fake fails the test on Type, Fit and Claim; the backend is asked for
// nothing but the watch.
func TestThePreviewNeverTypesOrResizes(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	r.h.w, r.h.h = 20, 5
	st.output(previewThirty())
	st.doc(client.Doc{Type: "resized", Cols: 90, Rows: 20})
	st.output("\x1b[2J\x1b[Hsmaller")
	st.doc(client.Doc{Type: "repaint", Cols: 120, Rows: 40})
	st.output("\x1b[H\x1b[2Jbigger")
	r.follow(t, previewSession("s1", "api"))
	r.until(t, "the repaint", func(v string) bool { return strings.Contains(v, "bigger") })
	// The pane is not the session's size, and nothing asked it to be.
	run(t, r.h, tea.WindowSizeMsg{Width: 30, Height: 8})
	st.doc(client.Doc{Type: "exit", Code: 0})
	r.until(t, "the end", func(v string) bool { return strings.Contains(v, "api ended, exit 0") })
	if scr, cols, rows, _ := r.h.p.link.state(); scr == nil || cols != 120 || rows != 40 {
		t.Errorf("the preview's screen is %dx%d, want the session's 120x40", cols, rows)
	}
	if got := r.f.calls(); len(got) != 1 || got[0] != "Watch(s1)" {
		t.Errorf("the backend was asked %q, want only Watch(s1)", got)
	}
}

func TestASplitEscapeIsHeldUntilWhole(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	r.h.p.e.th = NewTheme(colorprofile.ANSI256, true)
	st.output("so \x1b[3")
	r.follow(t, previewSession("s1", "api"))
	// Drawn while the sequence is half read: nothing of it shows.
	v := r.until(t, "the first burst", func(v string) bool { return strings.Contains(v, "so") })
	if first := strings.TrimRight(ansi.Strip(strings.Split(v, "\n")[0]), " "); first != "so" {
		t.Errorf("half a sequence is drawn: the row reads %q", first)
	}
	st.output("1mred")
	v = r.until(t, "red", func(v string) bool { return strings.Contains(ansi.Strip(v), "red") })
	first := strings.Split(v, "\n")[0]
	if !strings.Contains(first, "\x1b[31mred") {
		t.Errorf("red is not drawn red: %q", first)
	}
	if plain := ansi.Strip(first); strings.TrimRight(plain, " ") != "so red" {
		t.Errorf("the row reads %q, want only so red: a split escape leaked", plain)
	}
}

func TestThePreviewOpensOnlyAfterTheSelectionRests(t *testing.T) {
	t.Run("locally", func(t *testing.T) {
		st := &fakeStream{T: t, Hi: client.Hello{ID: "s5", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, st)
		for i := 1; i <= 5; i++ {
			if i > 1 {
				r.advance(t, 50*time.Millisecond)
			}
			run(t, r.h, tea.BatchMsg{r.h.p.follow(previewSession(fmt.Sprintf("s%d", i), "api"))})
		}
		r.advance(t, previewRest-time.Millisecond)
		if n := r.watches(); n != 0 {
			t.Fatalf("%d streams opened before the selection rested", n)
		}
		r.advance(t, time.Millisecond)
		if got := r.f.calls(); len(got) != 1 || got[0] != "Watch(s5)" {
			t.Errorf("the rested selection opened %q, want only Watch(s5)", got)
		}
	})
	t.Run("over SSH", func(t *testing.T) {
		st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{Remote: true}, st)
		run(t, r.h, tea.BatchMsg{r.h.p.follow(previewSession("s1", "api"))})
		r.advance(t, 500*time.Millisecond)
		if n := r.watches(); n != 0 {
			t.Fatalf("%d streams opened after 500 ms over SSH, want none before 1 s", n)
		}
		r.advance(t, 500*time.Millisecond)
		if n := r.watches(); n != 1 {
			t.Errorf("%d streams opened after 1 s over SSH, want 1", n)
		}
	})
}

// Review Focus 5.
func TestThePreviewSaysWhenItsSessionEnds(t *testing.T) {
	t.Run("exit", func(t *testing.T) {
		st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, st)
		st.output("working")
		st.doc(client.Doc{Type: "exit", Code: 3})
		r.follow(t, previewSession("s1", "refactor"))
		v := r.until(t, "the end", func(v string) bool {
			return strings.Contains(v, "refactor ended, exit 3") && strings.Contains(v, "working")
		})
		if !strings.Contains(v, "working") {
			t.Errorf("the ended preview no longer shows the screen:\n%s", v)
		}
		if lines := strings.Split(v, "\n"); len(lines) != 10 {
			t.Errorf("the preview drew %d rows in 10", len(lines))
		}
	})
	t.Run("EOF", func(t *testing.T) {
		st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, st)
		st.fail(io.EOF)
		r.follow(t, previewSession("s1", "refactor"))
		r.until(t, "the end", func(v string) bool { return strings.Contains(v, "refactor ended") })
	})
	t.Run("lost", func(t *testing.T) {
		first := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		again := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, first, again)
		r.h.w = 60
		first.output("before")
		first.fail(errors.New("the rota daemon: connection reset"))
		r.follow(t, previewSession("s1", "refactor"))
		r.until(t, "the lost line", func(v string) bool { return strings.Contains(v, previewLost) })
		r.advance(t, previewRedial-time.Millisecond)
		if n := r.watches(); n != 1 {
			t.Fatalf("%d watches before the redial's 2 s, want 1", n)
		}
		again.output("after")
		r.advance(t, time.Millisecond)
		if n := r.watches(); n != 2 {
			t.Fatalf("%d watches 2 s after the link was lost, want 2", n)
		}
		v := r.until(t, "the new link", func(v string) bool { return strings.Contains(v, "after") })
		if strings.Contains(v, previewLost) || strings.Contains(v, "before") {
			t.Errorf("the redialled preview still shows the lost link:\n%s", v)
		}
		if !previewClosed(first) {
			t.Error("the lost stream was never closed")
		}
	})
	t.Run("no redial once unselected", func(t *testing.T) {
		first := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
		r := previewOn(t, Options{}, first)
		r.h.w = 60
		first.fail(errors.New("reset"))
		r.follow(t, previewSession("s1", "refactor"))
		r.until(t, "the lost line", func(v string) bool { return strings.Contains(v, previewLost) })
		run(t, r.h, tea.BatchMsg{r.h.p.follow(nil)})
		r.advance(t, previewRedial)
		if n := r.watches(); n != 1 {
			t.Errorf("%d watches after the selection moved off, want 1", n)
		}
		if v := r.h.p.View(40, 10); v != "" {
			t.Errorf("an unfollowed preview draws:\n%s", v)
		}
	})
}

func TestATooLargeSessionIsNotPreviewed(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 1000, Rows: 1000}}
	r := previewOn(t, Options{}, st)
	r.h.w = 60
	st.output("a lot of output")
	r.follow(t, previewSession("s1", "huge"))
	v := r.until(t, "the size", func(v string) bool { return v != "" })
	if want := "too large to preview: 1000×1000; ⏎ attaches"; strings.TrimRight(ansi.Strip(v), " ") != want {
		t.Errorf("the preview of a 1000×1000 session reads:\n%q\nwant %q", v, want)
	}
	if scr, _, _, big := r.h.p.link.state(); scr != nil || !big {
		t.Error("a screen is kept for a 1000×1000 session")
	}
}

// A session wider than rota makes one is too large even with few cells.
func TestAWiderSessionThanAnyIsNotPreviewed(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 1001, Rows: 10}}
	r := previewOn(t, Options{}, st)
	r.h.w = 60
	st.output("x")
	r.follow(t, previewSession("s1", "wide"))
	r.until(t, "the size", func(v string) bool { return strings.Contains(v, "too large to preview: 1001×10") })
}

func TestThePreviewClosesWhenTheTabIsHidden(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	st.output("shown")
	r.follow(t, previewSession("s1", "api"))
	r.until(t, "the session", func(v string) bool { return strings.Contains(v, "shown") })
	run(t, r.h, shownMsg{Place: 10})
	if !previewClosed(st) {
		t.Fatal("the stream is still open with the tab hidden")
	}
	if v := r.h.p.View(40, 10); v != "" {
		t.Errorf("the hidden preview still draws:\n%s", v)
	}
	r.advance(t, time.Minute)
	if n := r.watches(); n != 1 {
		t.Errorf("%d watches, want the hidden preview never to dial again", n)
	}
}

func TestNoColorStripsThePreview(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	if r.h.p.e.th.Profile != colorprofile.Ascii {
		t.Fatalf("the test's theme is %v, want Ascii", r.h.p.e.th.Profile)
	}
	st.output("\x1b[1;31mred\x1b[0m \x1b[44mblue\x1b[0m")
	st.doc(client.Doc{Type: "exit", Code: 1})
	r.follow(t, previewSession("s1", "api"))
	v := r.until(t, "the end", func(v string) bool { return strings.Contains(v, "api ended, exit 1") && strings.Contains(v, "blue") })
	if strings.Contains(v, "\x1b") {
		t.Errorf("an escape is drawn with no colour: %q", v)
	}
	if !strings.Contains(v, "red blue") {
		t.Errorf("the text is not drawn:\n%s", v)
	}
}

// A row whose text clean would change is drawn as clean's text: an
// Anthropic key on the session's screen is taken out.
func TestThePreviewCleansWhatItDraws(t *testing.T) {
	st := &fakeStream{T: t, Hi: client.Hello{ID: "s1", Cols: 100, Rows: 30}}
	r := previewOn(t, Options{}, st)
	r.h.w = 80
	r.h.p.e.th = NewTheme(colorprofile.TrueColor, true)
	key := "sk-ant-api03-" + strings.Repeat("A", 40)
	st.output("\x1b[32mkey " + key + "\x1b[0m")
	st.doc(client.Doc{Type: "exit", Code: 0})
	r.follow(t, previewSession("s1", "api"))
	v := r.until(t, "the end", func(v string) bool { return strings.Contains(v, "api ended") && strings.Contains(v, "key") })
	if strings.Contains(v, key) {
		t.Errorf("the key is drawn: %q", v)
	}
	for _, l := range strings.Split(v, "\n") {
		if w := textWidth(l); w != 80 {
			t.Errorf("a row is %d cells, want 80: %q", w, l)
		}
	}
}
