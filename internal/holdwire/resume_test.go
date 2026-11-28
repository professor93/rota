package holdwire

import (
	"context"
	"slices"
	"strings"
	"testing"

	rota "github.com/professor93/rota/lib"
)

// Resume and Move rebuild a claude session's saved arguments: the
// conversation they land on first, then the flags Claude Code's tables know,
// less a prompt, which would run its task again, less whatever picked the
// old conversation, a worktree or other work, and less what rota cannot read.
func TestResumeArgsNeverReplayAPrompt(t *testing.T) {
	for _, c := range []struct {
		in, want []string
		dropped  int
	}{
		{[]string{"--model", "opus", "fix the bug"}, []string{"--resume", "c1", "--model", "opus"}, 1},
		{[]string{"--permission-mode", "plan", "--", "do x", "y"}, []string{"--resume", "c1", "--permission-mode", "plan"}, 2},
		{[]string{"--worktree", "wt1", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"-w"}, []string{"--resume", "c1"}, 0},
		{[]string{"--resume", "old", "-c", "--session-id", "x", "--fork-session", "--from-pr", "12", "--model", "m"},
			[]string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--add-dir", "a", "b", "--model", "m"}, []string{"--resume", "c1", "--add-dir", "a", "b", "--model", "m"}, 0},
		{[]string{"--append-system-prompt", "-x", "--model", "m"},
			[]string{"--resume", "c1", "--append-system-prompt", "-x", "--model", "m"}, 0},
		// An unknown flag goes with the word after it (the coordinator's
		// allowlist ruling, over the plan's row, which kept the flag).
		{[]string{"--frobnicate", "hello"}, []string{"--resume", "c1"}, 2},
		{[]string{"-p", "hi"}, []string{"--resume", "c1"}, 1},
		{[]string{"--model=opus", "prompt"}, []string{"--resume", "c1", "--model=opus"}, 1},
		{[]string{"remote-control"}, []string{"--resume", "c1"}, 1},
		{[]string{}, []string{"--resume", "c1"}, 0},
		// The inline and bundled spellings of what is dropped, a bare
		// --resume before a flag, and a variadic flag that ends at the next
		// flag or in its "=" form.
		{[]string{"--resume=old", "--worktree=wt", "--print", "--continue", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--resume", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"-cp", "-rold", "-wn", "x", "-nname"}, []string{"--resume", "c1", "-nname"}, 1},
		{[]string{"--add-dir=a", "b", "--tools", "Bash", "Edit", "-p", "go"}, []string{"--resume", "c1", "--add-dir=a", "--tools", "Bash", "Edit"}, 2},
		{[]string{"--debug", "api", "--verbose"}, []string{"--resume", "c1", "--debug", "--verbose"}, 1},
		{[]string{"--model"}, []string{"--resume", "c1", "--model"}, 0},
		{[]string{"--model", "--", "x"}, []string{"--resume", "c1"}, 1},
		{[]string{"-"}, []string{"--resume", "c1"}, 1},
		// --plugin-dir and --plugin-url take one value each (I-1), and
		// Claude Code's own variadic flags take every word up to a flag.
		{[]string{"--plugin-dir", "./p", "review this PR"}, []string{"--resume", "c1", "--plugin-dir", "./p"}, 1},
		{[]string{"--plugin-url", "https://x/p.zip", "fix the bug", "--model", "opus"},
			[]string{"--resume", "c1", "--plugin-url", "https://x/p.zip", "--model", "opus"}, 1},
		{[]string{"--file", "f1:a", "f2:b", "--channels", "s1", "s2"}, []string{"--resume", "c1", "--file", "f1:a", "f2:b", "--channels", "s1", "s2"}, 0},
		// A value flag newer than 2.1.322 keeps its value; one rota does not
		// know at all is dropped with the word after it, so nothing shifts
		// (I-2).
		{[]string{"--environment", "env_1", "--metadata", "team=a", "--append-system-prompt", "Be terse"},
			[]string{"--resume", "c1", "--environment", "env_1", "--metadata", "team=a", "--append-system-prompt", "Be terse"}, 0},
		{[]string{"--newflag", "v", "--append-system-prompt", "Be terse"}, []string{"--resume", "c1", "--append-system-prompt", "Be terse"}, 2},
		{[]string{"--newflag", "--verbose", "-x", "y", "-vq"}, []string{"--resume", "c1", "--verbose"}, 4},
		{[]string{"--verbose=yes", "--dangerously-skip-permissions", "fix it"}, []string{"--resume", "c1", "--dangerously-skip-permissions"}, 2},
		// What starts other work, or runs or puts back what was asked (I-3, N-2).
		{[]string{"--cloud", "migrate the schema", "--remote", "x", "--teleport", "s1", "--rewind-files", "msg_1", "--model", "m"},
			[]string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--exec", "make test", "-m", "ls", "--prefill", "rm it", "--reply-on-resume", "--deep-link-repo", "o/r"},
			[]string{"--resume", "c1"}, 0},
		{[]string{"--prefill-b64", "cm0gaXQ=", "--handle-uri", "claude://x", "--deep-link-origin", "--model", "m"},
			[]string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--deep-link-last-fetch", "1", "--deep-link-cwd-b64", "L3c="}, []string{"--resume", "c1"}, 0},
		// What makes the resumed terminal return at once.
		{[]string{"--bg", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--background", "--init-only", "--desktop", "--routine", "nightly", "--effort", "high"},
			[]string{"--resume", "c1", "--effort", "high"}, 0},
		{[]string{"--routine=nightly"}, []string{"--resume", "c1"}, 0},
		// --tmux needs the worktree, which is never carried (M-3).
		{[]string{"--tmux", "-w", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--tmux=classic", "--worktree", "w"}, []string{"--resume", "c1"}, 0},
	} {
		in := slices.Clone(c.in)
		got, dropped := ResumeArgs(in, "c1")
		if !slices.Equal(got, c.want) || dropped != c.dropped {
			t.Errorf("ResumeArgs(%q) = %q, %d dropped; want %q, %d", c.in, got, dropped, c.want, c.dropped)
		}
		if !slices.Equal(in, c.in) {
			t.Errorf("ResumeArgs(%q) changed the caller's slice to %q", c.in, in)
		}
	}
}

// Remote Control is decided by the launch path for the account a session
// lands on, so its flags and every --settings stay as the record has them.
func TestResumeArgsLeaveRemoteControlToTheLaunch(t *testing.T) {
	for _, in := range [][]string{
		{"--remote-control"},
		{"--rc", "desk", "--name", "api"},
		{"--settings", `{"remoteControlAtStartup":true}`},
		{"--settings", "./s.json"},
	} {
		want := append([]string{"--resume", "c1"}, in...)
		if got, dropped := ResumeArgs(in, "c1"); !slices.Equal(got, want) || dropped != 0 {
			t.Errorf("ResumeArgs(%q) = %q, %d dropped; want %q, 0", in, got, dropped, want)
		}
	}
}

// The conversation lands on the command line as its own word, so only one
// shaped like Claude Code's session ids is taken; any other makes ResumeArgs
// answer nil, which the caller refuses (M-1).
func TestResumeArgsRefuseAConversationThatIsNotAnID(t *testing.T) {
	for _, c := range []string{"", "--rc", "--", "-x", "-0", "a b", "--settings={}", "conv/1", "Ünï", strings.Repeat("a", 65)} {
		if got, dropped := ResumeArgs([]string{"--model", "m", "go"}, c); got != nil || dropped != 0 {
			t.Errorf("ResumeArgs(…, %q) = %q, %d; want nil, 0", c, got, dropped)
		}
	}
	for _, c := range []string{"c1", "0f8e4c2a-1b3d-4e5f-9a7b-6c5d4e3f2a1b", "ABCDEF-0123"} {
		if got, _ := ResumeArgs(nil, c); !slices.Equal(got, []string{"--resume", c}) {
			t.Errorf("ResumeArgs(nil, %q) = %q", c, got)
		}
	}
}

// Every flag Resume leaves out is one Claude Code's tables know, so its
// value goes with it rather than staying behind as a prompt.
func TestResumeDropsOnlyFlagsItCanRead(t *testing.T) {
	for f := range resumeDrop {
		if !resumeBoolean[f] && !resumeRequires(f) && !resumeOptional(f) {
			t.Errorf("%s is dropped but its arity is unknown", f)
		}
	}
	for f := range resumeVariadic {
		if !resumeRequires(f) {
			t.Errorf("%s is variadic but takes no required value", f)
		}
	}
}

// What a move between organizations costs is said in the plan's words.
func TestMoveThinkingNamesTheModels(t *testing.T) {
	const want = "Claude Code keeps Claude's earlier thinking to the organization it was written in with Sonnet 5.5, Haiku 5.5 and Fable 5.2, not with Opus 5.5, so with those models that thinking is not used there, and Claude Code says the next responses may be slower and use more tokens."
	if MoveThinking != want {
		t.Errorf("MoveThinking = %q\nwant %q", MoveThinking, want)
	}
	for _, s := range []string{"Sonnet 5.5", "Haiku 5.5", "Fable 5.2", "not with Opus 5.5", "slower and use more tokens"} {
		if !strings.Contains(MoveThinking, s) {
			t.Errorf("MoveThinking does not say %q", s)
		}
	}
}

// commanderOperands reads args as Claude Code's parser does, by the tables
// ResumeArgs uses, and answers the operands it would see, and the first
// flag it would not know.
func commanderOperands(args []string) (operands []string, unknown string) {
	maybeOption := func(s string) bool { return len(s) > 1 && s[0] == '-' }
	variadic := false
	take := func(i int, flag string) int {
		variadic = false
		switch {
		case resumeRequires(flag):
			if i+1 < len(args) {
				i++
			}
		case optionalFlags[flag]:
			if i+1 < len(args) && !maybeOption(args[i+1]) {
				i++
			}
		default:
			return i
		}
		variadic = resumeVariadic[flag]
		return i
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(operands, args[i+1:]...), unknown
		}
		if variadic && !maybeOption(a) {
			continue
		}
		variadic = false
		switch {
		case !maybeOption(a):
			operands = append(operands, a)
		case resumeBoolean[a]:
		case strings.HasPrefix(a, "--"):
			name, _, inline := strings.Cut(a, "=")
			if !resumeRequires(name) && !optionalFlags[name] && (inline || !resumeBoolean[name]) && unknown == "" {
				unknown = a
			}
			if !inline {
				i = take(i, name)
			}
		default:
			for j := 1; j < len(a); j++ {
				f := "-" + a[j:j+1]
				if resumeRequires(f) || optionalFlags[f] {
					if j+1 == len(a) {
						i = take(i, f)
					}
					break
				}
				if !resumeBoolean[f] && unknown == "" {
					unknown = a
				}
			}
		}
	}
	return operands, unknown
}

// No arguments make ResumeArgs panic. Its answer starts on the conversation,
// carries nothing from after the first "--", nothing out of order and
// nothing Resume drops, and only ever adds the two words that name the
// conversation. Read as Claude Code reads it, it has no operand, which a
// prompt would be, and no flag Claude Code's tables lack. Rebuilt again, it
// is the same.
func FuzzResumeArgs(f *testing.F) {
	for _, s := range []string{
		"--model\x00opus\x00fix the bug",
		"--permission-mode\x00plan\x00--\x00do x\x00y",
		"--add-dir\x00a\x00b\x00--model\x00m",
		"-cp\x00-rold\x00-wn\x00x",
		"--model\x00--\x00--verbose",
		"--append-system-prompt\x00-x",
		"-nfoo\x00bar",
		"--plugin-dir\x00p\x00review this PR",
		"--newflag\x00v\x00--settings\x00{}",
		"--rc\x00desk\x00x",
		"--debug\x00api",
		"--worktree\x00-1",
		"-",
		"",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, joined string) {
		stored := strings.Split(joined, "\x00")
		got, dropped := ResumeArgs(stored, "c1")
		if len(got) < 2 || got[0] != "--resume" || got[1] != "c1" {
			t.Fatalf("ResumeArgs(%q) = %q, which does not start with --resume c1", stored, got)
		}
		if len(got) > len(stored)+2 {
			t.Fatalf("ResumeArgs(%q) = %q, longer than the stored arguments and two", stored, got)
		}
		if dropped < 0 || dropped > len(stored) {
			t.Fatalf("ResumeArgs(%q) dropped %d", stored, dropped)
		}
		before := stored
		if i := slices.Index(stored, "--"); i >= 0 {
			before = stored[:i]
		}
		rest := got[2:]
		for _, w := range before {
			if len(rest) > 0 && rest[0] == w {
				rest = rest[1:]
			}
		}
		if len(rest) > 0 {
			t.Fatalf("ResumeArgs(%q) = %q, which carries %q from after a \"--\" or out of order", stored, got, rest)
		}
		if ops, unknown := commanderOperands(got); len(ops) != 0 || unknown != "" {
			t.Fatalf("ResumeArgs(%q) = %q, read with operands %q and unknown flag %q", stored, got, ops, unknown)
		}
		for _, w := range got[2:] {
			name, _, _ := strings.Cut(w, "=")
			if strings.HasPrefix(w, "--") && resumeDrop[name] {
				t.Fatalf("ResumeArgs(%q) = %q carries %q", stored, got, w)
			}
		}
		again, d := ResumeArgs(got[2:], "c1")
		if !slices.Equal(again, got) || d != 0 {
			t.Fatalf("ResumeArgs(%q) = %q, but rebuilt again it is %q with %d dropped", stored, got, again, d)
		}
	})
}

// claudeFlavored is a registered provider of its own name that drives Claude
// Code.
type claudeFlavored struct{}

func (claudeFlavored) Name() string { return "t-holdwire-claude" }
func (claudeFlavored) Begin(context.Context) (string, map[string]string, error) {
	return "", nil, nil
}
func (claudeFlavored) Complete(context.Context, string, map[string]string) (*rota.Token, error) {
	return nil, nil
}
func (claudeFlavored) Launch(*rota.Account, string) (*rota.Command, error) { return nil, nil }
func (claudeFlavored) Flavor() string                                      { return "claude" }

func init() { rota.Register(claudeFlavored{}) }

// Resume and Move take up a claude account's session that stopped, whether
// it ended or was interrupted, on a conversation its record knows; nothing
// else. Each row changes one thing from a resumable record.
func TestResumableMeansStoppedOnAKnownConversation(t *testing.T) {
	meta := func(change func(*Meta)) *Meta {
		code := 0
		m := &Meta{Kind: KindAccount, Account: 1, Provider: "claude", Conversation: "c1", Exit: &code}
		if change != nil {
			change(m)
		}
		return m
	}
	for _, c := range []struct {
		what string
		r    Record
		want bool
	}{
		{"ended with a conversation", Record{State: StateEnded, Meta: meta(nil)}, true},
		{"interrupted with one", Record{State: StateInterrupted, Meta: meta(func(m *Meta) { m.Exit = nil })}, true},
		{"a provider of another name that drives Claude Code",
			Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Provider = "t-holdwire-claude" })}, true},
		{"live", Record{State: StateLive, Meta: meta(nil)}, false},
		{"unreadable", Record{State: StateUnreadable, Meta: meta(nil)}, false},
		{"broken", Record{State: StateBroken, Meta: meta(nil)}, false},
		{"broken, with no record", Record{State: StateBroken}, false},
		{"codex with a conversation", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Provider = "codex" })}, false},
		{"a shell", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Kind = KindShell })}, false},
		{"claude with none", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Conversation = "" })}, false},
		// A session whose conversation ran or lives elsewhere.
		{"a cloud session", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--model", "m", "--cloud", "migrate"} })}, false},
		{"a bare --cloud", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--cloud"} })}, false},
		{"--remote", Record{State: StateInterrupted, Meta: meta(func(m *Meta) { m.Args = []string{"--remote=x"} })}, false},
		{"a teleport session", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--teleport", "s1"} })}, false},
		{"--cloud before another flag", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--cloud", "x", "--model", "m"} })}, false},
		// A conversation ResumeArgs would refuse.
		{"a conversation that is not an id", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Conversation = "conv-1" })}, false},
		{"a conversation that reads as a flag", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Conversation = "--rc" })}, false},
		// The same words where they are not flags, and flags that stay.
		{"--cloud as a value", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--append-system-prompt", "--cloud"} })}, true},
		{"--teleport after --", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--", "--teleport", "s1"} })}, true},
		{"--environment and --pool", Record{State: StateEnded, Meta: meta(func(m *Meta) { m.Args = []string{"--environment", "e1", "--pool", "p1"} })}, true},
	} {
		if got := c.r.Resumable(); got != c.want {
			t.Errorf("%s: resumable %v; want %v", c.what, got, c.want)
		}
	}
}

