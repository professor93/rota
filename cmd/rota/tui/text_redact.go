package tui

// The redaction half of clean: a key an escape sequence was glued to, split
// or ate into, found and taken out once textEscapes has replaced the
// sequences.

import (
	"sort"
	"strings"
)

// textRedactPrefixes are where a credential starts, as wire.Unsecret reads
// them: sk- (an OpenAI key, or an Anthropic one when sk-ant- follows) and
// xai-. textSecretAt says which shapes after them are credentials.
var textRedactPrefixes = [2]string{"sk-", "xai-"}

// textRedact is s, in which each seam marks where an escape sequence stood
// (on the space that stands for it, or between two bytes where none does)
// and holds the key characters the sequence took, with every key taken out
// that either of two readings finds: the sequences gone, so a key a
// sequence split shows as neither half, and each sequence's key characters
// put back, so a key whose "s" or "-a" a sequence took is found too.
//
// A key's shapes are wire.Unsecret's: an Anthropic key, an OpenAI key and
// an xAI key standing as a word of its own, an Anthropic key glued to a
// letter or digit with a capital or an _ in what follows its prefix, and an
// OpenAI key glued so that holds OpenAI's marker (textSecretAt). A key
// stands as a word where s starts, after a character that is not a letter
// or digit, as wire.Unsecret has it, and at any seam, spaced or not, or
// inside or right after what a sequence took: a sequence stands between
// words whether or not it left a space, so a key a sequence was glued to
// is taken out too.
// Its replacement is wire.Unsecret's, its prefix and "[not repeated]". The
// second result is how many bytes of key bodies it read: each run of key
// characters at most twice in each reading, however many prefixes stand in
// it.
func textRedact(s string, seams []textSeam) (string, int) {
	if len(seams) == 0 {
		return s, 0
	}
	looked := 0
	ateAt := make(map[int]string, len(seams)) // what the seams at a place took
	space := make(map[int]bool, len(seams))   // a seam's own space
	for x := 0; x < len(seams); {
		var k strings.Builder
		at := seams[x].at
		for ; x < len(seams) && seams[x].at == at; x++ {
			k.WriteString(seams[x].ate)
			if seams[x].space {
				space[at] = true
			}
		}
		ateAt[at] = k.String()
	}
	type span struct { // in s
		from, to int
		prefix   string
	}
	var spans []span
	// Two readings: the sequences gone, and each sequence's key bytes kept.
	for _, keep := range []bool{false, true} {
		var j strings.Builder
		at := make([]int, 0, len(s))
		var eaten []bool
		for i := 0; i <= len(s); i++ {
			if k := ateAt[i]; keep {
				for x := 0; x < len(k); x++ {
					j.WriteByte(k[x])
					at = append(at, i)
					eaten = append(eaten, true)
				}
			}
			if i == len(s) || space[i] {
				continue
			}
			j.WriteByte(s[i])
			at = append(at, i)
			eaten = append(eaten, false)
		}
		js := j.String()
		run := textRun{from: -1}
		next := [2]int{-1, -1} // where each prefix next stands at or after k; -2 for nowhere
		for k := 0; k < len(js); {
			start := -1
			for i, p := range textRedactPrefixes {
				if next[i] != -2 && next[i] < k {
					if off := strings.Index(js[k:], p); off < 0 {
						next[i] = -2
					} else {
						next[i] = k + off
					}
				}
				if next[i] >= 0 && (start < 0 || next[i] < start) {
					start = next[i]
				}
			}
			if start < 0 {
				break
			}
			// Right after what a sequence took is right after its seam:
			// at the seam's place when it left no space (seamHere), past
			// its space when it did.
			_, seamHere := ateAt[at[start]]
			word := start == 0 || eaten[start] || seamHere || space[at[start]-1] || !textAlnum(js[start-1])
			end, prefix := textSecretAt(js, start, word, &run)
			if prefix == "" {
				k = start + 1
				continue
			}
			// A key ending on what a sequence took ends at the seam, past
			// its space if it has one.
			to := at[end-1] + 1
			if eaten[end-1] && !space[at[end-1]] {
				to--
			}
			spans = append(spans, span{at[start], to, prefix})
			k = end
		}
		looked += run.read
	}
	if len(spans) == 0 {
		return s, looked
	}
	sort.Slice(spans, func(x, y int) bool { return spans[x].from < spans[y].from })
	var b strings.Builder
	done := 0
	for _, sp := range spans {
		if sp.to <= done {
			continue
		}
		if sp.from < done {
			sp.from = done
		} else {
			b.WriteString(s[done:sp.from])
		}
		b.WriteString(sp.prefix + "[not repeated]")
		done = sp.to
	}
	b.WriteString(s[done:])
	return b.String(), looked
}

// textSecretAt is where the key starting at s[start:] ends and the prefix it
// is replaced by, or no prefix when what stands there is not one, by
// wire.Unsecret's shapes; word is whether it stands as a word of its own.
// At least 16 key characters (textKeyByte) follow the prefix: after sk-ant-
// any, standing as a word, or with a capital or an _ among them when glued
// to a letter or digit; after any other sk- or xai-, standing as a word,
// with a digit, a capital or an _ among them; and after an sk- glued to a
// letter or digit, holding OpenAI's marker (textOpenAIMarker).
func textSecretAt(s string, start int, word bool, r *textRun) (end int, prefix string) {
	const anthropic = "sk-ant-"
	if strings.HasPrefix(s[start:], anthropic) {
		q := start + len(anthropic)
		if end := r.body(s, q); end-q >= 16 && (word || r.upper >= q) {
			return end, anthropic
		}
	}
	for _, p := range textRedactPrefixes {
		if !strings.HasPrefix(s[start:], p) {
			continue
		}
		q := start + len(p)
		end := r.body(s, q)
		if end-q < 16 {
			return 0, ""
		}
		if word && (r.upper >= q || r.digit >= q) || !word && p == "sk-" && r.marker >= q {
			return end, p
		}
	}
	return 0, ""
}

// textOpenAIMarker stands in every OpenAI API key, "openai" in base64, as
// wire.Unsecret has it.
const textOpenAIMarker = "T3BlbkFJ"

// textRun is the run of key characters measured last, s[from:end]: where
// its last capital or _ stands (upper), its last digit, and the last
// textOpenAIMarker in it starts (marker), each -1 when it has none, and
// every run's bytes so far in read. A body that starts inside it ends where
// it does, and holds one of them when it starts at or before it.
type textRun struct{ from, end, upper, digit, marker, read int }

// body is where the key characters starting at s[q:] end, measuring the
// run only when q is not inside the one measured last.
func (r *textRun) body(s string, q int) int {
	if r.from < 0 || q < r.from || q > r.end {
		r.from, r.end, r.upper, r.digit = q, q, -1, -1
		for r.end < len(s) && textKeyByte(s[r.end]) {
			switch c := s[r.end]; {
			case c == '_' || c >= 'A' && c <= 'Z':
				r.upper = r.end
			case c >= '0' && c <= '9':
				r.digit = r.end
			}
			r.end++
		}
		r.read += r.end - q
		r.marker = strings.LastIndex(s[q:r.end], textOpenAIMarker)
		if r.marker >= 0 {
			r.marker += q
		}
	}
	return r.end
}

// textAlnum is a letter or digit, which a key glued to it follows without
// standing as a word.
func textAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
