package attach

import (
	"io"
	"time"
)

// What an overlay draws.
const (
	runNote = iota // a row of words over the window's last row
	runHint        // the chord's hint row, as wide as the window is
	runCard        // a card in the middle of the window
)

// runOverlay is what the attach draws over the session: one at a time,
// drawn only where the view's copy of the screen can repair it, and
// repaired by a redraw from that copy once it goes.
type runOverlay struct {
	on    bool
	kind  int
	text  string    // a note's
	lines []string  // a card's
	until time.Time // when it goes; zero is when something else takes it down
	key   bool      // a key read once it is drawn takes it down
	eat   bool      // and is dropped rather than typed, unless it is the chord
	teach bool      // the first-attach card: Teach is asked as it is drawn
	shown bool      // it is on the screen
	stale bool      // what was drawn since may have covered it
	at    time.Time // when it was last drawn
}

// runWriter is the person's screen, remembering its first failure: a write
// that fails ends the attach, and nothing more is written but the reset.
type runWriter struct {
	w   io.Writer
	err error
}

func (w *runWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.w.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

// painting says whether paint has something waiting to draw.
func (r *runner) painting() bool {
	v := r.view
	return r.wantRedraw || r.wantWindow || v.crop && v.dirty ||
		r.ov.on && (!r.ov.shown || r.ov.stale) && v.screenOK()
}

// paint draws what is waiting: the window's new size, a repaint, the crop
// and the overlay, in that order. Passing through, it waits for the
// session's output to be between sequences, so nothing of the attach's own
// lands inside one of the CLI's; a sequence that never ends is waited for
// only drainFor.
func (r *runner) paint(now time.Time) {
	v := r.view
	if v == nil || !r.painting() {
		r.unground = time.Time{}
		return
	}
	if !v.crop && len(v.pend) > 0 {
		if r.unground.IsZero() {
			r.unground = now
		}
		if now.Sub(r.unground) < drainFor {
			return
		}
	}
	r.unground = time.Time{}
	if r.wantWindow {
		r.wantWindow = false
		cols, rows := r.t.Size()
		if r.ov.shown {
			// The overlay is where the old window had its last row.
			r.wantRedraw = true
		}
		v.window(cols, rows)
		r.lastFlush = now
	}
	if r.wantRedraw {
		r.wantRedraw = false
		v.redraw()
		r.lastFlush = now
		r.ov.stale = true
	}
	if v.crop && v.dirty && now.Sub(r.lastFlush) >= cropEvery {
		if v.flush() {
			r.ov.stale = true
		}
		r.lastFlush = now
	}
	// An overlay the session drew over is drawn again, at most every
	// cropEvery, so a CLI that redraws all the time cannot hide it.
	if r.ov.on && (!r.ov.shown || r.ov.stale && now.Sub(r.ov.at) >= cropEvery) && v.screenOK() && !(v.crop && v.dirty) {
		b := r.overlay()
		if r.ov.teach && !r.ov.shown {
			// Asked now, as it is drawn, so a person is recorded as
			// taught only by a card that reaches their screen; a window
			// too small for it is not asked at all.
			if b == nil || !r.o.Teach(r.hello.You.Name) {
				r.ov = runOverlay{}
				return
			}
			r.ov.until = now.Add(teachFor)
		}
		r.write(b)
		r.ov.shown, r.ov.stale, r.ov.at = true, false, now
	}
}

// write writes p to the person's screen.
func (r *runner) write(p []byte) {
	if len(p) > 0 {
		_, _ = r.out.Write(p)
	}
}
