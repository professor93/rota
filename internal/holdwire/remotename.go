package holdwire

import (
	"errors"
	"slices"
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
var ErrRemoteName = errors.New("remote_control's name is at most 64 characters, does not start with -, and holds no control, format or line-break character")

// CheckRemoteName is the one rule for the name a session is given in Remote
// Control, wherever it comes from: a name Claude Code could read as a flag
// of its own, one holding anything but a graphic character or a space (a
// control character, a line break, U+2028 and U+2029 among them, or a format
// character, such as U+202E, which reverses what follows, or a zero-width
// one, which hides), one that is not UTF-8, and one longer than
// RemoteNameMax are no name. A name is handed over as one word as well
// (RemoteControlArg), but is refused first, so what reaches the CLI is never
// a flag in a name's place.
func CheckRemoteName(name string) error {
	if strings.HasPrefix(name, "-") || !utf8.ValidString(name) || utf8.RuneCountInString(name) > RemoteNameMax ||
		strings.ContainsFunc(name, notGraphic) {
		return ErrRemoteName
	}
	return nil
}

// notGraphic reports whether r is anything but a graphic character or a
// space (unicode.IsGraphic counts the space characters among them).
func notGraphic(r rune) bool { return !unicode.IsGraphic(r) }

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

// OwnRemoteControl reads the arguments a session was started with for rota's
// own Remote Control flag, as RemoteControlArg writes it and a terminal's
// launch puts it, last: ok when the only --remote-control or --rc among them,
// in any form, is their last word, and that word is --remote-control alone or
// --remote-control=<name> with a name CheckRemoteName passes and no white
// space at either end. rest is args without it, and name its name ("" for
// none). Anything else, a name in a word of its own, --rc, a second flag, an
// empty name, is not rota's own, and ok is false. What else in rest asks for
// Remote Control (AsksRemoteControl) is the caller's to read.
func OwnRemoteControl(args []string) (rest []string, name string, ok bool) {
	at := -1
	for i, a := range args {
		if flag, _, _ := strings.Cut(a, "="); slices.Contains(remoteFlags, flag) {
			if at >= 0 {
				return args, "", false
			}
			at = i
		}
	}
	if at < 0 || at != len(args)-1 {
		return args, "", false
	}
	flag, value, inline := strings.Cut(args[at], "=")
	if flag != "--remote-control" ||
		inline && (value == "" || strings.TrimSpace(value) != value || CheckRemoteName(value) != nil) {
		return args, "", false
	}
	return args[:at:at], value, true
}
