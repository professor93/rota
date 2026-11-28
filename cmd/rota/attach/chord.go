package attach

import (
	"bytes"
	"time"
)

// hintAfter is how long the chord waits for its second key before the hint
// row is drawn. holdFor is how long a lone ESC, or a CSI cut off at the end
// of a read, waits for the rest of itself.
var (
	hintAfter = 400 * time.Millisecond
	holdFor   = 25 * time.Millisecond
)

// pasteIdle ends a bracketed paste whose end marker has not come after this
// long with no input, so one lost ESC[201~ does not leave the person without
// the chord. Its tail is still typed byte for byte; only a prefix inside it
// would act. There is never a byte limit: a long paste is legitimate.
var pasteIdle = time.Second

// action is what a chordEvent asks of the attach.
type action int

const (
	actType     action = iota // type bytes into the session
	actLeave                  // d: leave the session
	actNext                   // n: the next session
	actPrev                   // p: the previous session
	actKeyboard               // k: take the keyboard
	actFit                    // z: fit the session to this window
	actHelp                   // ?: show the keys
	actHint                   // no second key yet: draw the hint row
	actCancel                 // an unknown second key, dropped
)

// chordEvent is one thing the person's input means. bytes is set for
// actType alone, and never shares memory with a read's buffer.
type chordEvent struct {
	act   action
	bytes []byte
}

// chordMax is the most of an open escape sequence the chord keeps. Anything
// longer is typed as it came.
const chordMax = 64

// The states of the input decoder. A paste is a flag beside them, since
// inside one every byte is typed at once.
const (
	chordGround = iota
	chordEsc    // held: a lone ESC
	chordCSI    // held: ESC [ and its parameters so far
	chordSS3    // held: ESC O, or the Linux console's ESC [ [, while armed
)

var (
	chordPasteStart = []byte("\x1b[200~")
	chordPasteEnd   = []byte("\x1b[201~")
)

// The kitty keyboard protocol's modifier bits, as mods-1 carries them, and
// its release event.
const (
	chordShift   = 1
	chordCtrl    = 4
	chordLocks   = 64 | 128 // caps lock, num lock
	chordRelease = 3
)

// chord reads the person's input for the attach's prefix key and the key
// after it. It is one incremental state machine: bytes go in as they are
// read, and events come out in input order.
//
// Only an escape sequence cut off at the end of a read is held back, until
// the next read completes it or holdFor passes: unarmed, a lone ESC or a
// CSI; armed, also ESC O, so that an SS3 key (F1, or an arrow under DECCKM)
// is dropped whole rather than typing its last byte. Nothing else is held
// unarmed.
type chord struct {
	key byte // the prefix as a control byte
	cp  int  // the prefix as a kitty or modifyOtherKeys codepoint, 0 if none

	state   int
	held    []byte
	heldAt  time.Time
	discard bool // reset came while held: drop the sequence whole

	paste      bool
	pasteMatch int // bytes of chordPasteEnd matched so far
	pasteLast  time.Time

	on      bool // the prefix was read, and the second key is awaited
	armedAt time.Time
	hinted  bool

	skip int // UTF-8 continuation bytes of a dropped key still to drop

	out []chordEvent
}

func newChord(key byte) *chord {
	return &chord{key: key, cp: chordCodepoint(key)}
}

// chordCodepoint is the character that, with Ctrl, gives the control byte k.
func chordCodepoint(k byte) int {
	switch {
	case k >= 0x01 && k <= 0x1a:
		return int(k) + 'a' - 1
	case k >= 0x1c && k <= 0x1f: // \ ] ^ _
		return int(k) + 0x40
	}
	return 0
}

// feed reads p, which may be any part of the input, and says what it means.
// Held bytes whose holdFor has passed, or a paste gone idle, go first, so a
// late read never completes a stale sequence.
func (c *chord) feed(p []byte, now time.Time) []chordEvent {
	if len(p) == 0 {
		return nil
	}
	if c.paste && !now.Before(c.pasteLast.Add(pasteIdle)) {
		c.expire(chordDuePaste)
	}
	if c.state != chordGround && !now.Before(c.heldAt.Add(holdFor)) {
		c.expire(chordDueHold)
	}
	for _, b := range p {
		c.step(b, now)
	}
	if c.state != chordGround {
		c.heldAt = now
	}
	if c.paste {
		c.pasteLast = now
	}
	return c.take()
}

