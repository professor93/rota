package attach

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/vtscan"
)

// The timings an attach keeps, each a knob for the tests.
var (
	// drainFor is how long a leave goes on showing the session's output,
	// so what it had under way reaches the screen whole.
	drainFor = 150 * time.Millisecond
	// noteFor is how long a note stays up.
	noteFor = 3 * time.Second
	// teachFor is how long the first-attach card stays up with no key.
	teachFor = 5 * time.Second
	// redialFor is how long a lost daemon is waited for, and redialEvery
	// how often it is dialled meanwhile.
	redialFor   = 60 * time.Second
	redialEvery = 500 * time.Millisecond
	// forceAfter is how long after asking for the keyboard k takes it. It
	// mirrors the server's claimWait.
	forceAfter = 10 * time.Second
	// settleFor is how long Settle waits for its DA1 answer.
	settleFor = time.Second
)

// Run hands the terminal t to the session id of the daemon c reaches, until
// the person leaves, the session ends, or the attach is lost or refused. It
// never resizes the session but at the chord's z, and on every end it puts
// t back as it found it: every mode the session set off, the main screen,
// the attributes and scroll region reset, the cursor shown and on the
// window's last row, where the caller prints Result.Line. It reads t's
// Input only while it runs.
//
// id is the session's whole id: a caller resolves what a person typed with
// client.Match first. Match reads an id, or four or more characters that
// begin one, before a name, so a session named like hex, beef or cafe1, is
// reached by that word as the session whose id it begins, when there is
// one. That is decided, not missed: an id is what the daemon itself never
// reads two ways, and Word, the come-back word of Result.Line, gives the
// name only because a person reads it more easily. An attach given an id
// never meets the question.
func Run(ctx context.Context, t Terminal, c *client.Client, id string, o Options) Result {
	return run(ctx, t, linkClient{c}, id, o)
}

// The phases of an attach.
const (
	runOpening   = iota // the first open, before any hello
	runLive             // showing a session
	runListing          // n or p: the sessions asked for, the current one still shown
	runSwitching        // n or p: the next one being opened, the current one still shown
	runRedialing        // the link lost, the daemon dialled again
	runLeaving          // d: draining the output, typing nothing
)

// runFrame is one Next of the link of generation gen.
type runFrame struct {
	gen int
	f   client.Frame
	err error
}

// runOpened is what an open, first, for a switch or for a redial, came to.
type runOpened struct {
	gen  int
	src  source
	ln   link
	sess client.Session
	err  error
	// final, for a redial, is the end the session's own state calls for: it
	// is stopped, or the daemon refuses it for good.
	final *Result
	at    time.Time // when the attempt began
}

// runListed is what the list for n or p came to.
type runListed struct {
	gen int
	dir int
	all []client.Session
	err error
}

// runner is one attach. Everything in it belongs to the goroutine in run,
// the loop: it receives the person's input, the links' frames and what
// opens and lists came to on channels, drives the chord and the view, and
// alone writes to the terminal. What waits on the daemon goes to work, in
// order, or to a goroutine of its own, so the loop never waits but on its
// channels.
type runner struct {
	ctx context.Context
	t   Terminal
	out *runWriter
	src source
	o   Options
	key byte

	done    chan struct{}
	frames  chan runFrame
	opened  chan runOpened
	listed  chan runListed
	failed  chan error // a panic on one of the attach's other goroutines
	inEnded bool       // Input was closed

	ch     *chord
	eating bool   // the key that took a card down is still being read
	early  []byte // typing that settle let through, for the first session
	phase  int
	id     string
	sess   client.Session
	target client.Session // the session n or p is opening
	ln     link
	cur    *linkHeld // the link shown, with its queue
	held   []*linkHeld
	gen    int
	hello  client.Hello
	view   *view

	holder, holderConn string
	askedAt            time.Time
	said               map[string]time.Time
	toldWatch          bool               // a watcher has been told their keys are not sent
	targets            []client.Session   // tried after target, in turn, while the daemon refuses
	replies            vtscan.ReplyFilter // what a watcher's terminal answers, which is no key

	ov         runOverlay
	wantRedraw bool
	wantWindow bool
	unground   time.Time
	lastFlush  time.Time

	redialStart, redialNext time.Time
	dialling                bool
	lastErr                 error
	drainEnd                time.Time

	result *Result
}