// Arguments that pick a conversation are found wherever Claude Code would
// read one as a flag, and named: alone, as --flag=value, inside a bundle of
// short flags, and the flags that start a session elsewhere; never in
// another flag's value or after "--". A bundle with a letter rota does not
// know is taken to pick one when it holds a c or an r.
func TestPicksConversationReadsFlagsAsClaudeCodeDoes(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-c"}, "-c"},
		{[]string{"--continue"}, "--continue"},
		{[]string{"-r"}, "-r"},
		{[]string{"--resume", "x"}, "--resume"},
		{[]string{"--resume=x"}, "--resume"},
		{[]string{"-rx"}, "-r"},
		{[]string{"--session-id", "x"}, "--session-id"},
		{[]string{"--fork-session"}, "--fork-session"},
		{[]string{"--from-pr", "7"}, "--from-pr"},
		{[]string{"-pc"}, "-c"},
		{[]string{"-pr", "other"}, "-r"},
		{[]string{"-prother"}, "-r"},
		{[]string{"--teleport"}, "--teleport"},
		{[]string{"--teleport", "x"}, "--teleport"},
		{[]string{"--cloud", "task"}, "--cloud"},
		{[]string{"--remote", "task"}, "--remote"},
		{[]string{"--model", "opus", "-c"}, "-c"},
		{[]string{"-xc"}, "-xc"},
		{[]string{"-pxc"}, "-pxc"},
		{[]string{"-yc"}, "-yc"},
		{[]string{"-xr", "id"}, "-xr"},
		{nil, ""},
		{[]string{"--model", "opus"}, ""},
		{[]string{"--append-system-prompt", "-c is a flag"}, ""},
		{[]string{"--model", "-rfoo"}, ""},
		{[]string{"--", "-c"}, ""},
		{[]string{"-p", "fix it"}, ""},
		{[]string{"-c is cool"}, ""},
		{[]string{"-xy"}, ""},
	} {
		if got := PicksConversation(c.args); got != c.want {
			t.Errorf("%q: picks a conversation with %q, want %q", c.args, got, c.want)
		}
	}
}

