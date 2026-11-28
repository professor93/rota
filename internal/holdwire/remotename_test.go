package holdwire

import (
	"strings"
	"testing"
)

// A name is a name: up to 64 characters of UTF-8, spaces and all, that does
// not start with "-" and holds no control character. Everything else is
// refused in the one sentence, and a name goes in the flag's own word,
// which AsksRemoteControl reads as asking.
func TestARemoteNameIsOnlyAName(t *testing.T) {
	const want = "remote_control's name is at most 64 characters, does not start with -, and holds no control character or line break"
	if ErrRemoteName.Error() != want {
		t.Fatalf("the sentence is %q, want %q", ErrRemoteName, want)
	}
	for _, name := range []string{"laptop", "my laptop", "a-b", "ümlaut ✅", strings.Repeat("n", 64), strings.Repeat("é", 64)} {
		if err := CheckRemoteName(name); err != nil {
			t.Errorf("%q is refused: %v", name, err)
		}
	}
	for _, name := range []string{
		"-n", "--settings=x", "--", "-",
		"two\nlines", "cr\r", "a\ttab", "nul\x00", "bell\x07", "del\x7f", "c1\u0085",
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