// run is Run over any source.
func run(ctx context.Context, t Terminal, src source, id string, o Options) Result {
	key := o.Key
	if key == 0 {
		key = DefaultKey
	}
	o.Key = key
	r := &runner{
		ctx: ctx, t: t, out: &runWriter{w: t}, src: src, o: o, key: key,
		done:   make(chan struct{}),
		frames: make(chan runFrame),
		opened: make(chan runOpened),
		listed: make(chan runListed),
		failed: make(chan error),
		ch:     newChord(key),
		id:     id,
		sess:   client.Session{ID: id},
		said:   map[string]time.Time{},
	}
	defer close(r.done)
	// A panic on the loop's own goroutine still ends the attach as every
	// end does, before it goes on to the caller: the links closed, so the
	// daemon lets go of the viewer, the queues stopped, and the terminal
	// reset, for a caller that recovers (a TUI) as for one that dies.
	defer func() {
		if p := recover(); p != nil {
			r.end(Lost, 0, fmt.Errorf("attach: panic: %v", p))
			func() {
				defer func() { _ = recover() }()
				r.finish()
			}()
			panic(p)
		}
	}()
	if !o.Settle || r.settle() {
		r.write([]byte("\x1b[H\x1b[2J"))
		r.start(id)
		for r.result == nil {
			r.step()
		}
	}
	return r.finish()
}

// next hands the link's frames to the loop until it ends or the attach is
// over.
func (r *runner) next(gen int, l link) {
	defer r.guard()
	for {
		f, err := l.Next()
		select {
		case r.frames <- runFrame{gen: gen, f: f, err: err}:
		case <-r.done:
			return
		}
		if err != nil {
			return
		}
	}
}

// start opens id, away from the loop, which meanwhile goes on reading the
// person's keys.
func (r *runner) start(id string) {
	gen, src, watch := r.gen, r.src, r.o.Watch
	go func() {
		op := runOpened{gen: gen, src: src, at: time.Now()}
		defer r.guardOpen(&op)
		op.ln, op.err = src.open(id, watch)
		op.sess = runFind(src, id)
		r.deliver(op)
	}()
}

// runInputEnd is why t's Input was closed: what went wrong reading it, when
// t is one of this package's own and knows (its pump panicked), and
// otherwise io.EOF.
func runInputEnd(t Terminal) error {
	if f, ok := t.(interface{ inputErr() error }); ok {
		if err := f.inputErr(); err != nil {
			return err
		}
	}
	return io.EOF
}

// deliver hands op to the loop, or closes what it opened once the attach is
// over.
func (r *runner) deliver(op runOpened) {
	select {
	case r.opened <- op:
	case <-r.done:
		if op.ln != nil {
			op.ln.Close()
		}
	}
}

// runFind is what src lists of the session id, or only its id.
func runFind(src source, id string) client.Session {
	all, err := src.list()
	if err == nil {
		for _, s := range all {
			if s.ID == id {
				return s
			}
		}
	}
	return client.Session{ID: id}
}

