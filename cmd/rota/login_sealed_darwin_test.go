package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/professor93/rota/internal/claudecode"
)

// sealedKeychain stands in for a keychain whose every item is one Claude Code
// sealed part of its store out of: a pointer, an MCP sign-in, and no login.
// What security is asked to delete is counted; nothing is deleted.
func sealedKeychain(t *testing.T) (deletes *int) {
	t.Helper()
	n := 0
	claudecode.Security = func(_ context.Context, args ...string) ([]byte, int, error) {
		if args[0] == "delete-generic-password" {
			n++
			return nil, 0, nil
		}
		if strings.HasSuffix(args[len(args)-1], "-overflow-a") || strings.HasSuffix(args[len(args)-1], "-overflow-b") {
			return []byte("sealed\n"), 0, nil
		}
		return []byte(`{"mcpOAuth":{"srv":{"accessToken":"mcp-secret"}},"keychainOverflow":{"slot":"a","key":"k3y"}}` + "\n"), 0, nil
	}
	t.Cleanup(claudecode.StandIn)
	return &n
}

func pendingFor(t *testing.T, home string) string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(home, "homes", "pending-for.json"))
	return string(raw)
}

// `rota login <id>` over a sealed keychain item says what goes before anything
// begins. Off a terminal, and with --json, nobody can be asked: it is refused,
// with the cost and how to go ahead, and nothing is parked or deleted. At a
// terminal it asks, and no — the default — changes nothing.
func TestLoginOverASealedItemSaysTheCostFirst(t *testing.T) {
	home := seedTwoClaude(t)
	deletes := sealedKeychain(t)
	for _, args := range [][]string{{"login", "12"}, {"--json", "login", "12"}} {
		out, errOut, code := call(t, args...)
		said := out + errOut // --json says it as the error document, on stdout
		if code != 1 || !strings.Contains(said, "account 12's home in a second, sealed keychain item") ||
			!strings.Contains(said, "MCP server sign-ins and plugin secrets") ||
			!strings.Contains(said, "`rota login 12 --yes` goes ahead") || strings.Contains(said, "Open this") {
			t.Fatalf("%v: refused with the cost and the way ahead: %d %q %q", args, code, out, errOut)
		}
	}
	for _, answer := range []string{"\n", "n\n", "whatever\n", ""} {
		if w := typing(t, answer); answer == "" {
			w.Close() // the input ends with no answer
		}
		out, errOut, code := call(t, "login", "12")
		if code != 1 || !strings.Contains(errOut, "MCP server sign-ins and plugin secrets") ||
			!strings.Contains(errOut, "[y/N]") || !strings.Contains(errOut, "nothing was signed in") || strings.Contains(out, "Open this") {
			t.Fatalf("%q: asked, and no changes nothing: %d %q %q", answer, code, out, errOut)
		}
	}
	if p := parked(t, home); p != "" || *deletes != 0 {
		t.Fatalf("nothing parked or deleted: %s %d", p, *deletes)
	}
}

// Yes at the terminal begins the sign-in on the person's word, and the wait
// that follows takes the code typed after it; the account keeps the word for
// the login it signed in, which is what lets that login go in over the sealed
// item. --yes is the same word given ahead, off a terminal too.
func TestLoginOverASealedItemGoesAheadOnTheWord(t *testing.T) {
	home := seedTwoClaude(t)
	sealedKeychain(t)
	approvalsByCode(t, known)

	out, errOut, code := call(t, "login", "13", "--yes")
	if code != 0 || strings.Contains(errOut, "[y/N]") {
		t.Fatalf("--yes asks nothing: %d %q %q", code, out, errOut)
	}
	id := loginIDFrom(t, out)
	if boundTo(t, home, id) != 13 || !strings.Contains(pendingFor(t, home), `"letSealedGo": true`) {
		t.Fatalf("begun on the word: %s", pendingFor(t, home))
	}
	if out, errOut, code := call(t, "login", id, "AS13"); code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if b := readAccounts(t, home).Accounts[1]; b.Extra["sealed_agreed"] == "" || b.Extra["sealed_agreed"] != b.Extra["signed_in"] {
		t.Fatalf("finished on the word: %+v", b.Extra)
	}

	typing(t, "y\nAS12\n")
	out, errOut, code = call(t, "login", "12")
	if code != 0 || !strings.Contains(out, "Refreshed claude account 12") || !strings.Contains(errOut, "[y/N]") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	a := readAccounts(t, home).Accounts[0]
	if a.ID != 12 || a.Extra["sealed_agreed"] == "" || a.Extra["sealed_agreed"] != a.Extra["signed_in"] {
		t.Fatalf("the word is kept with the sign-in: %+v", a.Extra)
	}
}
