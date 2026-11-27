package holdwire

import (
	"slices"
	"strings"
	"testing"
)

// Resume and Move rebuild a claude session's saved arguments: the
// conversation they land on first, then everything the person asked of the
// CLI, less a prompt, which would run its task again, and less whatever
// picked the old conversation or a worktree.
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
		{[]string{"--frobnicate", "hello"}, []string{"--resume", "c1", "--frobnicate"}, 1},
		{[]string{"-p", "hi"}, []string{"--resume", "c1"}, 1},
		{[]string{"--model=opus", "prompt"}, []string{"--resume", "c1", "--model=opus"}, 1},
		{[]string{"remote-control"}, []string{"--resume", "c1"}, 1},
		{[]string{}, []string{"--resume", "c1"}, 0},
		// Beyond the plan's table: the inline and bundled spellings of what
		// is dropped, a bare --resume before a flag, and a variadic flag that
		// ends at the next flag or in its "=" form.
		{[]string{"--resume=old", "--worktree=wt", "--print", "--continue", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"--resume", "--model", "m"}, []string{"--resume", "c1", "--model", "m"}, 0},
		{[]string{"-cp", "-rold", "-wn", "x", "-nname"}, []string{"--resume", "c1", "-nname"}, 1},
		{[]string{"--add-dir=a", "b", "--tools", "Bash", "Edit", "-p", "go"}, []string{"--resume", "c1", "--add-dir=a", "--tools", "Bash", "Edit"}, 2},
		{[]string{"--debug", "api", "--verbose"}, []string{"--resume", "c1", "--debug", "--verbose"}, 1},
		{[]string{"--model"}, []string{"--resume", "c1", "--model"}, 0},
		{[]string{"--model", "--", "x"}, []string{"--resume", "c1"}, 1},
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

// What a move between organizations costs is said with the models it
// applies to, and what the person notices.
func TestMoveThinkingNamesTheModels(t *testing.T) {
	for _, s := range []string{"Sonnet 5.5", "Haiku 5.5", "Fable 5.2", "not with Opus 5.5", "slower and use more tokens"} {
		if !strings.Contains(MoveThinking, s) {
			t.Errorf("MoveThinking does not say %q: %q", s, MoveThinking)
		}
	}
}

// No arguments make ResumeArgs panic, its answer always starts on the
// conversation, carries nothing from after the first "--" and only ever
// adds the two words that name the conversation.
func FuzzResumeArgs(f *testing.F) {
	for _, s := range []string{
		"--model\x00opus\x00fix the bug",
		"--permission-mode\x00plan\x00--\x00do x\x00y",
		"--add-dir\x00a\x00b\x00--model\x00m",
		"-cp\x00-rold\x00-wn\x00x",
		"--model\x00--\x00--verbose",
		"--append-system-prompt\x00-x",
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
		// What is carried is a subsequence of what stood before the first "--".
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
	})
}
