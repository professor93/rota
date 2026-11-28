package attach

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/professor93/rota/cmd/rota/client"
	"github.com/professor93/rota/internal/holdwire"
)

// KeyName is a chord key as a person types it: 0x1C is Ctrl-\, 0x1D Ctrl-],
// 0x1E Ctrl-^, 0x1F Ctrl-_, and 0x01 to 0x1A are Ctrl-A to Ctrl-Z. Every
// other control byte is named the same way, Ctrl- and the character 0x40
// above it, and any other byte by its value.
func KeyName(k byte) string {
	if k < 0x20 {
		return "Ctrl-" + string(rune(k+0x40))
	}
	return fmt.Sprintf("0x%02X", k)
}

// wordPlain is a name a shell takes as it is, with no quotes.
var wordPlain = regexp.MustCompile(`^[A-Za-z0-9._@%+=:,/-]+$`)

// Word is what to type to reach s again, as the last line of an attach says
// it: its name when a shell takes the name as it is; the name in single
// quotes when it is clean, with no control character, but needs them, each
// quote of its own ended, escaped and begun again, so a shell reads the
// name back as it is; and otherwise its id. A session called it's is
//
//	'it'\''s'
//
// That is the word `rota run --detach` prints after rota send. The name is
// what client.Match finds a live session by, and the id finds it, live or
// stopped, always.
func Word(s client.Session) string {
	n := s.Name
	switch {
	case n == "" || OneLine(n) != n:
		return OneLine(s.ID)
	case wordPlain.MatchString(n):
		return n
	}
	return "'" + strings.ReplaceAll(n, "'", `'\''`) + "'"
}

// ShellSafe says w is a word no shell changes and that reads back as it is
// when typed after `ssh -t host`. It must be at least one character long,
// made only of ASCII letters, digits and . _ @ % + = : , / -, and must not
// begin with =, which zsh turns into the path of a command of that name.
// Anything else is not: a space, a quote, a backslash, any other character
// a shell acts on, or one beyond ASCII. Word is stricter only in quoting
// what this refuses; over SSH the person's shell takes those quotes off
// before ssh joins the words with spaces, so a quoted word never arrives.
func ShellSafe(w string) bool {
	if strings.HasPrefix(w, "=") {
		return false
	}
	for i := 0; i < len(w); i++ {
		switch c := w[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte("._@%+=:,/-", c) >= 0:
		default:
			return false
		}
	}
	return w != ""
}

// Named says a name may find s among those an SSH server lists. That is a
// held session, which says its state, or a terminal the server started:
// an account's CLI or a shell. A shared terminal is found, and so is given
// back, by its id alone, since its label is whatever the process that
// shared it chose.
func Named(s client.Session) bool {
	return s.State != "" || s.Kind == holdwire.KindAccount || s.Kind == holdwire.KindShell
}

// Live says n and p may go to s: a held session that says it is live and
// may be attached to, or a terminal the server runs itself, which says no
// state, of a kind Named takes, until it has ended. A name finds rather
// more: a held live session this rota cannot attach to is found, and then
// refused. So on foreground `rota serve`, whose terminals are all its own,
// n and p go round the account CLIs and shells it lists, as in a daemon
// they go round the held sessions; never to a shared terminal in either.
func Live(s client.Session) bool {
	if s.State != "" {
		return s.State == "live" && s.Attachable
	}
	return s.Ended == nil && Named(s)
}

// SSHWord is what to type after `ssh -t host attach` to reach s again,
// given w, Word of s. That is w when no shell changes it and a name finds
// s, and otherwise s's id.
func SSHWord(s client.Session, w string) string {
	if !ShellSafe(w) || !Named(s) {
		return OneLine(s.ID)
	}
	return w
}

// OneLine is s with every control character, a newline among them, and every
// byte that is not UTF-8 made a space: a name, a path or a reply from outside
// set in a line of rota's own, which it must neither end early nor style.
// Only the value is cleaned, so the line's own ending is untouched. It is a
// copy of package main's oneLine.
func OneLine(s string) string {
	var b strings.Builder
	done := 0 // how much of s is in b, or 0 while nothing needed a space
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 || unicode.IsControl(r) {
			b.WriteString(s[done:i])
			b.WriteByte(' ')
			done = i + size
		}
		i += size
	}
	if done == 0 {
		return s
	}
	b.WriteString(s[done:])
	return b.String()
}
