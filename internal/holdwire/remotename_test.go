package holdwire

import (
	"slices"
	"strings"
	"testing"
)

// A name is a name: up to 64 characters of UTF-8, spaces and all, that does
// not start with "-" and holds no control, format or line-break character. Everything else is
// refused in the one sentence, and a name goes in the flag's own word,
// which AsksRemoteControl reads as asking.
func TestARemoteNameIsOnlyAName(t *testing.T) {
	const want = "remote_control's name is at most 64 characters, does not start with -, and holds no control, format or line-break character"
	if ErrRemoteName.Error() != want {
		t.Fatalf("the sentence is %q, want %q", ErrRemoteName, want)
	}
	for _, name := range []string{"laptop", "my laptop", "a-b", "ümlaut ✅", "no\u00a0break", "wide\u3000space", strings.Repeat("n", 64), strings.Repeat("é", 64)} {
		if err := CheckRemoteName(name); err != nil {
			t.Errorf("%q is refused: %v", name, err)
		}
	}
	for _, name := range []string{
		"-n", "--settings=x", "--", "-",
		"two\nlines", "cr\r", "a\ttab", "nul\x00", "bell\x07", "del\x7f", "c1\u0085",
		"rlo\u202ename", "zero\u200bwidth", "bom\ufeff", "ls\u2028", "ps\u2029", "flag \U0001f3f3\ufe0f\u200d\U0001f308",
		"bad\xffutf8", strings.Repeat("n", 65), strings.Repeat("é", 65),
	} {
		if err := CheckRemoteName(name); err != ErrRemoteName {
			t.Errorf("%q answers %v, want ErrRemoteName", name, err)
		}
	}
	if got := RemoteControlArg(""); got != "--remote-control" {
		t.Errorf("no name is %q", got)
	}
	if got := RemoteControlArg("my laptop"); got != "--remote-control=my laptop" {
		t.Errorf("a name is %q, want one word", got)
	}
	for _, name := range []string{"", "my laptop"} {
		args := []string{"--model", "opus", RemoteControlArg(name)}
		if asks, err := AsksRemoteControl(args, t.TempDir()); !asks || err != nil {
			t.Errorf("%q is not read as asking for Remote Control: %v %v", args, asks, err)
		}
	}
}

// rota's own flag is read back from a session's arguments only as it writes
// it, last and in one word, and only when no other Remote Control is there.
func TestOwnRemoteControlIsOnlyRotasOwnFlag(t *testing.T) {
	for _, c := range []struct {
		args, rest []string
		name       string
	}{
		{[]string{"--remote-control"}, []string{}, ""},
		{[]string{"--model", "opus", "--remote-control=my laptop"}, []string{"--model", "opus"}, "my laptop"},
	} {
		rest, name, ok := OwnRemoteControl(c.args)
		if !ok || name != c.name || !slices.Equal(rest, c.rest) {
			t.Errorf("%q: %q %q %v", c.args, rest, name, ok)
		}
	}
	for _, args := range [][]string{
		nil, {"--model", "opus"}, {"--remote-control", "laptop"}, {"--rc"}, {"--rc=x"},
		{"--remote-control=x", "--rc"}, {"--remote-control", "--remote-control"}, {"--remote-control", "--model", "opus"},
		{"--remote-control="}, {"--remote-control= x"}, {"--remote-control=x "}, {"--remote-control=-x"},
		{"--remote-control=a\nb"}, {"--remote-control=" + strings.Repeat("n", 65)},
	} {
		if rest, name, ok := OwnRemoteControl(args); ok || name != "" || !slices.Equal(rest, args) {
			t.Errorf("%q is read as rota's own: %q %q", args, rest, name)
		}
	}
}
