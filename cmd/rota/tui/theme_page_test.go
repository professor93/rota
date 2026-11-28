package tui

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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

// pageSelector is a selector with its whitespace taken out and its quotes
// made double, so a reformatted page.css still matches.
func pageSelector(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), ""), "'", `"`)
}

// pageProps is every custom property that the rules with this selector
// declare in css, inside an @media block or not, and whether there was such a
// rule at all.
func pageProps(css, selector string) (map[string]string, bool) {
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	props := map[string]string{}
	found := false
	decl := regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+)`)
	for _, m := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		if pageSelector(m[1]) != pageSelector(selector) {
			continue
		}
		found = true
		for _, d := range decl.FindAllStringSubmatch(m[2], -1) {
			props[d[1]] = strings.TrimSpace(d[2])
		}
	}
	return props, found
}

// pagePlaces is where page.css sets a palette: the plain :root for light, and
// for dark both the system's choice and the toggle's.
func pagePlaces(dark bool) []string {
	if dark {
		return []string{`:root[data-theme="dark"]`, `:root:not([data-theme="light"])`}
	}
	return []string{`:root`}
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
		for _, sel := range pagePlaces(dark) {
			props, found := pageProps(css, sel)
			if !found {
				t.Errorf("page.css has no rule with the selector %s, where Palette(%v)'s colours are read", sel, dark)
				continue
			}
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

// pageLuminance is the WCAG relative luminance of #rrggbb.
func pageLuminance(t *testing.T, hex string) float64 {
	t.Helper()
	v, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil || len(hex) != 7 {
		t.Fatalf("%q is not #rrggbb", hex)
	}
	lin := func(c uint64) float64 {
		x := float64(c) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(v>>16&0xff) + 0.7152*lin(v>>8&0xff) + 0.0722*lin(v&0xff)
}

// pageContrast is the WCAG contrast ratio of two #rrggbb colours.
func pageContrast(t *testing.T, a, b string) float64 {
	t.Helper()
	la, lb := pageLuminance(t, a), pageLuminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// The TUI's colours are the page's text colours and its fills are its own, so
// a fill is made lighter or darker until the TUI's text reads on it: at least
// 4.5:1, WCAG AA for the page's small text.
func TestThePagesTextReadsOnItsFills(t *testing.T) {
	css := pageCSS(t)
	texts := []string{"muted", "warn", "ok", "bad", "accent"}
	fills := []string{"bg", "panel", "sunk", "accent-soft", "code"}
	for _, dark := range []bool{false, true} {
		for _, sel := range pagePlaces(dark) {
			props, found := pageProps(css, sel)
			if !found {
				t.Errorf("page.css has no rule with the selector %s", sel)
				continue
			}
			colour := func(k string) (string, bool) {
				v, ok := props["--"+k]
				if !ok {
					t.Errorf("page.css %s has no --%s", sel, k)
				}
				return v, ok
			}
			for _, fill := range fills {
				f, ok := colour(fill)
				if !ok {
					continue
				}
				for _, text := range texts {
					c, ok := colour(text)
					if !ok {
						continue
					}
					if r := pageContrast(t, c, f); r < 4.5 {
						t.Errorf("page.css %s: --%s %s on --%s %s is %.2f:1, under 4.5:1", sel, text, c, fill, f, r)
					}
				}
			}
			fg, ok1 := colour("accent-fg")
			ac, ok2 := colour("accent")
			if ok1 && ok2 {
				if r := pageContrast(t, fg, ac); r < 4.5 {
					t.Errorf("page.css %s: --accent-fg %s on --accent %s is %.2f:1, under 4.5:1", sel, fg, ac, r)
				}
			}
		}
	}
}