// tick lets held bytes go once holdFor has passed, and gives the hint once
// the chord has waited hintAfter, each in the order of its deadline.
func (c *chord) tick(now time.Time) []chordEvent {
	for {
		at, what, ok := c.next()
		if !ok || now.Before(at) {
			break
		}
		c.expire(what)
	}
	return c.take()
}

// What comes due: held bytes, the hint, or the end of an idle paste.
const (
	chordDueHold = iota
	chordDueHint
	chordDuePaste
)

func (c *chord) expire(what int) {
	switch what {
	case chordDueHold:
		c.flush()
	case chordDueHint:
		c.hinted = true
		c.emit(actHint)
	case chordDuePaste:
		c.paste, c.pasteMatch = false, 0
	}
}

// due is the next time tick has something to do.
func (c *chord) due() (time.Time, bool) {
	at, _, ok := c.next()
	return at, ok
}

// armed says whether the prefix was read and the second key is awaited.
func (c *chord) armed() bool { return c.on }

// reset forgets the armed chord and the held bytes, for a switch. It keeps
// the input's place: a paste under way is still a paste, the rest of a
// dropped character is still dropped, and a sequence still open is dropped
// whole when it completes, breaks or times out, so its tail is not typed
// into the next session. A paste that starts across the reset still starts,
// and a paste ends only at its end marker or after pasteIdle.
func (c *chord) reset() {
	c.disarm()
	c.armedAt = time.Time{}
	if c.state != chordGround {
		c.discard = true
	}
	c.out = nil
}

// next is the earliest deadline, and what comes due at it. A paste holds
// nothing and is never armed, so its deadline stands alone.
func (c *chord) next() (at time.Time, what int, ok bool) {
	if c.paste {
		return c.pasteLast.Add(pasteIdle), chordDuePaste, true
	}
	if c.state != chordGround {
		at, what, ok = c.heldAt.Add(holdFor), chordDueHold, true
	}
	if c.on && !c.hinted {
		if h := c.armedAt.Add(hintAfter); !ok || h.Before(at) {
			at, what, ok = h, chordDueHint, true
		}
	}
	return at, what, ok
}

func (c *chord) take() []chordEvent {
	out := c.out
	c.out = nil
	return out
}

func (c *chord) emit(a action) { c.out = append(c.out, chordEvent{act: a}) }

// typed adds b to the input order, joined to the typed bytes before it.
func (c *chord) typed(b []byte) {
	if n := len(c.out); n > 0 && c.out[n-1].act == actType {
		c.out[n-1].bytes = append(c.out[n-1].bytes, b...)
		return
	}
	c.out = append(c.out, chordEvent{act: actType, bytes: append([]byte(nil), b...)})
}

func (c *chord) arm(now time.Time) {
	c.on, c.armedAt, c.hinted = true, now, false
}

func (c *chord) disarm() { c.on, c.hinted = false, false }

// done ends the chord with a.
func (c *chord) done(a action) {
	c.disarm()
	c.emit(a)
}

// drop ends the chord on an unknown key, lead, and drops the rest of its
// character when it is UTF-8.
func (c *chord) drop(lead byte) {
	c.done(actCancel)
	switch {
	case lead >= 0xf0 && lead <= 0xf7:
		c.skip = 3
	case lead >= 0xe0:
		c.skip = 2
	case lead >= 0xc0:
		c.skip = 1
	}
}

// settle returns the decoder to ground, and says whether the sequence that
// was held is to be dropped because reset came while it was open. The held
// bytes stay readable until the next append to held.
func (c *chord) settle() (discarded bool) {
	discarded = c.discard
	c.state, c.held, c.discard = chordGround, c.held[:0], false
	return discarded
}

