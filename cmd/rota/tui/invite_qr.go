package tui

// An invite's link as a QR code, for a phone to open: drawn in half blocks,
// two modules to a character cell, so the symbol is about as tall as it is
// wide on a terminal whose cells are twice as tall as they are wide.

import (
	"strings"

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
// or none where it does not fit version 10. A light module is drawn and a
// dark one is left to the terminal, so on a dark background the code reads
// the right way round, with a drawn quiet zone; scanners read the inverse
// on a light one. The half cell below the last module row is left blank.
func qrRows(text string) []string {
	code, err := qr.Encode(text, qr.M)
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
