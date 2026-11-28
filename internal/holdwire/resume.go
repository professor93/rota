package holdwire

import "strings"

// MoveThinking is what moving a claude conversation to an account in another
// organization costs, said where a move is offered or asked to be confirmed.
const MoveThinking = "Claude Code keeps Claude's earlier thinking to the organization it was written in with Sonnet 5.5, Haiku 5.5 and Fable 5.2, not with Opus 5.5, so with those models that thinking is not used there, and Claude Code says the next responses may be slower and use more tokens."

// What Resume and Move carry over is read by Claude Code 2.1.332's own
// tables, from the text of its binary, which was read and never run: `a`
// (the flags that take a required value), `l` (an optional one), `Yrt` (the
// variadic ones) and `f` (the root program's flags that take none), which
// its early reading of the arguments (mde) walks by. sec-rc's requiredFlags
// and optionalFlags are 2.1.322's `a` and `l`. 2.1.332's `l` is the same, and
// its `a` is the same with the three flags resumeRequired adds. So those two
// stay the one source, and only what is newer is listed here. Re-read the
// tables against each Claude Code release that adds a flag: a flag missing
// from them is left out of a resumed session, which errs on the safe side.
var (
	// resumeRequired are 2.1.332's flags that take a required value and that
	// 2.1.322's requiredFlags lacks.
	resumeRequired = setOf("--initialize-fields", "--lead-verify-key", "--metadata")
	// resumeVariadic are 2.1.332's `Yrt`: flags that take every following
	// word that does not start with "-" as one more value, after their first.
	// Only in their spaced form: --add-dir=a takes no more.
	resumeVariadic = setOf(
		"--allowedTools", "--allowed-tools", "--disallowedTools", "--disallowed-tools", "--tools",
		"--add-dir", "--mcp-config", "--betas", "--file", "--channels", "--dangerously-load-development-channels",
	)
	// resumeBoolean are 2.1.332's `f`: the root program's flags that take no
	// value.
	resumeBoolean = setOf(
		"-d2e", "--debug-to-stderr", "--verbose", "-p", "--print", "--bare", "--safe-mode", "--init",
		"--init-only", "--maintenance", "--include-hook-events", "--include-partial-messages",
		"--forward-subagent-text", "--session-mirror", "--await-claim", "--hold-repository-while-parked",
		"--await-initialize", "--managed-settings-in-initialize", "--dangerously-skip-permissions",
		"--allow-dangerously-skip-permissions", "--replay-user-messages", "--host-auth-is-org-sign-in",
		"--enable-auth-status", "--restricted", "--allow-other-models", "--exclude-dynamic-system-prompt-sections",
		"--include-unsupported-models", "-c", "--continue", "--fork-session", "--deep-link-origin",
		"--no-session-persistence", "--reply-on-resume", "--ide", "--desktop", "--strict-mcp-config",
		"--disable-slash-commands", "--chrome", "--no-chrome", "--tmux", "--enable-auto-mode", "--bg",
		"--background", "--agents-view-if-allowed", "--brief", "--ax-screen-reader", "--plan-mode-required",
		"--hard-fail",
	)
)

// resumeDrop are the known flags that Resume and Move leave out, each with its
// value when it takes one:
//   - what picked the old conversation, forks it or picks another one:
//     --resume, --continue, --session-id, --fork-session, --from-pr and
//     --teleport;
//   - print mode, which would run the session headless and end it, and what
//     makes the resumed terminal return at once: --bg and --background
//     (the session goes on in the background), --init-only (runs the init
//     hooks, then exits), --desktop (hands it to the desktop app) and
//     --routine with its value;
//   - a worktree, which the conversation's own folder decides, and --tmux,
//     which Claude Code refuses without one;
//   - what starts other work, or runs or puts back what the person once
//     asked for: --cloud and its alias --remote (a new cloud session with a
//     task), --exec and -m (a command), --rewind-files (restores the files,
//     then exits), --reply-on-resume (queries at once), and --prefill,
//     --handle-uri and the --deep-link flags (the old prompt back in the
//     input box).
var resumeDrop = setOf(
	"--resume", "-r", "--continue", "-c", "--session-id", "--fork-session", "--from-pr", "--teleport",
	"--print", "-p", "--bg", "--background", "--init-only", "--desktop", "--routine",
	"--worktree", "-w", "--tmux",
	"--cloud", "--remote", "--exec", "-m", "--rewind-files", "--reply-on-resume",
	"--prefill", "--prefill-b64", "--handle-uri", "--deep-link-repo", "--deep-link-last-fetch",
	"--deep-link-cwd-b64", "--deep-link-origin",
)

