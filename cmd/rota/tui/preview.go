package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/cmd/rota/hold"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/vtscan"
)

// The preview's timings (R13, M8): how long the selection rests before a
// stream is opened, locally and over SSH; how often, at most, what it read
// is drawn; how long after a lost link it dials again; and how long a
// watch may take to open.
const (
	previewRest       = 250 * time.Millisecond
	previewRestRemote = time.Second
	previewEvery      = 100 * time.Millisecond
	previewRedial     = 2 * time.Second
	previewWatchWait  = 30 * time.Second
	// previewPendMax bounds what output keeps back from the screen while a
	// sequence is open, as the attach view's viewPendMax does.
	previewPendMax = 64 << 10
)

// previewLost is what the preview says when its link fails other than by
// the session's end.
const previewLost = "the preview lost its link; it tries again"

// previewMsg says the preview of generation gen has read something to draw,
// or ended: ended is the line saying its session ended, lost that its link
// failed. A message of an older generation is let go.
type previewMsg struct {
	gen         int
	ended, lost string
}

// previewRestMsg is the rest's timer, or the redial's, of generation gen:
// the selection rested, so the stream is opened.
type previewRestMsg struct{ gen int }

// preview is the Sessions tab's live preview of the selected session: a
// watch attach drawn at the session's own size and cropped to its pane
// (R13). It opens once the selection has rested, one stream at a time, and
// it calls nothing on its stream but Hello, Next and Close: it never types,
// never resizes and never takes the keyboard.
//
// Update and View run on the program's goroutine. The stream is read by a
// goroutine of its own, started by the command that opens it, which feeds
// the link's screen; View crops that screen, which has a lock of its own.
type preview struct {
	e *env
	// gen is bumped by every follow, close and open, so only what the
	// newest asked for is heard.
	gen int
	// s is the session followed, nil for none, and name what it is called.
	s    *client.Session
	name string
	// link is the stream open or last open for s, nil before the rest.
	link *previewLink
	// ended and lost are what the link last ended with.
	ended, lost string
}

func newPreview(e *env) *preview { return &preview{e: e} }

// follow previews s once the selection has rested; nil stops previewing.
// Each call starts the rest again, so moving fast past several sessions
// opens one stream, for the one the selection stops on.
func (p *preview) follow(s *client.Session) tea.Cmd {
	p.close()
	if s == nil || p.e.o.Sessions == nil {
		return nil
	}
	c := *s
	p.s, p.name = &c, sessionsName(c)
	rest := previewRest
	if p.e.o.Remote {
		rest = previewRestRemote
	}
	return p.restIn(rest)
}

// restIn opens the stream after d, unless the generation moved on.
func (p *preview) restIn(d time.Duration) tea.Cmd {
	gen := p.gen
	return p.e.tick(d, func(time.Time) tea.Msg { return previewRestMsg{gen: gen} })
}

// Update hears every message the tab hears but a key, a paste or the
// mouse.
func (p *preview) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case shownMsg:
		if msg.Place != tabsSessions {
			p.close()
		}
	case previewRestMsg:
		if msg.gen == p.gen && p.s != nil {
			return p.open()
		}
	case previewMsg:
		if msg.gen != p.gen || p.link == nil {
			return nil
		}
		switch {
		case msg.ended != "":
			p.ended, p.lost = msg.ended, ""
		case msg.lost != "":
			p.lost = msg.lost
			return p.restIn(previewRedial)
		default:
			p.lost = ""
			return p.link.wait(p.gen)
		}
	}
	return nil
}

// open dials the followed session watching, in a command, and reads it
// from there on. A link left from before, lost, is let go.
func (p *preview) open() tea.Cmd {
	b := p.e.o.Sessions
	if b == nil || p.s == nil {
		return nil
	}
	if p.link != nil {
		p.link.shut()
	}
	p.gen++
	parent := p.e.ctx
	if parent == nil {
		parent = context.Background()
	}
	l := newPreviewLink(parent)
	p.link, p.ended = l, ""
	gen, id, name := p.gen, p.s.ID, p.name
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				msg = previewMsg{gen: gen, lost: previewLost}
			}
		}()
		ctx, cancel := context.WithTimeout(l.ctx, previewWatchWait)
		st, err := b.Watch(ctx, id)
		cancel()
		if err != nil || st == nil {
			return previewMsg{gen: gen, lost: previewLost}
		}
		if !l.start(st, name) {
			// Closed while it dialled: nobody hears this generation now.
			return previewMsg{gen: gen}
		}
		return l.wait(gen)()
	}
}

