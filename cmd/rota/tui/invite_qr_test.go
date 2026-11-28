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

// qrRows is qrRowsAt at level M, as the tests draw a code.
func qrRows(text string) []string { return qrRowsAt(text, qr.M) }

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

// inviteCode is an invite's code as a real one is: 32 random bytes in
// unpadded base64url, 43 characters.
const inviteCode = "Xq3o0Yd1Jz8PcVwL2mN5bR7tK9sF4hG6aE1uI0yT3wQ"

// inviteOpen is a model at w×h with the invite for link open, its clock
// ticks, and the code it should draw.
func inviteOpen(t *testing.T, link string, w, h int) (*Model, *fakeTicks) {
	t.Helper()
	s := servicesRunning()
	sv := servicesServing(&s)
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) {
		return Invite{URL: link, Expires: servicesAt(9 * time.Minute)}, nil
	}
	m, ticks := servicesModel(t, sv, "control")
	run(t, m, size(w, h))
	run(t, m, press("v")...)
	if len(m.stack) != 1 {
		t.Fatalf("v opened %d overlays", len(m.stack))
	}
	return m, ticks
}

// inviteWhere is which of link's codes view draws and where: "M beside"
// the link, "L under" it, or "" for none.
func inviteWhere(view, link string) string {
	for _, c := range []struct {
		name  string
		level qr.Level
	}{{"M", qr.M}, {"L", qr.L}} {
		rows := qrRowsAt(link, c.level)
		if len(rows) == 0 {
			continue
		}
		if _, col, drawn := qrAt(view, rows); drawn && col > 0 {
			return c.name + " beside"
		} else if drawn {
			return c.name + " under"
		}
	}
	return ""
}

// inviteWords is view with the code's blocks taken out and every space
// closed up: the link reads whole in it however it is wrapped.
func inviteWords(view string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if strings.ContainsRune("▀▄█", r) {
			return ' '
		}
		return r
	}, view)), "")
}

// inviteWhy is the line that says why no code is drawn, in this run's East
// Asian mode.
func inviteWhy() string {
	if textEastAsian() {
		return "this terminal draws block characters wide, so no QR code"
	}
	return "a larger terminal shows a QR code"
}