// resumeRequires reports whether flag takes a required value, and
// resumeOptional whether it takes an optional one: a flag that is in neither
// and not in resumeBoolean is one rota does not know.
func resumeRequires(flag string) bool { return requiredFlags[flag] || resumeRequired[flag] }
func resumeOptional(flag string) bool { return optionalFlags[flag] }

// ResumeArgs is a claude session's saved arguments (StoredArgs) rebuilt for
// Resume and Move: --resume conversation first, then the flags the person
// gave that Claude Code's tables know, with their values, in the order
// given. It carries only what it knows, so it leaves out:
//
//   - positionals, a prompt above all, which would run its task again, and
//     every word after the "--" that ends the options;
//   - a flag rota does not know, together with the word after it when that
//     word does not start with "-", since that may be its value or a prompt
//     and only Claude Code knows which;
//   - the flags in resumeDrop, with their value.
//
// A flag's value is read as Claude Code reads it: a required value is the
// next word whatever it is, an optional one only when it does not start
// with "-". --debug and -d are read as taking none (valueFlags), so the word
// after them is left out as a positional. The one exception to a required
// value is a "--" where it would be: the flag is left out with it and the
// options end there, so no word after a "--" is ever carried. A value flag
// written --flag=value is kept whole, and a bundle of short flags such as
// -nname is kept whole, or left out whole when any of its letters is.
//
// Remote Control is not decided here. --remote-control and --rc stay as
// they are, with their name, and so does every --settings: the record holds
// the arguments from before sec-rc's guard (C1), and the launch path decides
// both again for the account the session lands on.
//
// conversation must look like one of Claude Code's session ids
// (conversationID). When it does not, ResumeArgs answers nil, and the caller
// refuses the resume: an id like "--rc" or "--" would be read as flags.
//
// dropped is how many of the person's words were left out other than the
// flags resumeDrop names and their values: positionals, the words after
// "--", unknown flags and the word after them. It is only for a log to
// count, since the words themselves may carry anything. The caller's slice
// is left as it was.
func ResumeArgs(stored []string, conversation string) (args []string, dropped int) {
	if !conversationID(conversation) {
		return nil, 0
	}
	args = make([]string, 0, len(stored)+2)
	args = append(args, "--resume", conversation)
	dropped = resumeWalk(stored, func(_ string, words []string, keep bool) {
		if keep {
			args = append(args, words...)
		}
	})
	return args, dropped
}

// resumePicks are the flags that pick, continue or fork a conversation, or
// start a session elsewhere instead (resumeElsewhere).
var resumePicks = setOf("--resume", "-r", "--continue", "-c", "--session-id", "--fork-session", "--from-pr",
	"--teleport", "--cloud", "--remote")

// PicksConversation is the flag with which a claude account's arguments
// pick a conversation themselves, or "" when they pick none, read as
// ResumeArgs reads them: a flag of resumePicks in a flag's position, written
// alone, as --flag=value, or inside a bundle of short flags (-pc, -pr <id>,
// -pr<id>), before the "--" that ends the options. A word that is another
// flag's value is not read as a flag, so --append-system-prompt "-c is…"
// picks nothing. A bundle holding a letter rota's tables do not know is read
// as picking one when it holds a c or an r: a short flag a later Claude Code
// adds must not let one through. A new terminal asked to resume a
// conversation is refused arguments that pick one.
func PicksConversation(args []string) (flag string) {
	resumePickWalk(args, func(name, _ string) bool {
		flag = name
		return false
	})
	return flag
}

