package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pageCSS is api/assets/page.css, found by walking up from this package to
// the folder that holds go.work.
func pageCSS(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			break
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatal("no go.work above the tui package")
		}
		dir = up
	}
	raw, err := os.ReadFile(filepath.Join(dir, "api", "assets", "page.css"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// pageProps is every custom property that the rules with exactly this
// selector declare in css, inside an @media block or not.
func pageProps(css, selector string) map[string]string {
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	props := map[string]string{}
	decl := regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+)`)
	for _, m := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		if strings.TrimSpace(m[1]) != selector {
			continue
		}
		for _, d := range decl.FindAllStringSubmatch(m[2], -1) {
			props[d[1]] = strings.TrimSpace(d[2])
		}
	}
	return props
}

func TestThePageWearsTheTUIsColours(t *testing.T) {
	css := pageCSS(t)
	hex := regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	// The colours the TUI draws too. The page's backgrounds, text and fills
	// are its own and are not held to anything here.
	keys := []string{"muted", "line", "accent", "bad", "warn", "ok"}
	for _, dark := range []bool{false, true} {
		pal := Palette(dark)
		var have []string
		for k := range pal {
			have = append(have, k)
		}
		slices.Sort(have)
		want := slices.Clone(keys)
		slices.Sort(want)
		if !slices.Equal(have, want) {
			t.Errorf("Palette(%v) has the keys %v, want %v", dark, have, want)
		}
		// The light colours are the plain :root; the dark ones are in both
		// places a page can be dark: the system's choice and the toggle's.
		places := []string{`:root`}
		if dark {
			places = []string{`:root[data-theme="dark"]`, `:root:not([data-theme="light"])`}
		}
		for _, sel := range places {
			props := pageProps(css, sel)
			for _, k := range keys {
				tui := pal[k]
				if !hex.MatchString(tui) {
					t.Errorf("Palette(%v)[%q] is %q, not #rrggbb", dark, k, tui)
					continue
				}
				page, ok := props["--"+k]
				switch {
				case !ok:
					t.Errorf("page.css %s has no --%s; the TUI draws it %s", sel, k, tui)
				case !hex.MatchString(page):
					t.Errorf("page.css %s --%s is %q, not #rrggbb; the TUI draws it %s", sel, k, page, tui)
				case !strings.EqualFold(page, tui):
					t.Errorf("page.css %s --%s is %s; the TUI draws it %s", sel, k, page, tui)
				}
			}
		}
	}
}
