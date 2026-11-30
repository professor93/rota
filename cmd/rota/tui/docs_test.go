package tui

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
)

// docsHelp is the help key of every enabled binding in v, a struct of
// bindings as a function whose name ends in Keys makes it, or a slice of
// them.
func docsHelp(v any) []string {
	var out []string
	add := func(b key.Binding) {
		if k := b.Help().Key; b.Enabled() && k != "" {
			out = append(out, k)
		}
	}
	switch v := v.(type) {
	case []key.Binding:
		for _, b := range v {
			add(b)
		}
		return out
	}
	rv := reflect.ValueOf(v)
	for i := range rv.NumField() {
		if b, ok := rv.Field(i).Interface().(key.Binding); ok {
			add(b)
		}
	}
	return out
}

// docsSection is the section of docs/reference.md headed title, up to the
// next heading of its level or above.
func docsSection(t *testing.T, title string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "reference.md"))
	if errors.Is(err, fs.ErrNotExist) {
		// The manual is the repository's, not the module's: a test of the
		// module from the module cache has none beside it.
		t.Skip("docs/reference.md is not here; this test needs the repository checkout")
	}
	if err != nil {
		t.Fatal(err)
	}
	// A checkout on Windows ends the manual's lines in CRLF.
	raw = []byte(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	head := "### " + title + "\n"
	_, rest, ok := strings.Cut(string(raw), "\n"+head)
	if !ok {
		t.Fatalf("docs/reference.md has no section %q", strings.TrimSpace(head))
	}
	for _, next := range []string{"\n### ", "\n## "} {
		if i := strings.Index(rest, next); i >= 0 {
			rest = rest[:i]
		}
	}
	return rest
}

// The manual's TUI section names every key the TUI offers, as its help
// names it, in backquotes: the keys of every registered tab as each offers
// them to the control role, and every binding of every overlay, step and
// the shell, from the functions that make them. key.Binding is the one
// source, so a key added or renamed there and not in the manual fails here.
func TestReferenceDocumentsEveryKey(t *testing.T) {
	section := docsSection(t, "The TUI")
	m := shellModel(t, &fakeBackend{}, &fakeTicks{clock: accountsNow})
	shellStart(t, m)
	if len(m.tabs) == 0 {
		t.Fatal("no tab is registered")
	}
	var keys []string
	for _, tb := range m.tabs {
		keys = append(keys, docsHelp(tb.Keys())...)
	}
	// Every function of the package whose name ends in Keys makes bindings
	// (TestKeysComeOnlyFromBindings), and belongs in this list.
	for _, bs := range []any{
		newGlobalKeys(), modelKeys(), chromeKeys(),
		accountsKeys(), accountsActKeys(), askBaseKeys(),
		editFormKeys(), editAskKeys("yes", "no"),
		loginKeys(), loginStepKeys(), loginWaitKeys(), loginPageKeys(),
		sessionsTabKeys(), sessionsFilterKeys(), sessionsNewKeys(), sessionsMoveKeys(),
		servicesTabKeys(), servicesInviteKeys(),
	} {
		keys = append(keys, docsHelp(bs)...)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, k := range keys {
		if !strings.Contains(section, "`"+k+"`") {
			t.Errorf("the TUI section of docs/reference.md does not name the key `%s`", k)
		}
	}
	if t.Failed() {
		t.Logf("keys: %q", keys)
	}
}