// step waits for one thing to happen, acts on it, and draws what is due.
func (r *runner) step() {
	now := time.Now()
	wait := time.Hour
	if at, ok := r.deadline(now); ok {
		wait = max(at.Sub(now), 0)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var input <-chan []byte
	if r.phase != runOpening && !r.inEnded {
		// What is typed before the first hello waits for it.
		input = r.t.Input()
	}
	select {
	case <-r.ctx.Done():
		if r.phase == runLeaving {
			// The person had already left: that is what they are told.
			r.end(Detached, 0, nil)
			return
		}
		// Why it ended, where whoever ended it said: a stopping SSH
		// server does.
		r.end(Lost, 0, context.Cause(r.ctx))
		return
	case p, ok := <-input:
		if !ok {
			r.inEnded = true
			r.onInput(nil, runInputEnd(r.t), time.Now())
			break
		}
		r.onInput(p, nil, time.Now())
	case err := <-r.failed:
		r.end(Lost, 0, err)
		return
	case f := <-r.frames:
		if f.gen == r.gen {
			r.onFrame(f, time.Now())
		}
	case op := <-r.opened:
		r.onOpened(op, time.Now())
	case l := <-r.listed:
		r.onListed(l, time.Now())
	case <-r.t.Resized():
		if r.view != nil {
			r.wantWindow = true
		}
	case <-timer.C:
	}
	if r.result != nil {
		return
	}
	now = time.Now()
	r.tick(now)
	if r.result == nil {
		r.paint(now)
	}
	if r.result == nil && r.out.err != nil {
		r.end(Lost, 0, r.lostBy(r.out.err))
	}
}

// deadline is the next moment something is due without anything
// happening: a chord timing, an overlay's end, a crop to draw, a redial or
// the end of a drain.
func (r *runner) deadline(now time.Time) (time.Time, bool) {
	var at time.Time
	ok := false
	soon := func(t time.Time) {
		if !ok || t.Before(at) {
			at, ok = t, true
		}
	}
	if r.phase != runOpening && r.phase != runLeaving {
		if t, due := r.ch.due(); due {
			soon(t)
		}
	}
	if r.ov.on && !r.ov.until.IsZero() {
		soon(r.ov.until)
	}
	if r.phase == runLeaving {
		soon(r.drainEnd)
	}
	if r.phase == runRedialing && !r.dialling {
		soon(r.redialNext)
	}
	if r.view != nil && r.painting() {
		soon(now.Add(cropEvery))
	}
	return at, ok
}

// tick acts on what has come due.
func (r *runner) tick(now time.Time) {
	if r.phase != runOpening && r.phase != runLeaving {
		r.onEvents(r.ch.tick(now), now)
	}
	if r.result != nil {
		return
	}
	if r.ov.on && !r.ov.until.IsZero() && !now.Before(r.ov.until) {
		r.unlay()
	}
	switch r.phase {
	case runLeaving:
		if !now.Before(r.drainEnd) {
			r.end(Detached, 0, nil)
		}
	case runRedialing:
		if !r.dialling && !now.Before(r.redialNext) {
			r.dial()
		}
	}
}

// onInput takes one read of the person's terminal, or the end of their
// input, err.
func (r *runner) onInput(p []byte, err error, now time.Time) {
	if r.phase == runLeaving {
		// Dropped: whatever comes now, a key's release or a late reply, is
		// for nobody, and input that ends ends nothing the drain is not
		// already ending.
		return
	}
	if err != nil {
		if r.watchLeaves(err) {
			r.leave(now)
			return
		}
		r.end(Lost, 0, r.lostBy(err))
		return
	}
	if r.ov.on && r.ov.key && r.ov.shown {
		// A card that goes at the next key goes. The teach card's key is
		// the person's as usual; the help card's is not, since Esc or q,
		// the keys a card is closed with, would reach the CLI.
		r.eating = r.ov.eat
		r.unlay()
	}
	r.onEvents(r.ch.feed(p, now), now)
}

// watchLeaves says whether input that ended with err is a watcher leaving:
// a watch types nothing, so the end of its input, `ssh -tt host watch api
// </dev/null` say, ends it as a d would, the session going on. An attach
// whose input ends is lost instead, as is a watch whose context has ended
// (the cut that ends the input then is why) or whose input failed rather
// than ended.
func (r *runner) watchLeaves(err error) bool {
	return r.o.Watch && errors.Is(err, io.EOF) && r.ctx.Err() == nil
}
