package holdwire

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RemoteNameMax is the longest name a session may be given in Remote
// Control, in characters.
const RemoteNameMax = 64

// ErrRemoteName is a name for a session in Remote Control that could be
// read as something other than a name. Its sentence is the one the server's
// 400 and rota run's usage error both say.
var ErrRemoteName = errors.New("remote_control's name is at most 64 characters, does not start with -, and holds no control character or line break")

// CheckRemoteName is the one rule for the name a session is given in Remote
// Control, wherever it comes from: a name Claude Code could read as a flag
// of its own, one holding a line break or another control character, one
// that is not UTF-8, and one longer than RemoteNameMax are no name. A name
// is handed over as one word as well (RemoteControlArg), but is refused
// first, so what reaches the CLI is never a flag in a name's place.
func CheckRemoteName(name string) error {
	if strings.HasPrefix(name, "-") || !utf8.ValidString(name) || utf8.RuneCountInString(name) > RemoteNameMax ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return ErrRemoteName
	}
	return nil
}

// RemoteControlArg is Claude Code's flag for Remote Control, with the
// session's name, when there is one, in the flag's own word:
// --remote-control=<name>, which Claude Code reads as the flag's value
// whatever it is. As a word of its own, a name starting with "-" would be
// read as a flag of its own.
func RemoteControlArg(name string) string {
	if name == "" {
		return "--remote-control"
	}
	return "--remote-control=" + name
}
