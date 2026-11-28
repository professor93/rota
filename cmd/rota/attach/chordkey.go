package attach

import "bytes"

// What a key is, for the chord: a kitty CSI-u or modifyOtherKeys sequence
// read into a key, whether it is the prefix, and what each second key means.

// chordNotKey says whether a CSI sequence is an event that is not a key:
// one with a private marker (an SGR mouse report, a terminal's reply), or
// focus in or out.
func chordNotKey(seq []byte) bool {
	if len(seq) > 3 && seq[2] >= '<' && seq[2] <= '?' {
		return true
	}
	return len(seq) == 3 && (seq[2] == 'I' || seq[2] == 'O')
}

// chordModifier says whether cp is a key that only modifies others under
// kitty's report-all-keys: shift to meta, the ISO level shifts, and the
// lock keys.
func chordModifier(cp int) bool {
	return cp >= 57441 && cp <= 57454 || cp >= 57358 && cp <= 57360
}

// prefix says whether k is the chord's key pressed or repeated with Ctrl,
// by its codepoint, or, for a non-Latin character, by the key at its place
// on a US layout. Latin layouts (Dvorak, AZERTY, QWERTZ) carry a base key
// too, and keep reading their own characters.
func (c *chord) prefix(k chordKey) bool {
	if k.mods&chordCtrl == 0 || k.event != 1 && k.event != 2 || c.cp == 0 {
		return false
	}
	return c.prefixAt(k.cp, k.mods) || k.cp > 0x7f && k.base != 0 && c.prefixAt(k.base, k.mods)
}

func (c *chord) prefixAt(cp, mods int) bool {
	switch {
	case cp == c.cp:
		return true
	case c.cp == '^' && cp == '6', c.cp == '_' && cp == '-':
		return mods&chordShift != 0
	}
	return false
}

// chordSecond is what the plain byte b means as the second key.
func chordSecond(b byte) action {
	switch {
	case b == '?':
		return actHelp
	case b >= 0x01 && b <= 0x1a:
		b += 'a' - 1
	}
	return chordLetter(int(b))
}

// chordSecondKey is what the kitty or modifyOtherKeys key k means as the
// second key: unmodified, with Shift, or with Ctrl. The letter is the key's
// codepoint, or, for a non-Latin character, the key at its place on a US
// layout.
func chordSecondKey(k chordKey) action {
	m := k.mods &^ chordLocks
	if m&^chordShift == 0 && (k.cp == '?' || k.shifted == '?' || k.text == '?') {
		return actHelp
	}
	if m&^chordShift != 0 && (m&chordCtrl == 0 || m&^(chordCtrl|chordShift) != 0) {
		return actCancel
	}
	if a := chordLetter(k.cp); a != actCancel || k.base == 0 || k.cp <= 0x7f {
		return a
	}
	return chordLetter(k.base)
}

// chordLetter is what a letter, in either case, means as the second key.
func chordLetter(cp int) action {
	if cp >= 'A' && cp <= 'Z' {
		cp += 'a' - 'A'
	}
	switch cp {
	case 'd':
		return actLeave
	case 'n':
		return actNext
	case 'p':
		return actPrev
	case 'k':
		return actKeyboard
	case 'z':
		return actFit
	}
	return actCancel
}

// chordKey is a key from a kitty CSI-u or a modifyOtherKeys sequence. mods
// is the modifier bits (the sent value less one), and event is 1 for a
// press, 2 for a repeat and 3 for a release. shifted and base are kitty's
// alternate keys, and text the first codepoint of its text, 0 when not sent.
type chordKey struct {
	cp, shifted, base, text, mods, event int
}

// chordParse reads ESC [ cp[:shifted[:base]] [; mods[:event] [; text]] u
// and ESC [ 27 ; mods ; cp ~.
func chordParse(seq []byte) (chordKey, bool) {
	final := seq[len(seq)-1]
	params := seq[2 : len(seq)-1]
	for _, b := range params {
		if (b < '0' || b > '9') && b != ';' && b != ':' {
			return chordKey{}, false
		}
	}
	k := chordKey{event: 1}
	mods := 1
	switch final {
	case 'u':
		first, rest, more := bytes.Cut(params, []byte{';'})
		cp, alts, _ := bytes.Cut(first, []byte{':'})
		var ok bool
		if k.cp, ok = chordNum(cp); !ok {
			return chordKey{}, false
		}
		shifted, base, _ := bytes.Cut(alts, []byte{':'})
		k.shifted, _ = chordNum(shifted)
		base, _, _ = bytes.Cut(base, []byte{':'})
		k.base, _ = chordNum(base)
		if more {
			field, text, _ := bytes.Cut(rest, []byte{';'})
			m, ev, hasEv := bytes.Cut(field, []byte{':'})
			if len(m) > 0 {
				if mods, ok = chordNum(m); !ok {
					return chordKey{}, false
				}
			}
			if hasEv {
				if k.event, ok = chordNum(ev); !ok || k.event > chordRelease {
					return chordKey{}, false
				}
			}
			text, _, _ = bytes.Cut(text, []byte{':'})
			k.text, _ = chordNum(text)
		}
	case '~':
		if bytes.IndexByte(params, ':') >= 0 {
			return chordKey{}, false
		}
		f0, rest, _ := bytes.Cut(params, []byte{';'})
		f1, f2, ok2 := bytes.Cut(rest, []byte{';'})
		if n, ok := chordNum(f0); !ok || n != 27 || !ok2 || bytes.IndexByte(f2, ';') >= 0 {
			return chordKey{}, false
		}
		var ok bool
		if mods, ok = chordNum(f1); !ok {
			return chordKey{}, false
		}
		if k.cp, ok = chordNum(f2); !ok {
			return chordKey{}, false
		}
	default:
		return chordKey{}, false
	}
	if mods < 1 || k.event < 1 {
		return chordKey{}, false
	}
	k.mods = mods - 1
	return k, true
}

// chordNum reads a decimal number of at most a few million.
func chordNum(b []byte) (int, bool) {
	if len(b) == 0 {
		return 0, false
	}
	n := 0
	for _, d := range b {
		if d < '0' || d > '9' {
			return 0, false
		}
		if n = n*10 + int(d-'0'); n > 1<<22 {
			return 0, false
		}
	}
	return n, true
}