// TestTheInviteShowsItsCodeWhereItFits opens an invite with a link as long
// as a real one at seven sizes: the code stands beside the link where both
// fit, under it where only that fits, level L's where only that fits, and
// otherwise one line says why and the link is shown alone. A toast leaves
// the code where it was. Closing the invite takes the code with it.
func TestTheInviteShowsItsCodeWhereItFits(t *testing.T) {
	link := "http://box:8787/invite/" + inviteCode
	want := qrRows(link)
	if len(want) != 21 {
		t.Fatalf("the link's code is %d rows, want version 5's 21", len(want))
	}
	wide := textEastAsian()
	for _, sz := range []struct {
		w, h  int
		where string // as inviteWhere says it
	}{
		{60, 14, ""}, {60, 24, ""}, {60, 40, "M under"}, {80, 23, "L beside"}, {80, 24, "M beside"},
		{100, 20, ""}, {120, 40, "M beside"},
	} {
		if wide {
			sz.where = ""
		}
		m, _ := inviteOpen(t, link, sz.w, sz.h)
		view := plain(m)
		servicesFits(t, view, sz.w, sz.h)
		if where := inviteWhere(view, link); where != sz.where || strings.Contains(view, inviteWhy()) != (sz.where == "") {
			t.Errorf("at %dx%d the code is %q, want %q:\n%s", sz.w, sz.h, where, sz.where, view)
		}
		if !strings.Contains(inviteWords(view), link) {
			t.Errorf("at %dx%d the link is not shown whole:\n%s", sz.w, sz.h, view)
		}
		// The goldens are drawn where ambiguous characters are narrow.
		if strings.HasPrefix(sz.where, "M") && !wide {
			golden(t, fmt.Sprintf("invite-%dx%d", sz.w, sz.h), accountsPlain(m.View().Content))
		}

		// c raises a toast, which takes a row from the body: the code
		// stays where it was.
		run(t, m, press("c")...)
		if len(m.chrome.toasts) == 0 {
			t.Fatalf("at %dx%d c raised no toast", sz.w, sz.h)
		}
		if view := plain(m); inviteWhere(view, link) != sz.where {
			t.Errorf("at %dx%d with a toast up the code is %q, want %q:\n%s", sz.w, sz.h, inviteWhere(view, link), sz.where, view)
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

// TestALongHostIsDrawnAtLevelL: a link on a tailnet name or an IPv6
// address is too long for level M's code to fit 80×24, and level L's is
// drawn instead; level M's still is where it fits.
func TestALongHostIsDrawnAtLevelL(t *testing.T) {
	for _, link := range []string{
		"https://rota-box.tail1234ab.ts.net:8787/invite/" + inviteCode,
		"https://[fd7a:115c:a1e0:ab12:4843:cd96:6258:b240]:8787/invite/" + inviteCode,
	} {
		m, l := qrRows(link), qrRowsAt(link, qr.L)
		if len(m) <= 21 || len(l) > 21 {
			t.Fatalf("%s: level M is %d rows and L %d, want more than 21 and at most 21", link, len(m), len(l))
		}
		want := map[[2]int]string{{80, 24}: "L beside", {120, 40}: "M beside"}
		if textEastAsian() {
			want = map[[2]int]string{{80, 24}: "", {120, 40}: ""}
		}
		for sz, where := range want {
			model, _ := inviteOpen(t, link, sz[0], sz[1])
			view := plain(model)
			servicesFits(t, view, sz[0], sz[1])
			if got := inviteWhere(view, link); got != where {
				t.Errorf("%s at %dx%d is drawn %q, want %q:\n%s", link, sz[0], sz[1], got, where, view)
			}
			if !strings.Contains(inviteWords(view), link) {
				t.Errorf("%s at %dx%d is not shown whole:\n%s", link, sz[0], sz[1], view)
			}
		}
	}
}

// TestAnExpiredInviteDropsItsCode: once the invite has expired its code
// opens nothing, so it goes, and the line that says so is whole.
func TestAnExpiredInviteDropsItsCode(t *testing.T) {
	link := "http://box:8787/invite/" + inviteCode
	for _, w := range []int{60, 80, 120} {
		m, ticks := inviteOpen(t, link, w, 40)
		run(t, m, ticks.advance(10*time.Minute)...)
		view := plain(m)
		if inviteWhere(view, link) != "" || strings.Contains(view, inviteWhy()) {
			t.Errorf("at %dx40 the expired invite still draws its code:\n%s", w, view)
		}
		if !strings.Contains(view, "expired; v asks for a new one") {
			t.Errorf("at %dx40 the expired invite does not say so whole:\n%s", w, view)
		}
		// Nothing of the code is kept, either: only the link, still shown.
		if o := m.stack[len(m.stack)-1].(*servicesInvite); o.codes != nil {
			t.Errorf("at %dx40 the expired invite still holds %d codes", w, len(o.codes))
		}
	}
}

// TestACodeWiderThanTheTerminalIsNotDrawnUnder: level L's version-10 code
// is 61 columns, wider than a 60-column terminal however tall it is.
func TestACodeWiderThanTheTerminalIsNotDrawnUnder(t *testing.T) {
	link := "http://box:8787/invite/" + strings.Repeat("x", 227)
	if rows := qrRowsAt(link, qr.L); len(rows) == 0 || utf8.RuneCountInString(rows[0]) != 61 || qrRows(link) != nil {
		t.Fatal("the link's only code is not level L's at version 10")
	}
	m, _ := inviteOpen(t, link, 60, 80)
	if view := plain(m); strings.ContainsAny(view, "▀▄█") || !strings.Contains(view, inviteWhy()) {
		t.Errorf("a code wider than the terminal is drawn as:\n%s", view)
	}
}

// TestALinkTooLongForACodeIsShownAlone: a link no code holds is shown with
// no code and no line about one.
func TestALinkTooLongForACodeIsShownAlone(t *testing.T) {
	link := "http://box:8787/invite/" + strings.Repeat("x", 300)
	if qrRowsAt(link, qr.L) != nil {
		t.Fatal("the link has a code")
	}
	m, _ := inviteOpen(t, link, 120, 40)
	view := plain(m)
	if strings.ContainsAny(view, "▀▄█") || strings.Contains(view, inviteWhy()) || !strings.Contains(inviteWords(view), link) {
		t.Errorf("a link with no code is drawn as:\n%s", view)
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
	// newP4Env draws without colour whatever it is asked, so the theme is
	// set after it: bare rows then differ from painted ones.
	e := newP4Env(t, Options{}, "control", Listing{})
	e.th = NewTheme(colorprofile.TrueColor, false)
	inv := Invite{URL: "HELLO", Expires: servicesAt(9 * time.Minute)}
	view := servicesInviteOpen(e, inv).View(120, 40)
	want := qrPaint(e.th, rows)
	if want[1] == rows[1] || !strings.Contains(view, want[1]) {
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