// The conversation arguments name by its id is read where PicksConversation
// finds the flag, in lower case; arguments that pick one without naming it,
// a fork with no --session-id of its own, or a value that is not a session
// id name none.
func TestNamedConversationReadsTheIdTheArgumentsGive(t *testing.T) {
	const id = "0b5c7f1e-6a2d-4e8b-9c3f-2d1a7e6b5c4d"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--resume", id}, id},
		{[]string{"--resume=" + id}, id},
		{[]string{"-r", id}, id},
		{[]string{"-r" + id}, id},
		{[]string{"-pr", id}, id},
		{[]string{"-pr" + id}, id},
		{[]string{"--session-id", id}, id},
		{[]string{"--model", "opus", "--resume", strings.ToUpper(id)}, id},
		{[]string{"--resume", id, "--fork-session"}, ""},
		{[]string{"--fork-session", "-r", id}, ""},
		{[]string{"-c"}, ""},
		{[]string{"--continue"}, ""},
		{[]string{"--resume"}, ""},
		{[]string{"-r", "--model", "opus"}, ""},
		{[]string{"--resume", "not-an-id!"}, ""},
		{[]string{"--from-pr", "7"}, ""},
		{[]string{"--append-system-prompt", "--resume " + id}, ""},
		{[]string{"--", "--resume", id}, ""},
		{[]string{"-xr", id}, ""},
		{nil, ""},
	} {
		if got, other := NamedConversation(c.args); got != c.want || other != "" {
			t.Errorf("%q: names %q and %q, want %q alone", c.args, got, other, c.want)
		}
	}
}

