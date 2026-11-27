package holdwire

import "strings"

// MoveThinking is what moving a claude conversation to an account in another
// organization costs, said where a move is offered or asked to be confirmed.
const MoveThinking = "Claude Code keeps Claude's earlier thinking to the organization it was written in with Sonnet 5.5, Haiku 5.5 and Fable 5.2, not with Opus 5.5, so with those models that thinking is not used there, and Claude Code says the next responses may be slower and use more tokens."

// resumeDrop are Claude Code's flags that Resume and Move leave out, each
// with its value when it takes one (valueFlags): what picked the old
// conversation or forks it, print mode, which would run the session headless
// and end it, and a worktree, which the conversation's own folder decides.
var resumeDrop = setOf(
	"--resume", "-r", "--continue", "-c", "--session-id", "--fork-session", "--from-pr",
	"--worktree", "-w", "--print", "-p",
)

// resumeVariadic are Claude Code's flags that take every following word that
// does not start with "-" as one more value, after their first. A flag
// missing from this list keeps its first value only, and the words after it
// are dropped as positionals.
var resumeVariadic = setOf(
	"--add-dir", "--allowedTools", "--allowed-tools", "--disallowedTools", "--disallowed-tools",
	"--tools", "--mcp-config", "--betas", "--plugin-dir", "--plugin-url",
)

// ResumeArgs is a claude session's saved arguments (StoredArgs) rebuilt for
// Resume and Move: --resume conversation first, then every flag the person
// gave, with its value, in the order given. It leaves out what would run
// again or pick another conversation:
//
//   - positionals, a prompt above all, which would run its task again, and
//     every word after the "--" that ends the options;
//   - the flags in resumeDrop, with their value;
//   - the word after a flag rota does not know, which is read as a
//     positional, since its arity is unknown.
//
// A flag's value is read by sec-rc's tables (valueFlags): a required value
// is the next word whatever it is, an optional one only when it does not
// start with "-". The one exception is a "--" where a required value would
// be: the flag is left out with it and the options end there, so no word
// after a "--" is ever carried. A flag written --flag=value is kept whole,
// and a bundle of short flags such as -nname is kept or left out whole.
//
// Remote Control is not decided here. --remote-control and --rc stay as
// they are, with their name, and so does every --settings: the record holds
// the arguments from before sec-rc's guard (C1), and the launch path decides
// both again for the account the session lands on.
//
// dropped is how many of the person's words were left out: positionals, the
// words after "--", and the word after an unknown flag. It is only for a log
// to count, since the words themselves may carry anything. The caller's
// slice is left as it was.
func ResumeArgs(stored []string, conversation string) (args []string, dropped int) {
	args = make([]string, 0, len(stored)+2)
	args = append(args, "--resume", conversation)
	for i := 0; i < len(stored); i++ {
		a := stored[i]
		switch {
		case a == "--":
			return args, dropped + len(stored) - i - 1
		case len(a) < 2 || a[0] != '-':
			dropped++
			continue
		}
		keep, take := true, 0
		if strings.HasPrefix(a, "--") {
			name, _, inline := strings.Cut(a, "=")
			keep = !resumeDrop[name]
			if !inline {
				take = resumeValue(stored, i, name)
			}
		} else {
			// A bundle: each letter a flag, until one that takes a value,
			// which is the rest of the bundle or else the next word.
			for j := 1; j < len(a); j++ {
				flag := "-" + a[j:j+1]
				keep = keep && !resumeDrop[flag]
				if requiredFlags[flag] || optionalFlags[flag] {
					if j+1 == len(a) {
						take = resumeValue(stored, i, flag)
					}
					break
				}
			}
		}
		if take > 0 && stored[i+1] == "--" {
			keep, take = false, 0
		}
		if keep {
			args = append(args, stored[i:i+1+take]...)
		}
		i += take
	}
	return args, dropped
}

// resumeValue is how many of the words after stored[i], the flag given, are
// its value: none when it takes none or none follows, the next one when it
// takes a required value or an optional one the next word can be, and for a
// variadic flag every word after that too, until one that starts with "-".
func resumeValue(stored []string, i int, flag string) int {
	if !valueFlags(flag) || i+1 == len(stored) {
		return 0
	}
	if !requiredFlags[flag] && strings.HasPrefix(stored[i+1], "-") {
		return 0
	}
	n := 1
	if resumeVariadic[flag] {
		for i+1+n < len(stored) && !strings.HasPrefix(stored[i+1+n], "-") {
			n++
		}
	}
	return n
}
