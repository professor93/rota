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
// or UUID: task-ant-colony-0f3a… stays. An OpenAI key (sk-…, sk-proj-…,
// sk-svcacct-…) and an xAI key (xai-…) are taken out only where they stand
// as a word, and only with a capital or an _ among their key characters, so
// risk-free, --disk-cache and sk-learn-notes-for-the-team stay.
//
// The text is read once: a run of key characters is measured once however
// many prefixes stand in it.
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
		if end, marked := r.body(s, start+len("sk-ant-")); end-start-len("sk-ant-") >= 16 && (word || marked) {
			return end, "sk-ant-"
		}
	}
	if !word {
		return 0, ""
	}
	for _, p := range [2]string{"sk-", "xai-"} {
		if strings.HasPrefix(s[start:], p) {
			if end, marked := r.body(s, start+len(p)); end-start-len(p) >= 16 && marked {
				return end, p
			}
		}
	}
	return 0, ""
}

// keyRun is the run of key characters measured last: s[from:end], with its
// last capital or _ at mark, -1 when it has none. A body that starts inside
// it ends where it does. read is how many bytes all runs measured took.
type keyRun struct{ from, end, mark, read int }

// body is where the key characters starting at s[q:] end, and whether a
// capital or an _ stands among them; the run is measured only when q is not
// inside the one measured last.
func (r *keyRun) body(s string, q int) (end int, marked bool) {
	if r.from < 0 || q < r.from || q > r.end {
		r.from, r.end, r.mark = q, q, -1
		for r.end < len(s) && keyByte(s[r.end]) {
			if c := s[r.end]; c == '_' || c >= 'A' && c <= 'Z' {
				r.mark = r.end
			}
			r.end++
		}
		r.read += r.end - q
	}
	return r.end, r.mark >= q
}

// keyByte is a character a credential is made of after its prefix.
func keyByte(c byte) bool { return keyAlnum(c) || c == '_' || c == '-' }

// keyAlnum is a letter or digit, which a credential glued to it follows
// without standing as a word.
func keyAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
