package attach

// viewport chooses the part of a session of sessCols by sessRows that a
// window of winCols by winRows shows while it is cropped: the column x and
// row y of the session, from 0, that the window's top left corner shows.
//
// The window's last row is the note, so it shows winRows-1 rows of the
// session. The crop is anchored at the bottom of what the session has
// drawn: its last row with anything on it, lastDrawn (-1 for none), or the
// cursor's row, curRow, when that is lower, as Claude Code draws its prompt
// box under its cursor. It never shows past the session's last row, and
// moves up further only as far as keeps the cursor's row in view. So a
// fresh session, which has drawn only its first rows, is shown those and
// not the empty ones below them, and the crop moves a row at a time as the
// session draws further down. A cursor that cannot be placed, curRow < 0,
// is taken as on the last row.
//
// Sideways it starts where it was, at prevX, moves only as far as keeps the
// cursor's column, curCol, in view, and never shows past either edge of the
// session.
func viewport(sessCols, sessRows, winCols, winRows, curRow, curCol, lastDrawn, prevX int) (x, y int) {
	shown := max(winRows-1, 0)
	if curRow < 0 {
		curRow = sessRows - 1
	}
	y = max(0, min(curRow, max(curRow, lastDrawn)-shown+1, sessRows-shown))
	x = prevX
	if winCols > 0 {
		if curCol < x {
			x = curCol
		}
		if curCol >= x+winCols {
			x = curCol - winCols + 1
		}
	}
	x = min(max(x, 0), max(0, sessCols-winCols))
	return x, y
}
