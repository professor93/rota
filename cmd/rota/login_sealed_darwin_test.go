package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/professor93/rota/cmd/rota/loginpage"
	"github.com/professor93/rota/internal/claudecode"
	"github.com/professor93/rota/store"
)

// The question waits with the store let go: another rota opens it meanwhile.
func TestTheStoreIsFreeWhileTheSealedQuestionWaits(t *testing.T) {
	home := seedTwoClaude(t)
	sealedKeychain(t)
	finds := make(chan struct{}, 64)
	inner := claudecode.Security
	claudecode.Security = func(ctx context.Context, args ...string) ([]byte, int, error) {
		if args[0] == "find-generic-password" {
			select {
			case finds <- struct{}{}:
			default:
			}
		}
		return inner(ctx, args...)
	}
	w := typing(t, "")
	got := callAsync(t, "login", "12")
	select {
	case <-finds:
	case <-time.After(20 * time.Second):
		t.Fatal("the home's item was never read")
	}
	opened := make(chan error, 1)
	go func() {
		other, err := store.Open(home)
		if err == nil {
			other.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the store stayed locked while the question waited")
	}
	if _, err := io.WriteString(w, "n\n"); err != nil {
		t.Fatal(err)
	}
	if r := result(t, got); r.code != 1 || !strings.Contains(r.err, "[y/N]") || !strings.Contains(r.err, "nothing was signed in") {
		t.Fatalf("asked, and no: %d %q %q", r.code, r.out, r.err)
	}
	if p := parked(t, home); p != "" {
		t.Fatalf("nothing parked: %s", p)
	}
}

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

// `rota login <id> --web` at a terminal over a sealed item asks the sealed
// question first, so a no wastes nothing, then where the page listens, and
// each takes its own line: answered as each is asked, or typed ahead at once.
func TestLoginWebOverASealedItemAsksThenOffersWhere(t *testing.T) {
	was := pageChoices
	pageChoices = func() ([]loginpage.Choice, error) {
		return []loginpage.Choice{
			{Addr: "127.0.0.1", Iface: "lo", Who: "only this machine"},
			{Addr: "0.0.0.0", Who: "every interface", Warn: true},
		}, nil
	}
	t.Cleanup(func() { pageChoices = was })
	waitFor := func(t *testing.T, r *webRun, what string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !strings.Contains(r.err.String(), what) {
			if time.Now().After(deadline) {
				t.Fatalf("never asked %q:\n%s\n%s", what, r.out.String(), r.err.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, ahead := range []bool{false, true} {
		t.Run(fmt.Sprintf("ahead=%v", ahead), func(t *testing.T) {
			home := seedTwoClaude(t)
			sealedKeychain(t)
			approvalsByCode(t, known)
			typed := ""
			if ahead {
				typed = "y\n1\n"
			}
			w := typing(t, typed)
			r := webCall(t, "login", "12", "--web")
			if !ahead {
				waitFor(t, r, "[y/N] ")
				if strings.Contains(r.err.String(), "Where should") {
					t.Fatalf("the menu before the question:\n%s", r.err.String())
				}
				if _, err := io.WriteString(w, "y\n"); err != nil {
					t.Fatal(err)
				}
				waitFor(t, r, "Choice [1]: ")
				if _, err := io.WriteString(w, "1\n"); err != nil {
					t.Fatal(err)
				}
			}
			u := r.url(t)
			if !strings.HasPrefix(u, "http://127.0.0.1:") {
				t.Fatalf("%s", u)
			}
			if code, body := post(t, u, "AS12"); code != http.StatusOK {
				t.Fatalf("%d %s", code, body)
			}
			got := r.wait(t)
			asked, menu := strings.Index(got.err, "[y/N]"), strings.Index(got.err, "Where should the one-time page listen?")
			if got.code != 0 || asked < 0 || menu < asked || strings.Count(got.err, "Choice [1]: ") != 1 {
				t.Fatalf("%d\n%s\n%s", got.code, got.out, got.err)
			}
			if a := readAccounts(t, home).Accounts[0]; a.ID != 12 || a.Extra["sealed_agreed"] == "" || a.Extra["sealed_agreed"] != a.Extra["signed_in"] {
				t.Fatalf("signed in on the word: %+v", a.Extra)
			}
		})
	}
}

// A no to the sealed question with --web asks nothing more: no menu, and
// nothing parked.
func TestLoginWebOverASealedItemNoAsksNoMore(t *testing.T) {
	was := pageChoices
	pageChoices = func() ([]loginpage.Choice, error) {
		return []loginpage.Choice{{Addr: "127.0.0.1", Iface: "lo", Who: "only this machine"}}, nil
	}
	t.Cleanup(func() { pageChoices = was })
	home := seedTwoClaude(t)
	sealedKeychain(t)
	typing(t, "n\n1\n")
	got := webCall(t, "login", "12", "--web").wait(t)
	if got.code != 1 || !strings.Contains(got.err, "nothing was signed in") || strings.Contains(got.err, "Where should") {
		t.Fatalf("%d\n%s\n%s", got.code, got.out, got.err)
	}
	if p := parked(t, home); p != "" {
		t.Fatalf("nothing parked: %s", p)
	}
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
	for _, c := range []struct {
		what string
		args []string
		set  func(t *testing.T)
	}{
		{"off a terminal", []string{"login", "12"}, func(*testing.T) {}},
		{"--json", []string{"--json", "login", "12"}, func(*testing.T) {}},
		{"--json at a terminal", []string{"--json", "login", "12"}, func(t *testing.T) { typing(t, "y\n") }},
		{"its question nowhere a person reads", []string{"login", "12"}, func(t *testing.T) {
			typing(t, "y\n")
			loginTerminal = func(end any) bool { _, ok := end.(*os.File); return ok } // stdin, and not stderr
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			c.set(t)
			out, errOut, code := call(t, c.args...)
			said := out + errOut // --json says it as the error document, on stdout
			if code != 1 || !strings.Contains(said, "account 12's home in a second, sealed keychain item") ||
				!strings.Contains(said, "MCP server sign-ins and plugin secrets") ||
				!strings.Contains(said, "/login inside Claude Code in that home (`rota run 12`, then /login) signs it in again and keeps them") ||
				!strings.Contains(said, "`rota login 12 --yes` goes ahead") || strings.Contains(said, "Open this") ||
				strings.Contains(said, "[y/N]") {
				t.Fatalf("refused with the cost and the ways ahead, asking nothing: %d %q %q", code, out, errOut)
			}
		})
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
	if boundTo(t, home, id) != 13 || !strings.Contains(pendingFor(t, home), `"letSealedGo": "`) {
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