// NamedConversation is the conversation a claude account's arguments name
// by its id, in lower case, or "" when they name none: the value of
// --resume, -r or --session-id, read as PicksConversation reads them
// (--resume <id>, --resume=<id>, -r <id>, -pr<id>), when it looks like one
// of Claude Code's session ids. A session started with them runs on that
// conversation, so it is claimed as a resume's is. Arguments that pick one
// without naming it (--continue, -c, a bare --resume) cannot be known
// before the CLI says so. --fork-session writes a new conversation and
// leaves the one it resumes alone: the conversation named is then the
// fork's own --session-id, the new one it writes, or none without one.
//
// other is a second, different conversation they name, or "": arguments
// that name two (--resume a --resume b, --resume a --session-id b, or a
// fork given two --session-id) cannot be claimed as one, and are refused.
// The same id twice is one.
func NamedConversation(args []string) (conv, other string) {
	fork := false
	var named, ids []string // every id named; the --session-id ones
	resumePickWalk(args, func(name, value string) bool {
		switch name {
		case "--fork-session":
			fork = true
		case "--resume", "-r", "--session-id":
			if !conversationID(value) {
				break
			}
			id := strings.ToLower(value)
			named = append(named, id)
			if name == "--session-id" {
				ids = append(ids, id)
			}
		}
		return true
	})
	if fork {
		named = ids
	}
	for _, id := range named {
		switch {
		case conv == "":
			conv = id
		case other == "" && id != conv:
			other = id
		}
	}
	return conv, other
}

// resumePickWalk calls pick, in order, for each flag of resumePicks that
// args hold in a flag's position before the "--" that ends the options,
// with its value ("" for none), until pick answers false. A bundle rota's
// tables do not know that holds a c or an r is picked whole, with no value.
func resumePickWalk(args []string, pick func(name, value string) bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return
		case len(a) < 2 || a[0] != '-':
			continue
		}
		known, _, take := resumeFlag(args, i)
		if !known {
			if resumeBundle(a) && strings.ContainsAny(a[1:], "cr") {
				if !pick(a, "") {
					return
				}
				continue
			}
			// As resumeWalk reads it: the word after it may be its value.
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if take > 0 && args[i+1] == "--" {
			take = 0
		}
		next := ""
		if take > 0 {
			next = args[i+1]
		}
		if strings.HasPrefix(a, "--") {
			name, value, inline := strings.Cut(a, "=")
			if !inline {
				value = next
			}
			if resumePicks[name] && !pick(name, value) {
				return
			}
		} else if resumePicks[a] {
			if !pick(a, next) {
				return
			}
		} else {
			// A bundle: its letters up to and including the first that
			// takes a value, the rest being that value.
			for j := 1; j < len(a); j++ {
				flag := "-" + a[j:j+1]
				value := resumeRequires(flag) || resumeOptional(flag)
				if resumePicks[flag] {
					v := ""
					if value {
						if v = a[j+1:]; v == "" {
							v = next
						}
					}
					if !pick(flag, v) {
						return
					}
				}
				if value {
					break
				}
			}
		}
		i += take
	}
}

// resumeBundle reports whether a word is written as a bundle of short
// flags: one "-" and then letters and digits only.
func resumeBundle(a string) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for _, c := range []byte(a[1:]) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// resumeElsewhere are the flags whose session's conversation runs or lives
// somewhere other than this machine: --cloud and its alias --remote (a cloud
// session), and --teleport (a teleport session). A session started with one
// is not Resumable.
var resumeElsewhere = setOf("--cloud", "--remote", "--teleport")

