package claudecode

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The item's name is derived the way Claude Code derives it: the prefix and
// the first eight hex digits of the sha256 of the exact directory string.
func TestTheKeychainItemIsNamedForTheExactDirectory(t *testing.T) {
	got, ok := Service("/Users/someone/.rota/homes/claude-3")
	if !ok || got != "Claude Code-credentials-3099409d" {
		t.Fatalf("%q %v", got, ok)
	}
	if other, _ := Service("/Users/someone/.rota/homes/claude-3/"); other == got {
		t.Fatal("the exact string, not a cleaned path: a trailing slash is another item")
	}
	if _, ok := Service("/Users/sömeone/.rota/homes/claude-3"); ok {
		t.Fatal("a path that is not plain ASCII has no name rota can derive without normalising it")
	}
}

// The account is $USER when it is a plain name, and something else when not.
func TestTheKeychainAccountIsThePlainUserName(t *testing.T) {
	t.Setenv("USER", "ann.b-1")
	if Account() != "ann.b-1" {
		t.Fatal(Account())
	}
	t.Setenv("USER", "ann b")
	if a := Account(); a == "ann b" || a == "" {
		t.Fatalf("a name with a space is not used: %q", a)
	}
}

// Reading: exit 0 is the item minus security's one trailing newline, exit
// 44 is no item, anything else is an error. Deleting: 0 and 44 both mean
// gone. Nothing else is ever asked of security.
func TestTheKeychainIsReadAndDeletedAndNothingElse(t *testing.T) {
	var asked [][]string
	reply := func(out string, code int) {
		Security = func(_ context.Context, args ...string) ([]byte, int, error) {
			asked = append(asked, args)
			return []byte(out), code, nil
		}
	}
	t.Cleanup(StandIn)
	t.Setenv("USER", "ann")

	reply("{\"claudeAiOauth\":{}}\n", 0)
	raw, found, err := Read(context.Background(), "svc")
	if err != nil || !found || string(raw) != `{"claudeAiOauth":{}}` {
		t.Fatalf("%q %v %v", raw, found, err)
	}
	if want := []string{"find-generic-password", "-a", "ann", "-w", "-s", "svc"}; !slices.Equal(asked[0], want) {
		t.Fatalf("asked %v", asked[0])
	}
	reply("", Absent)
	if _, found, err := Read(context.Background(), "svc"); found || err != nil {
		t.Fatalf("44 is no item: %v %v", found, err)
	}
	reply("", 1)
	if _, _, err := Read(context.Background(), "svc"); err == nil {
		t.Fatal("any other status is an error")
	}
	for _, code := range []int{0, Absent} {
		reply("", code)
		if err := Delete(context.Background(), "svc"); err != nil {
			t.Fatalf("%d: %v", code, err)
		}
	}
	reply("", 36)
	if err := Delete(context.Background(), "svc"); err == nil {
		t.Fatal("a refusal is an error")
	}
	for _, args := range asked {
		if !strings.HasSuffix(args[0], "-generic-password") || strings.HasPrefix(args[0], "add") {
			t.Fatalf("rota never writes an item: %v", args)
		}
	}
}

// Inside a test binary the real programs never run: the keychain holds no
// item, wherever one exists, and no daemon is stopped.
func TestTheRealRunnersRunNothingInsideATest(t *testing.T) {
	out, code, err := runSecurity(context.Background(), "find-generic-password", "-s", "anything")
	if runtime.GOOS == "darwin" && (err != nil || code != Absent || len(out) != 0) {
		t.Fatalf("an empty keychain: %q %d %v", out, code, err)
	}
	if runtime.GOOS != "darwin" && err == nil {
		t.Fatal("there is no keychain to ask here")
	}
	if err := runDaemonStop(context.Background(), t.TempDir(), nil); !errors.Is(err, errInTest) {
		t.Fatalf("claude must not run from a test: %v", err)
	}
}

// A sealed item goes the way Claude Code's own delete takes it: the item, then
// -overflow-a, then -overflow-b. A slot that is not there is fine; an item that
// will not go stops it there, and a slot that will not go is said as one, after
// every slot was tried.
func TestASealedItemGoesWithBothOverflowSlots(t *testing.T) {
	t.Cleanup(StandIn)
	t.Setenv("USER", "ann")
	var asked []string
	codes := map[string]int{}
	Security = func(_ context.Context, args ...string) ([]byte, int, error) {
		svc := args[len(args)-1]
		asked = append(asked, args[0]+" "+svc)
		return nil, codes[svc], nil
	}
	if got := Overflow("svc"); got != [2]string{"svc-overflow-a", "svc-overflow-b"} {
		t.Fatal(got)
	}
	want := []string{"delete-generic-password svc", "delete-generic-password svc-overflow-a", "delete-generic-password svc-overflow-b"}

	codes["svc-overflow-a"], codes["svc-overflow-b"] = Absent, 0
	if err := DeleteSealed(context.Background(), "svc"); err != nil || !slices.Equal(asked, want) {
		t.Fatalf("%v %v", err, asked)
	}

	asked, codes = nil, map[string]int{"svc": 36}
	if err := DeleteSealed(context.Background(), "svc"); err == nil || len(asked) != 1 {
		t.Fatalf("an item that will not go stops it: %v %v", err, asked)
	}

	asked, codes = nil, map[string]int{"svc-overflow-a": 36}
	err := DeleteSealed(context.Background(), "svc")
	var left *OverflowError
	if !errors.As(err, &left) || left.Service != "svc-overflow-a" || !slices.Equal(asked, want) {
		t.Fatalf("every slot is tried, and the one left is named: %v %v", err, asked)
	}

	asked, codes = nil, map[string]int{"svc-overflow-a": 36, "svc-overflow-b": 36}
	err = DeleteSealed(context.Background(), "svc")
	if !errors.As(err, &left) || !strings.Contains(err.Error(), `"svc-overflow-a"`) ||
		!strings.Contains(err.Error(), `"svc-overflow-b"`) {
		t.Fatalf("both slots left are named: %v", err)
	}
}

// A context says ask, yes or nothing about a sealed item, and the last word
// put on it is the one it says; a refusal reads as the cost and is its kind.
func TestTheWordOnASealedItemRidesTheContext(t *testing.T) {
	ctx := context.Background()
	if ask, yes := SealedWord(ctx); ask || yes {
		t.Fatal("a caller that was never asked says nothing")
	}
	if ask, yes := SealedWord(AskSealed(ctx)); !ask || yes {
		t.Fatal("ask")
	}
	if ask, yes := SealedWord(LetSealedGo(AskSealed(ctx))); ask || !yes {
		t.Fatal("yes, over ask")
	}
	kind := errors.New("kind")
	err := error(&SealedError{Account: 7, Kind: kind})
	if !errors.Is(err, kind) || !strings.Contains(err.Error(), "account 7's home") ||
		!strings.Contains(err.Error(), "MCP server sign-ins and plugin secrets") {
		t.Fatalf("%v", err)
	}
}
