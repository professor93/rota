package main

import (
	"io"
	"strings"
	"testing"
)

// zeroReader answers every read with nothing and no error, as a reader may.
type zeroReader struct{}

func (zeroReader) Read([]byte) (int, error) { return 0, nil }

// confirm reads one line, to its newline or the end of the input, and leaves
// what follows it for whatever reads next; only its first confirmKept bytes
// count, and only y or yes is yes. A reader that gives nothing ends it.
func TestConfirmReadsOneLineAndNoMore(t *testing.T) {
	for _, c := range []struct {
		typed, rest string
		yes         bool
	}{
		{"y\nCODE\n", "CODE\n", true},
		{"  YES \nCODE\n", "CODE\n", true},
		{"yes", "", true},
		{"\nCODE\n", "CODE\n", false},
		{"yesterday\nCODE\n", "CODE\n", false},
		{"n\n", "", false},
		{strings.Repeat("x", 200) + "y\nCODE\n", "CODE\n", false},
		{"yes" + strings.Repeat(" ", 200) + "\nCODE\n", "CODE\n", true},
		{"", "", false},
	} {
		in := strings.NewReader(c.typed)
		var asked strings.Builder
		got := (&cli{in: in, err: &asked}).confirm("go? [y/N] ")
		rest, _ := io.ReadAll(in)
		if got != c.yes || string(rest) != c.rest || asked.String() != "go? [y/N] " {
			t.Errorf("%q: %v, left %q, asked %q", c.typed, got, rest, asked.String())
		}
	}
	if (&cli{in: zeroReader{}, err: io.Discard}).confirm("go? ") {
		t.Fatal("nothing read is no")
	}
}

// --yes after an account id is taken on every platform; where no sealed item
// can exist it changes nothing, and the sign-in begins as ever.
func TestLoginTakesYesEverywhere(t *testing.T) {
	home := seedTwoClaude(t)
	out, errOut, code := call(t, "login", "13", "--yes")
	if code != 0 || !strings.Contains(out, "account 13") || strings.Contains(errOut, "[y/N]") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if id := loginIDFrom(t, out); boundTo(t, home, id) != 13 {
		t.Fatal("not bound")
	}
}
