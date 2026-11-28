package tui

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"rsc.io/qr"
)

// qrModules reads rows back into modules, true where a module is light: the
// top and the bottom half of each cell.
func qrModules(t *testing.T, rows []string) [][]bool {
	t.Helper()
	var out [][]bool
	for i, r := range rows {
		top, bottom := []bool{}, []bool{}
		for _, c := range r {
			switch c {
			case '█':
				top, bottom = append(top, true), append(bottom, true)
			case '▀':
				top, bottom = append(top, true), append(bottom, false)
			case '▄':
				top, bottom = append(top, false), append(bottom, true)
			case ' ':
				top, bottom = append(top, false), append(bottom, false)
			default:
				t.Fatalf("row %d holds %q", i, c)
			}
		}
		out = append(out, top, bottom)
	}
	return out
}

func TestTheCodeHasItsQuietZoneAndSize(t *testing.T) {
	text := "https://box:8787/invite/abc"
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		t.Fatal(err)
	}
	rows := qrRows(text)
	side := code.Size + 4
	if len(rows) != (side+1)/2 {
		t.Fatalf("%d rows for a symbol of %d, want %d", len(rows), code.Size, (side+1)/2)
	}
	for i, r := range rows {
		if n := utf8.RuneCountInString(r); n != side {
			t.Errorf("row %d is %d cells wide, want %d", i, n, side)
		}
	}
	// Every module is the symbol's, inside a light border two modules wide;
	// the half cell below the last row is left to the terminal.
	mods := qrModules(t, rows)
	for y := 0; y < len(mods); y++ {
		for x := 0; x < side; x++ {
			want := true
			switch {
			case y >= side:
				want = false
			case x >= 2 && x < side-2 && y >= 2 && y < side-2:
				want = !code.Black(x-2, y-2)
			}
			if mods[y][x] != want {
				t.Fatalf("module (%d, %d) is light=%v, want %v", x, y, mods[y][x], want)
			}
		}
	}
}

func TestTheCodeIsStable(t *testing.T) {
	golden(t, "qr-hello", strings.Join(qrRows("HELLO"), "\n")+"\n")
}

func TestTooLongIsNoCode(t *testing.T) {
	// Version 10 at level M holds 213 bytes, and no more.
	fits := "https://box:8787/invite/" + strings.Repeat("x", 213-24)
	if rows := qrRows(fits); len(rows) != (57+4+1)/2 {
		t.Errorf("213 bytes gave %d rows, want version 10's %d", len(rows), (57+4+1)/2)
	}
	for _, text := range []string{fits + "x", strings.Repeat("x", 4000)} {
		if rows := qrRows(text); rows != nil {
			t.Errorf("%d bytes gave %d rows", len(text), len(rows))
		}
	}
}

// qrAt is where rows stand in view, one under another in one column: the
// line and the column of the first, or ok false where they are not there.
func qrAt(view string, rows []string) (line, col int, ok bool) {
	lines := strings.Split(view, "\n")
	colOf := func(l, r string) int {
		if at := strings.Index(l, r); at >= 0 {
			return textWidth(l[:at])
		}
		return -1
	}
	for i := 0; i+len(rows) <= len(lines); i++ {
		at := colOf(lines[i], rows[0])
		if at < 0 {
			continue
		}
		whole := true
		for j, r := range rows {
			whole = whole && colOf(lines[i+j], r) == at
		}
		if whole {
			return i, at, true
		}
	}
	return 0, 0, false
}