// close ends the preview's stream, if one is open, and forgets the
// session followed.
func (p *preview) close() {
	p.gen++
	p.s, p.name = nil, ""
	p.ended, p.lost = "", ""
	if p.link != nil {
		p.link.shut()
		p.link = nil
	}
}

// View draws the preview in width×height: the bottom of the session's
// screen, moved up only as far as its cursor needs, at the session's own
// size and cropped, never resized. A line saying the session ended, the
// link was lost, or the session is too large to keep a screen for takes the
// last row. Before the rest it draws nothing.
func (p *preview) View(width, height int) string {
	if width <= 0 || height <= 0 || p.link == nil && p.lost == "" {
		return ""
	}
	var scr *hold.Screen
	var note string
	if p.link != nil {
		var cols, rows int
		var big bool
		scr, cols, rows, big = p.link.state()
		if big {
			note = fmt.Sprintf("too large to preview: %d×%d; ⏎ attaches", cols, rows)
		}
	}
	switch {
	case p.ended != "":
		note = p.ended
	case p.lost != "":
		note = previewLost
	}
	var lines []string
	if h := height - min(len(note), 1); scr != nil && h > 0 {
		lines = p.crop(scr, width, h)
	}
	if note != "" {
		lines = append(lines, p.e.th.Muted.Render(fit(clean(note), width)))
	}
	return strings.Join(lines, "\n")
}

// crop is the window of width×height of scr the preview shows: its bottom
// rows, moved up only as far as the cursor's row needs, each row padded to
// width.
func (p *preview) crop(scr *hold.Screen, width, height int) []string {
	_, rows := scr.Size()
	y := max(0, rows-height)
	if row, _ := scr.Cursor(); row-1 < y {
		y = max(row-1, 0)
	}
	w, ok := scr.Crop(0, y, width, height)
	if !ok {
		return nil
	}
	out := make([]string, len(w.Rows))
	for i, r := range w.Rows {
		out[i] = p.row(string(r), width)
	}
	return out
}

// row is one cropped row, safe to draw and exactly width columns. Its text
// is what clean gives: a row whose text clean leaves as it is keeps its
// colours, and any other row is drawn as clean's text, plain, so a key or a
// character the measures disagree on is never drawn as the session wrote
// it. With no colour (colorprofile.Ascii) every row is plain.
func (p *preview) row(r string, width int) string {
	plain := ansi.Strip(r)
	c := clean(plain)
	if p.e.th.Profile < colorprofile.ANSI || c != plain || !previewSGROnly(r) {
		return fit(c, width)
	}
	return fit(ansi.TruncateWc(r, width, ""), width)
}

// previewSGROnly says every escape in r is a CSI that sets the pen, as
// Crop writes them: ESC [ parameters m.
func previewSGROnly(r string) bool {
	for i := 0; i < len(r); i++ {
		if r[i] != 0x1b {
			continue
		}
		if i+1 >= len(r) || r[i+1] != '[' {
			return false
		}
		j := i + 2
		for j < len(r) && (r[j] >= '0' && r[j] <= '9' || r[j] == ';' || r[j] == ':') {
			j++
		}
		if j >= len(r) || r[j] != 'm' {
			return false
		}
		i = j
	}
	return true
}

// previewLink is one stream of the preview and the screen it feeds. Its
// reader goroutine writes the screen and says, through notify, that there
// is something to draw; done closes when the reader has ended, after ended
// or lost says how.
type previewLink struct {
	ctx    context.Context
	cancel context.CancelFunc
	notify chan struct{}
	done   chan struct{}

	mu     sync.Mutex
	stream termStream
	screen *hold.Screen // nil before hello, and with none kept
	// cols and rows are the session's size as last said; big says no
	// screen is kept for it.
	cols, rows int
	big        bool
	// gone says the preview let the link go: nothing it ends with is said.
	gone        bool
	ended, lost string
	// sent is when a wait last answered.
	sent time.Time
}

func newPreviewLink(parent context.Context) *previewLink {
	ctx, cancel := context.WithCancel(parent)
	return &previewLink{ctx: ctx, cancel: cancel, notify: make(chan struct{}, 1), done: make(chan struct{})}
}

