package tui

// An invite's link as a QR code, for a phone to open: drawn in half blocks,
// two modules to a character cell, so the symbol is about as tall as it is
// wide on a terminal whose cells are twice as tall as they are wide.

import (
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"rsc.io/qr"
)

const (
	// qrQuiet is the light border around the symbol, in modules.
	qrQuiet = 2
	// qrLargest is the side of the largest symbol drawn, version 10's: a
	// larger one needs more rows than most terminals have.
	qrLargest = 17 + 4*10
)

// qrHalves is the cell for each pair of modules, by whether its top and its
// bottom module is light: [top][bottom].
var qrHalves = [2][2]rune{{' ', '▄'}, {'▀', '█'}}

// qrRows is text as a QR code at level M, drawn in rows of block characters,
// or none where it does not fit version 10. A light module is the drawn
// half and a dark one the blank half, so qrPaint's white on black, or a
// dark background where there is no colour, reads the right way round.
// The half cell below the last module row is left blank.
func qrRows(text string) []string { return qrRowsAt(text, qr.M) }

// qrRowsAt is qrRows at level l.
func qrRowsAt(text string, l qr.Level) []string {
	code, err := qr.Encode(text, l)
	if err != nil || code.Size > qrLargest {
		return nil
	}
	side := code.Size + 2*qrQuiet
	light := func(x, y int) int {
		if y >= side {
			return 0
		}
		x, y = x-qrQuiet, y-qrQuiet
		if x < 0 || y < 0 || x >= code.Size || y >= code.Size || !code.Black(x, y) {
			return 1
		}
		return 0
	}
	rows := make([]string, 0, (side+1)/2)
	var b strings.Builder
	for y := 0; y < side; y += 2 {
		b.Reset()
		for x := 0; x < side; x++ {
			b.WriteRune(qrHalves[light(x, y)][light(x, y+1)])
		}
		rows = append(rows, b.String())
	}
	return rows
}

// qrWidth is how many columns each of rows takes, and whether every cell
// takes one: where ambiguous characters are drawn wide, a block takes two
// and a space one, and the code's columns no longer line up.
func qrWidth(rows []string) (int, bool) {
	if len(rows) == 0 {
		return 0, false
	}
	for _, r := range rows {
		if textWidth(r) != utf8.RuneCountInString(r) {
			return 0, false
		}
	}
	return textWidth(rows[0]), true
}

// qrPaint is rows in the code's own colours, light modules white and dark
// ones black, so the code reads the right way round on a light background
// as on a dark one. The last row's lower half is below the code, so it
// keeps the terminal's background. Below 16 colours (NO_COLOR, Ascii) rows
// are drawn as they are, which assumes a dark background: on a light one
// the code reads inverted.
func qrPaint(th Theme, rows []string) []string {
	if th.Profile < colorprofile.ANSI {
		return rows
	}
	complete := lipgloss.Complete(th.Profile)
	light := complete(lipgloss.Color("15"), lipgloss.Color("231"), lipgloss.Color("#FFFFFF"))
	dark := complete(lipgloss.Color("0"), lipgloss.Color("16"), lipgloss.Color("#000000"))
	out := make([]string, len(rows))
	for i, r := range rows {
		s := lipgloss.NewStyle().Foreground(light)
		if i < len(rows)-1 {
			s = s.Background(dark)
		}
		out[i] = s.Render(r)
	}
	return out
}