// elsewhere reports whether stored arguments hold, in a flag's position as
// ResumeArgs reads them, a flag of resumeElsewhere.
func elsewhere(stored []string) (found bool) {
	resumeWalk(stored, func(name string, _ []string, _ bool) {
		found = found || resumeElsewhere[name]
	})
	return found
}

// resumeWalk reads stored as ResumeArgs does. It calls flag for each flag
// rota knows that stands in a flag's position, with its name (a bundle of
// short flags is named whole), its words (the flag and its value) and
// whether Resume keeps them. It answers how many of the person's words it
// leaves out, as ResumeArgs counts them.
func resumeWalk(stored []string, flag func(name string, words []string, keep bool)) (dropped int) {
	for i := 0; i < len(stored); i++ {
		a := stored[i]
		switch {
		case a == "--":
			return dropped + len(stored) - i - 1
		case len(a) < 2 || a[0] != '-':
			dropped++
			continue
		}
		known, keep, take := resumeFlag(stored, i)
		if !known {
			// Unknown: it goes, and so does a word after it that could be
			// its value, so that nothing is left for a value flag Claude Code
			// knows and rota does not to take. That word would go as a
			// positional all the same, with the same count; taking it here
			// only says why.
			dropped++
			if i+1 < len(stored) && !strings.HasPrefix(stored[i+1], "-") {
				i++
				dropped++
			}
			continue
		}
		if take > 0 && stored[i+1] == "--" {
			keep, take = false, 0
		}
		name := a
		if strings.HasPrefix(a, "--") {
			name, _, _ = strings.Cut(a, "=")
		}
		flag(name, stored[i:i+1+take], keep)
		i += take
	}
	return dropped
}

// resumeFlag reads the flag at stored[i]: whether rota knows it, whether
// Resume keeps it, and how many words after it are its value.
func resumeFlag(stored []string, i int) (known, keep bool, take int) {
	a := stored[i]
	if resumeBoolean[a] {
		return true, !resumeDrop[a], 0
	}
	if strings.HasPrefix(a, "--") {
		name, _, inline := strings.Cut(a, "=")
		if inline {
			// Only a value flag takes the "=" form; Claude Code refuses
			// --verbose=x as an unknown option. A dropped flag goes whatever
			// it is written as.
			return resumeDrop[name] || resumeRequires(name) || resumeOptional(name), !resumeDrop[name], 0
		}
		if !resumeRequires(name) && !resumeOptional(name) {
			return false, false, 0
		}
		return true, !resumeDrop[name], resumeValue(stored, i, name)
	}
	// A bundle: each letter a flag, until one that takes a value, which is
	// the rest of the bundle or else the next word. Every letter must be
	// known for the bundle to be.
	keep = true
	for j := 1; j < len(a); j++ {
		flag := "-" + a[j:j+1]
		value := resumeRequires(flag) || resumeOptional(flag)
		if !value && !resumeBoolean[flag] {
			return false, false, 0
		}
		keep = keep && !resumeDrop[flag]
		if value {
			if j+1 == len(a) {
				take = resumeValue(stored, i, flag)
			}
			break
		}
	}
	return true, keep, take
}

// resumeValue is how many of the words after stored[i], the flag given, are
// its value: none when it takes none or none follows, the next one when it
// takes a required value or an optional one the next word can be, and for a
// variadic flag every word after that too, until one that starts with "-".
func resumeValue(stored []string, i int, flag string) int {
	required := resumeRequires(flag)
	if (!required && !valueFlags(flag)) || i+1 == len(stored) {
		return 0
	}
	if !required && strings.HasPrefix(stored[i+1], "-") {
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

// conversationID reports whether s can be one of Claude Code's session ids,
// which are UUIDs: hex digits and "-", not starting with "-", at most 64
// characters. Resume and Move refuse any other, since it lands on the
// command line as its own word, where "--rc" or "--" would be read as flags.
func conversationID(s string) bool {
	if s == "" || len(s) > 64 || s[0] == '-' {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') && c != '-' {
			return false
		}
	}
	return true
}
