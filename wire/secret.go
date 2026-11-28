package wire

import (
	"regexp"
	"strings"
)

// anthropicSecret is the shape of an Anthropic credential long enough to be
// a real one, standing as a word of its own: the prefixes alone, as messages
// name them, are too short to match, and a word that merely contains the
// letters — task-ant-colony — is not one.
var anthropicSecret = regexp.MustCompile(`(^|[^A-Za-z0-9])sk-ant-[A-Za-z0-9_-]{16,}`)

// HoldsSecret reports whether s carries something shaped like an Anthropic
// API key or token: a value a transport is about to store as a path, or to
// repeat in a message, that is really a credential typed in the wrong place.
func HoldsSecret(s string) bool { return anthropicSecret.MatchString(s) }

// openAIMarker stands in every OpenAI API key, legacy and project alike:
// "openai" in base64.
const openAIMarker = "T3BlbkFJ"

// Unsecret is s with everything shaped like a credential of a provider rota
// knows taken out, for a message somebody wrote without thinking of keys.
// Each is replaced by its prefix and "[not repeated]".
//
// A credential is its prefix and at least 16 key characters (letters,
// digits, _ and -), the whole run of them. An Anthropic one, sk-ant-…, is
// taken out where it stands as a word of its own, at the start or after a
// character that is not a letter or digit, and also where it is glued to a
// letter or digit (tokensk-ant-api03-…) when a capital or an _ stands among
// its key characters, as in every key and in no run of plain words, hex id
// or UUID: task-ant-colony-0f3a… stays. Any other sk-… (OpenAI's sk-proj-…
// and sk-svcacct-…, and the keys of services that copy its shape) and an xAI
// key (xai-…) are taken out where they stand as a word with a digit, a
// capital or an _ among their key characters, so risk-free, --disk-cache
// and sk-learn-notes-for-the-team stay; and an sk-… glued to a letter or
// digit, as after \n in quoted text or %20 in a URL, when its key
// characters hold OpenAI's own marker, T3BlbkFJ.
//
// The text is read once: a run of key characters is measured at most twice
// however many prefixes stand in it.
func Unsecret(s string) string {
	out, _ := unsecret(s)
	return out
}

// unsecret is Unsecret, and how many bytes of key characters it read.
func unsecret(s string) (string, int) {
	var (
		b    strings.Builder
		done int // s[:done] is in b
		run  = keyRun{from: -1}
		next = [2]int{-1, -1} // where "sk-" and "xai-" next stand at or after k; -2 for nowhere
		cut  bool
	)
	for k := 0; k < len(s); {
		start := -1
		for i, p := range [2]string{"sk-", "xai-"} {
			if next[i] != -2 && next[i] < k {
				if off := strings.Index(s[k:], p); off < 0 {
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
		end, prefix := secretAt(s, start, start == 0 || !keyAlnum(s[start-1]), &run)
		if prefix == "" {
			k = start + 1
			continue
		}
		if !cut {
			b.Grow(len(s))
			cut = true
		}
		b.WriteString(s[done:start])
		b.WriteString(prefix + "[not repeated]")
		done, k = end, end
	}
	if !cut {
		return s, run.read
	}
	b.WriteString(s[done:])
	return b.String(), run.read
}

// secretAt is where the credential starting at s[start:] ends and the prefix
// it is replaced by, or no prefix when what stands there is not one; word
// is whether it stands as a word of its own. Unsecret's comment says which
// shapes are credentials.
func secretAt(s string, start int, word bool, r *keyRun) (end int, prefix string) {
	if strings.HasPrefix(s[start:], "sk-ant-") {
		q := start + len("sk-ant-")
		if end := r.body(s, q); end-q >= 16 && (word || r.upper >= q) {
			return end, "sk-ant-"
		}
	}
	for _, p := range [2]string{"sk-", "xai-"} {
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

// keyRun is the run of key characters measured last, s[from:end]: where its
// last capital or _ stands (upper), its last digit, and the last
// openAIMarker in it starts (marker), each -1 when it has none. A body that
// starts inside it ends where it does, and holds one of them when it starts
// at or before it. read is how many bytes all runs measured took.
type keyRun struct{ from, end, upper, digit, marker, read int }

// body is where the key characters starting at s[q:] end, measuring the run
// only when q is not inside the one measured last.
func (r *keyRun) body(s string, q int) int {
	if r.from < 0 || q < r.from || q > r.end {
		r.from, r.end, r.upper, r.digit = q, q, -1, -1
		for r.end < len(s) && keyByte(s[r.end]) {
			switch c := s[r.end]; {
			case c == '_' || c >= 'A' && c <= 'Z':
				r.upper = r.end
			case c >= '0' && c <= '9':
				r.digit = r.end
			}
			r.end++
		}
		r.read += r.end - q
		r.marker = strings.LastIndex(s[q:r.end], openAIMarker)
		if r.marker >= 0 {
			r.marker += q
		}
	}
	return r.end
}

// keyByte is a character a credential is made of after its prefix.
func keyByte(c byte) bool { return keyAlnum(c) || c == '_' || c == '-' }

// keyAlnum is a letter or digit, which a credential glued to it follows
// without standing as a word.
func keyAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