// start takes the stream the watch opened, keeps a screen at its hello's
// size when one fits, and starts reading. It says false, having closed the
// stream, when the link was let go meanwhile.
func (l *previewLink) start(st termStream, name string) bool {
	hi := st.Hello()
	l.mu.Lock()
	if l.gone {
		l.mu.Unlock()
		_ = st.Close()
		close(l.done)
		return false
	}
	l.stream = st
	l.sized(int(hi.Cols), int(hi.Rows))
	l.mu.Unlock()
	go l.read(name)
	return true
}

// sized follows the session to cols×rows: its screen with it, or none
// once a screen is no longer kept for it, and a new one once it is again.
// The caller holds l.mu.
func (l *previewLink) sized(cols, rows int) {
	cols, rows = max(cols, 1), max(rows, 1)
	l.cols, l.rows = cols, rows
	fits := cols <= holdwire.MaxCols && rows <= holdwire.MaxRows && holdwire.ScreenFits(uint16(cols), uint16(rows))
	switch {
	case !fits:
		if l.screen != nil {
			l.screen.Close()
			l.screen = nil
		}
		l.big = true
	case l.screen != nil:
		l.screen.Resize(cols, rows)
	default:
		l.screen, l.big = hold.NewScreen(cols, rows), false
	}
}

// state is the screen to crop, the session's size, and whether it is too
// large for a screen.
func (l *previewLink) state() (scr *hold.Screen, cols, rows int, big bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.screen, l.cols, l.rows, l.big
}

// read reads the stream until it ends, feeding the screen as phase 2's
// attach view feeds its own: each burst cut at the scanner's last ground
// point, what follows kept for the next, with one budget of repeats per
// burst. An exit document ends it; so does io.EOF.
func (l *previewLink) read(name string) {
	defer close(l.done)
	defer func() { _ = l.stream.Close() }()
	scan := vtscan.NewScanner()
	var pend []byte
	flush := func() {
		if scr, _, _, _ := l.state(); scr != nil && len(pend) > 0 {
			scr.Write(pend)
		}
		pend = pend[:0]
	}
	for {
		f, err := l.stream.Next()
		switch {
		case errors.Is(err, io.EOF):
			l.finish(name+" ended", "")
			return
		case err != nil:
			l.finish("", previewLost)
			return
		case f.Doc != nil:
			switch f.Doc.Type {
			case "resized", "repaint":
				if f.Doc.Cols > 0 && f.Doc.Rows > 0 {
					// What came before the new size is drawn at the old.
					flush()
					l.mu.Lock()
					l.sized(int(f.Doc.Cols), int(f.Doc.Rows))
					l.mu.Unlock()
				}
			case "exit":
				l.finish(fmt.Sprintf("%s ended, exit %d", name, f.Doc.Code), "")
				return
			}
		case len(f.Output) > 0:
			res := scan.Feed(f.Output)
			if scr, _, _, _ := l.state(); scr != nil {
				scr.Refill()
				if res.Ground >= 0 {
					scr.Write(pend)
					scr.Write(f.Output[:res.Ground])
					pend = append(pend[:0], f.Output[res.Ground:]...)
				} else {
					pend = append(pend, f.Output...)
				}
				if len(pend) > previewPendMax {
					flush()
				}
			}
		}
		l.poke()
	}
}

// finish keeps how the reader ended, unless the preview let the link go.
func (l *previewLink) finish(ended, lost string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.gone {
		l.ended, l.lost = ended, lost
	}
}

// poke says there is something to draw; one waiting is enough.
func (l *previewLink) poke() {
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

// wait is a command that answers once the reader has something to draw,
// at most every previewEvery, or has ended.
func (l *previewLink) wait(gen int) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-l.notify:
		case <-l.done:
		}
		l.mu.Lock()
		next := l.sent.Add(previewEvery)
		l.mu.Unlock()
		if d := time.Until(next); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-l.done:
			}
			t.Stop()
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.sent = time.Now()
		select {
		case <-l.done:
			return previewMsg{gen: gen, ended: l.ended, lost: l.lost}
		default:
			return previewMsg{gen: gen}
		}
	}
}

// shut lets the link go: its stream is closed, which ends the reader, and
// its screen with it.
func (l *previewLink) shut() {
	l.mu.Lock()
	l.gone = true
	st, scr := l.stream, l.screen
	l.mu.Unlock()
	l.cancel()
	if st != nil {
		_ = st.Close()
	}
	if scr != nil {
		scr.Close()
	}
}