// Arguments that name two different conversations say both, in the order
// given, however each is written; the same id twice, in any case, is one.
// A fork names only its own --session-id, the new conversation it writes,
// never the one it resumes.
func TestNamedConversationSaysASecondOne(t *testing.T) {
	const a, b = "0b5c7f1e-6a2d-4e8b-9c3f-2d1a7e6b5c4d", "c0ffee11-6a2d-4e8b-9c3f-2d1a7e6b5c4d"
	for _, c := range []struct {
		args        []string
		conv, other string
	}{
		{[]string{"--resume", a, "--resume", b}, a, b},
		{[]string{"--resume", a, "--session-id", b}, a, b},
		{[]string{"--session-id", b, "-r", a}, b, a},
		{[]string{"-pr" + a, "--resume=" + b}, a, b},
		{[]string{"-r", a, "-pr", b, "--session-id", a}, a, b},
		{[]string{"--resume", a, "--resume", a}, a, ""},
		{[]string{"--resume", a, "--session-id", strings.ToUpper(a)}, a, ""},
		{[]string{"--resume", a, "--fork-session", "--session-id", b}, b, ""},
		{[]string{"--session-id=" + b, "-r", a, "--fork-session"}, b, ""},
		{[]string{"--fork-session", "--session-id", b, "--session-id", a}, b, a},
		{[]string{"--fork-session", "--session-id", b, "--resume", a, "--session-id", strings.ToUpper(b)}, b, ""},
		{[]string{"--resume", a, "--", "--resume", b}, a, ""},
	} {
		if conv, other := NamedConversation(c.args); conv != c.conv || other != c.other {
			t.Errorf("%q: names %q and %q, want %q and %q", c.args, conv, other, c.conv, c.other)
		}
	}
}
