package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/professor93/rota/cmd/rota/hold"
	"github.com/professor93/rota/internal/holdwire"
	"github.com/professor93/rota/internal/vtscan"
)

// previewLink is one stream of the preview and the screen it feeds.
//
// The reader goroutine alone reads the stream and writes the screen. The
// wait command crops the screen, off the program's goroutine, into snap.
// mu guards the fields below it and is never held while the screen is
// used, so View never waits on a write.
type previewLink struct {
	ctx    context.Context
	cancel context.CancelFunc
	plain  bool
	// notify says the reader read something; ask that View wants a crop of
	// another size; done closes when the reader has ended, after ended or
	// lost says how.
	notify chan struct{}
	ask    chan struct{}
	done   chan struct{}

	mu     sync.Mutex
	stream termStream
	screen *hold.Screen // nil before hello, and with none kept
	// cols and rows are the session's size as last said; big says no
	// screen is kept for it, and retired that the screen gave up.
	cols, rows   int
	big, retired bool
	wantW, wantH int // the pane View last drew, which a crop is cut for
	snap         previewSnap
	gone         bool // the preview let the link go: nothing it ends with is said
	told         bool // a wait has said how the reader ended
	ended, lost  string
	sent         time.Time // when a wait last answered
}

func newPreviewLink(parent context.Context, plain bool) *previewLink {
	ctx, cancel := context.WithCancel(parent)
	return &previewLink{ctx: ctx, cancel: cancel, plain: plain,
		notify: make(chan struct{}, 1), ask: make(chan struct{}, 1), done: make(chan struct{})}
}

// start takes the stream the watch opened, keeps a screen at its hello's
// size when one fits, and starts reading. It says false, having closed the
// stream, when the link was let go meanwhile. It runs in the open command.
func (l *previewLink) start(st termStream, name string) bool {
	hi := st.Hello()
	l.mu.Lock()
	gone := l.gone
	if !gone {
		l.stream = st
	}
	l.mu.Unlock()
	if gone {
		_ = st.Close()
		close(l.done)
		return false
	}
	l.sized(int(hi.Cols), int(hi.Rows))
	go l.read(name)
	return true
}

// sized follows the session to cols×rows: its screen with it, or none
// once a screen is no longer kept for it, and a new one once it is again.
// Only the reader (and start, before it) calls it. A screen made or kept
// after the preview let the link go is closed here, since shut may already
// have closed what it found.
func (l *previewLink) sized(cols, rows int) {
	cols, rows = max(cols, 1), max(rows, 1)
	fits := cols <= holdwire.MaxCols && rows <= holdwire.MaxRows && holdwire.ScreenFits(uint16(cols), uint16(rows))
	l.mu.Lock()
	scr, gone := l.screen, l.gone
	l.mu.Unlock()
	if gone {
		return
	}
	switch {
	case !fits:
		if scr != nil {
			scr.Close()
		}
		scr = nil
	case scr != nil:
		scr.Resize(cols, rows)
	default:
		scr = hold.NewScreen(cols, rows)
	}
	l.mu.Lock()
	gone = l.gone
	if !gone {
		if scr != l.screen {
			// A new screen has not given up; no screen has no crop.
			l.retired = false
			if scr == nil {
				l.snap = previewSnap{}
			}
		}
		l.screen, l.cols, l.rows, l.big = scr, cols, rows, !fits
	}
	l.mu.Unlock()
	if gone && scr != nil {
		scr.Close()
	}
}

// state is the screen, the session's size, and whether it is too large
// for a screen.
func (l *previewLink) state() (scr *hold.Screen, cols, rows int, big bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.screen, l.cols, l.rows, l.big
}

// look is what View draws for a pane of width×height: note, or the line
// saying no screen is kept, and the last crop. A pane of another size than
// the one asked for last asks for a new crop.
func (l *previewLink) look(note string, width, height int) (string, previewSnap) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case note != "":
	case l.big:
		note = fmt.Sprintf("too large to preview: %d×%d; ⏎ attaches", l.cols, l.rows)
	case l.retired:
		note = previewRetired
	}
	h := height - min(len(note), 1)
	if h > 0 && (width != l.wantW || h != l.wantH) {
		l.wantW, l.wantH = width, h
		previewPoke(l.ask)
	}
	return note, l.snap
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
	screen := func() *hold.Screen { scr, _, _, _ := l.state(); return scr }
	flush := func() {
		if scr := screen(); scr != nil && len(pend) > 0 {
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
					l.sized(int(f.Doc.Cols), int(f.Doc.Rows))
				}
			case "exit":
				l.finish(fmt.Sprintf("%s ended, exit %d", name, f.Doc.Code), "")
				return
			}
		case len(f.Output) > 0:
			res := scan.Feed(f.Output)
			if scr := screen(); scr != nil {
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
		previewPoke(l.notify)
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

// previewPoke signals ch, which holds one signal: one waiting is enough.
func previewPoke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// wait is a command that answers, at most every previewEvery, once the
// reader read something, View asked for a crop of another size, or the
// reader ended, having cropped the screen for the pane View last drew. It
// answers at once, for nobody, once the link is let go.
func (l *previewLink) wait(gen int) tea.Cmd {
	return func() tea.Msg {
		l.mu.Lock()
		done := l.done
		if l.told {
			done = nil
		}
		next := l.sent.Add(previewEvery)
		l.mu.Unlock()
		select {
		case <-l.notify:
		case <-l.ask:
		case <-done:
		case <-l.ctx.Done():
			return previewMsg{gen: gen}
		}
		if d := time.Until(next); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-done:
			case <-l.ctx.Done():
			}
			t.Stop()
		}
		l.crop()
		l.mu.Lock()
		defer l.mu.Unlock()
		l.sent = time.Now()
		select {
		case <-done:
			l.told = true
			return previewMsg{gen: gen, ended: l.ended, lost: l.lost}
		default:
			return previewMsg{gen: gen}
		}
	}
}

// crop cuts the screen for the pane View last drew, in one hold of the
// screen's lock: its bottom rows, moved up only as far as the cursor's row
// needs, each row drawn by previewRow.
func (l *previewLink) crop() {
	l.mu.Lock()
	scr, rows, w, h, plain := l.screen, l.rows, l.wantW, l.wantH, l.plain
	l.mu.Unlock()
	if scr == nil || w <= 0 || h <= 0 {
		return
	}
	win, ok := scr.Crop(0, 0, w, rows)
	if !ok {
		l.mu.Lock()
		if l.screen == scr {
			l.retired, l.snap = true, previewSnap{}
		}
		l.mu.Unlock()
		return
	}
	y := max(0, len(win.Rows)-h)
	if win.Row < y {
		y = max(win.Row, 0)
	}
	cut := win.Rows[y:min(y+h, len(win.Rows))]
	out := make([]string, len(cut))
	for i, r := range cut {
		out[i] = previewRow(string(r), w, plain)
	}
	l.mu.Lock()
	if l.screen == scr {
		l.snap = previewSnap{rows: out, width: w, height: h}
	}
	l.mu.Unlock()
}

// shut lets the link go. Its stream and its screen are closed on a
// goroutine of their own: closing the stream says goodbye on its socket,
// and closing the screen waits for a write under way.
func (l *previewLink) shut() {
	l.mu.Lock()
	l.gone = true
	st, scr := l.stream, l.screen
	l.mu.Unlock()
	l.cancel()
	go func() {
		if st != nil {
			_ = st.Close()
		}
		if scr != nil {
			scr.Close()
		}
	}()
}
