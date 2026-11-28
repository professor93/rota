package tui

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// TestTheInviteShowsItsCodeOnlyWhereItFits opens an invite at three sizes:
// the code is drawn whole below the link where it fits, one line says why
// where it does not, and closing the invite takes the code with it.
func TestTheInviteShowsItsCodeOnlyWhereItFits(t *testing.T) {
	s := servicesRunning()
	sv := servicesServing(&s)
	link := "https://box:8787/invite/" + strings.Repeat("a1b2c3d4", 4)
	sv.InviteFn = func(context.Context, time.Duration) (Invite, error) {
		return Invite{URL: link, Expires: servicesAt(9 * time.Minute)}, nil
	}
	want := qrRows(link)
	if len(want) == 0 {
		t.Fatal("the link has no code")
	}
	m, _ := servicesModel(t, sv, "control")
	for _, sz := range []struct {
		w, h  int
		drawn bool
	}{{60, 14, false}, {80, 24, false}, {120, 40, true}} {
		run(t, m, size(sz.w, sz.h))
		run(t, m, press("v")...)
		view := plain(m)
		servicesFits(t, view, sz.w, sz.h)
		drawn := strings.Contains(view, strings.Join(want, "\n"))
		if drawn != sz.drawn || strings.Contains(view, "a larger terminal shows a QR code") == sz.drawn {
			t.Errorf("at %dx%d the code is drawn=%v, want %v:\n%s", sz.w, sz.h, drawn, sz.drawn, view)
		}
		run(t, m, press("esc")...)
		v := ansi.Strip(servicesOf(m).View(sz.w, sz.h))
		for _, r := range want[1 : len(want)-1] {
			if strings.Contains(v, r) {
				t.Fatalf("at %dx%d the closed invite's code is still on the tab:\n%s", sz.w, sz.h, v)
			}
		}
	}
}