// TestTheInviteShowsItsCodeWhereItFits opens an invite with a link as long
// as a real one at five sizes: the code stands beside the link where both
// fit, under it where only that fits, and otherwise one line says why and
// the link is shown alone. Closing the invite takes the code with it.
func TestTheInviteShowsItsCodeWhereItFits(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	// An invite's code is 32 random bytes in unpadded base64url: 43 characters.
	code := "Xq3o0Yd1Jz8PcVwL2mN5bR7tK9sF4hG6aE1uI0yT3wQ"
	if len(code) != 43 {
		t.Fatalf("the code is %d characters", len(code))
	}
	link := "http://box:8787/invite/" + code
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) {
		return Invite{URL: link, Expires: servicesAt(9 * time.Minute)}, nil
	}
	want := qrRows(link)
	if len(want) == 0 {
		t.Fatal("the link has no code")
	}
	wide := textEastAsian()
	m, _ := servicesModel(t, sv, "control")
	for _, sz := range []struct {
		w, h  int
		where string // "beside", "under" or ""
	}{{60, 14, ""}, {60, 24, ""}, {60, 40, "under"}, {80, 24, "beside"}, {120, 40, "beside"}} {
		if wide {
			sz.where = ""
		}
		run(t, m, size(sz.w, sz.h))
		run(t, m, press("v")...)
		view := plain(m)
		servicesFits(t, view, sz.w, sz.h)
		_, col, drawn := qrAt(view, want)
		where := ""
		switch {
		case drawn && col > 0:
			where = "beside"
		case drawn:
			where = "under"
		}
		why := "a larger terminal shows a QR code"
		if wide {
			why = "this terminal draws block characters wide, so no QR code"
		}
		if where != sz.where || strings.Contains(view, why) != (sz.where == "") {
			t.Errorf("at %dx%d the code is %q, want %q:\n%s", sz.w, sz.h, where, sz.where, view)
		}
		words := strings.Map(func(r rune) rune {
			if strings.ContainsRune("▀▄█", r) {
				return ' '
			}
			return r
		}, view)
		if !strings.Contains(strings.Join(strings.Fields(words), ""), link) {
			t.Errorf("at %dx%d the link is not shown whole:\n%s", sz.w, sz.h, view)
		}
		// The goldens are drawn where ambiguous characters are narrow.
		if sz.where == "beside" && !wide {
			golden(t, fmt.Sprintf("invite-%dx%d", sz.w, sz.h), accountsPlain(m.View().Content))
		}
		run(t, m, press("esc")...)
		if len(m.stack) != 0 {
			t.Fatalf("esc left %d overlays", len(m.stack))
		}
		for _, v := range []string{plain(m), ansi.Strip(servicesOf(m).View(sz.w, sz.h))} {
			for _, r := range want[1 : len(want)-1] {
				if strings.Contains(v, r) {
					t.Fatalf("at %dx%d the closed invite's code is still on the tab:\n%s", sz.w, sz.h, v)
				}
			}
		}
	}
}

// TestTheCodeIsWhiteOnBlack: with colour, every row is drawn white on black,
// the last row's lower half, below the code, on the terminal's background;
// without, the rows are drawn as they are.
func TestTheCodeIsWhiteOnBlack(t *testing.T) {
	rows := qrRows("HELLO")
	for _, c := range []struct {
		p      colorprofile.Profile
		fg, bg string
	}{
		{colorprofile.TrueColor, "38;2;255;255;255", "48;2;0;0;0"},
		{colorprofile.ANSI256, "38;5;231", "48;5;16"},
		{colorprofile.ANSI, "97", "40"},
	} {
		for _, dark := range []bool{false, true} {
			painted := qrPaint(NewTheme(c.p, dark), rows)
			if len(painted) != len(rows) {
				t.Fatalf("%v: %d rows painted of %d", c.p, len(painted), len(rows))
			}
			for i, p := range painted {
				if ansi.Strip(p) != rows[i] {
					t.Errorf("%v row %d reads %q, want %q", c.p, i, ansi.Strip(p), rows[i])
				}
				sgr := qrSGR(p)
				last := i == len(rows)-1
				if !slices.Contains(sgr, c.fg) || slices.Contains(sgr, c.bg) == last || (last && slices.ContainsFunc(sgr, qrIsBackground)) {
					t.Errorf("%v row %d (dark=%v) is drawn with %q, want %s on %s", c.p, i, dark, sgr, c.fg, c.bg)
				}
			}
		}
	}
	for _, p := range []colorprofile.Profile{colorprofile.Ascii, colorprofile.NoTTY} {
		if painted := qrPaint(NewTheme(p, false), rows); !slices.Equal(painted, rows) {
			t.Errorf("%v painted the rows:\n%q", p, painted)
		}
	}
	// The invite draws the painted rows, not the bare ones.
	if textEastAsian() {
		return
	}
	p := colorprofile.TrueColor
	e := newP4Env(t, Options{Profile: &p}, "control", Listing{})
	inv := Invite{URL: "HELLO", Expires: servicesAt(9 * time.Minute)}
	view := servicesInviteOpen(e, inv).View(120, 40)
	if want := qrPaint(e.th, rows); !strings.Contains(view, want[1]) {
		t.Errorf("the invite does not draw the code white on black:\n%q", view)
	}
}

// qrSGR is the parameters of every SGR sequence in s, each split at the
// colour it sets: "38;2;255;255;255;48;2;0;0;0" is two.
func qrSGR(s string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`\x1b\[([0-9;]*)m`).FindAllStringSubmatch(s, -1) {
		ps := strings.Split(m[1], ";")
		for i := 0; i < len(ps); i++ {
			n := 1
			if ps[i] == "38" || ps[i] == "48" {
				if i+1 < len(ps) && ps[i+1] == "2" {
					n = 5
				} else if i+1 < len(ps) && ps[i+1] == "5" {
					n = 3
				}
			}
			n = min(n, len(ps)-i)
			out = append(out, strings.Join(ps[i:i+n], ";"))
			i += n - 1
		}
	}
	return out
}

// qrIsBackground is whether an SGR parameter sets a background colour.
func qrIsBackground(p string) bool {
	return strings.HasPrefix(p, "48;") || regexp.MustCompile(`^(4[0-7]|10[0-7])$`).MatchString(p)
}
