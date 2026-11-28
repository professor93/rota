package attach

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/vtscan"
)

// runPutBack is what a window is given between one session and the next,
// and, with the cursor put on its last row, at the end: every mode the last
// one set off and the main screen, then the attributes and scroll region
// reset. Leaving the alternate screen restores the cursor as ESC 8 does,
// the pen saved with it among it, so the reset comes after.
func runPutBack() []byte {
	return append(vtscan.ResetAll(), "\x1b[0m\x1b[r\x1b[H\x1b[2J"...)
}

// lostBy is why an attach lost to err was lost: err, unless the context
// has ended, when it is the reason whoever ended it gave. Ending it cuts
// what the attach runs on — a stopping SSH server closes the link it lent
// and the connection, so the input ends and a write fails — and a loop busy
// when that lands sees the cut and the end ready at once.
func (r *runner) lostBy(err error) error {
	if r.ctx.Err() != nil {
		return context.Cause(r.ctx)
	}
	return err
}

// end ends the attach, the first time it is called.
func (r *runner) end(why Why, code int, err error) {
	if r.result != nil {
		return
	}
	r.result = &Result{Why: why, Code: code, Err: err}
}

// finish puts the terminal back, lets go of the view and every link, and
// says how the attach ended. What the links still had queued is abandoned:
// the person has gone, and nothing more is sent for them. A close, or a call
// under way, may go on for up to the client's own close wait, a second,
// after Run returns; it touches nothing but its socket.
func (r *runner) finish() Result {
	res := *r.result
	res.Session = r.sess
	for _, h := range r.held {
		h.work.stop()
	}
	if v := r.view; v != nil {
		// Let go of it first: if this close panics, the second finish that
		// run's recover makes does not try it again, and goes on to the
		// reset.
		r.view = nil
		v.close()
	}
	// Written past a failed write too: a terminal that failed once may yet
	// take the reset.
	_, rows := r.t.Size()
	_, _ = r.t.Write(PutBack(rows))
	// Every link not yet closed says goodbye, for a moment at most.
	var wg sync.WaitGroup
	for _, h := range r.held {
		if !h.closed.Load() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// The attach has its end already; a close that panics
				// changes nothing of it, and must not end the process.
				defer func() { _ = recover() }()
				h.close()
			}()
		}
	}
	closed := make(chan struct{})
	go func() {
		wg.Wait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(linkCloseWait):
	}
	return res
}

// PutBack is the bytes that give a window rows high back from a session,
// which every end of an attach writes last and every rescue from a panic
// too: every mode the session set off and the main screen, then the pen and
// the scroll region reset, which leaving the alternate screen would
// otherwise undo, and the cursor on the window's last row, where the line
// saying how it ended goes. Each call returns a slice of its own.
func PutBack(rows int) []byte {
	return append(vtscan.ResetAll(), "\x1b[0m\x1b[r\x1b["+strconv.Itoa(max(rows, 1))+";1H"...)
}

// runRefusal is err as the daemon's no, or nil when it is something else:
// a transport that failed, which a redial may mend.
func runRefusal(err error) *client.Refusal {
	var refused *client.Refusal
	if errors.As(err, &refused) {
		return refused
	}
	return nil
}