func (c *chord) step(b byte, now time.Time) {
	if c.paste {
		c.typed([]byte{b})
		switch {
		case b == chordPasteEnd[c.pasteMatch]:
			if c.pasteMatch++; c.pasteMatch == len(chordPasteEnd) {
				c.paste, c.pasteMatch = false, 0
			}
		case b == 0x1b:
			c.pasteMatch = 1
		default:
			c.pasteMatch = 0
		}
		return
	}
	switch c.state {
	case chordEsc:
		switch {
		case b == '[':
			c.held = append(c.held, b)
			c.state = chordCSI
		case b == 'O' && (c.on || c.discard):
			c.held = append(c.held, b)
			c.state = chordSS3
		case b == 0x1b || b == c.key:
			if !c.settle() {
				c.loneEsc()
			}
			c.step(b, now)
		default: // alt and a key
			switch {
			case c.settle():
			case c.on:
				c.drop(b)
			default:
				c.typed([]byte{0x1b, b})
			}
		}
	case chordCSI:
		switch {
		case b == '[' && len(c.held) == 2 && (c.on || c.discard):
			// The Linux console's F1-F5 are ESC [ [ and a letter.
			c.held = append(c.held, b)
			c.state = chordSS3
		case b >= 0x40 && b <= 0x7e:
			// seq shares held's array; nothing appends to held before
			// csi is done with it.
			seq := append(c.held, b)
			if c.settle() && !bytes.Equal(seq, chordPasteStart) {
				return
			}
			c.csi(seq, now)
		case b >= 0x20 && b <= 0x3f && len(c.held) < chordMax:
			c.held = append(c.held, b)
		default: // too long, or broken by a byte no CSI holds
			c.noise()
			c.step(b, now)
		}
	case chordSS3:
		switch {
		case b >= 0x30 && b <= 0x3f && c.held[1] == 'O' && len(c.held) < chordMax:
			c.held = append(c.held, b)
		case b >= 0x40 && b <= 0x7e:
			// A whole key, and not the second key the chord knows.
			if !c.settle() && c.on {
				c.done(actCancel)
			}
		default:
			// It was alt and O, or alt and [, and b is a key of its own.
			if !c.settle() && c.on {
				c.done(actCancel)
			}
			c.step(b, now)
		}
	default:
		c.ground(b, now)
	}
}

func (c *chord) ground(b byte, now time.Time) {
	if c.skip > 0 {
		if b&0xc0 == 0x80 {
			c.skip--
			return
		}
		c.skip = 0
	}
	switch {
	case b == 0x1b:
		c.state, c.held = chordEsc, append(c.held[:0], b)
	case !c.on && b == c.key:
		c.arm(now)
	case !c.on:
		c.typed([]byte{b})
	case b == c.key:
		c.disarm()
		c.typed([]byte{b})
	default:
		if a := chordSecond(b); a != actCancel {
			c.done(a)
		} else {
			c.drop(b)
		}
	}
}

// loneEsc is the ESC key on its own.
func (c *chord) loneEsc() {
	if c.on {
		c.done(actCancel)
		return
	}
	c.typed([]byte{0x1b})
}

// noise lets held bytes go as they came: a CSI cut short, broken or too
// long. It is not a key, so it ends a chord and is typed.
func (c *chord) noise() {
	held := c.held
	if c.settle() {
		return
	}
	if c.on {
		c.done(actCancel)
	}
	c.typed(held)
}

// flush lets the held bytes go once holdFor has passed.
func (c *chord) flush() {
	switch c.state {
	case chordEsc:
		if !c.settle() {
			c.loneEsc()
		}
	case chordSS3: // alt and O, or alt and [, as the second key
		if !c.settle() && c.on {
			c.done(actCancel)
		}
	default:
		c.noise()
	}
}

// csi takes one complete CSI sequence.
func (c *chord) csi(seq []byte, now time.Time) {
	if bytes.Equal(seq, chordPasteStart) {
		if c.on {
			c.done(actCancel)
		}
		c.typed(seq)
		c.paste, c.pasteMatch = true, 0
		return
	}
	k, ok := chordParse(seq)
	if !c.on {
		if ok && c.prefix(k) {
			c.arm(now)
			return
		}
		c.typed(seq)
		return
	}
	switch {
	case chordNotKey(seq):
		// A mouse or focus report, or a terminal's reply, is the
		// session's, and the chord still waits for its key.
		c.typed(seq)
	case ok && (k.event == chordRelease || chordModifier(k.cp)),
		ok && k.event == 2 && c.prefix(k):
		// A release, a modifier key on its own, or the prefix held into
		// auto-repeat, is not the second key.
	case ok && c.prefix(k):
		c.disarm()
		c.typed(seq)
	case ok && chordSecondKey(k) != actCancel:
		c.done(chordSecondKey(k))
	default:
		c.done(actCancel)
	}
}
