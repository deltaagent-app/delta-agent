package vt

// decGraphics maps 0x5f-0x7e to the DEC special graphics set, which programs
// select with ESC ( 0 to draw boxes with plain ASCII bytes.
var decGraphics = [32]rune{
	' ', '◆', '▒', '␉', '␌', '␍', '␊', '°', '±', '␤', '␋', '┘', '┐', '┌', '└', '┼',
	'⎺', '⎻', '─', '⎼', '⎽', '├', '┤', '┴', '┬', '│', '≤', '≥', 'π', '≠', '£', '·',
}

// blank is an erased cell: background colour erase keeps the pen's
// background, nothing else.
func (t *Terminal) blank() cell { return cell{st: style{bg: t.pen.bg}} }

// print draws one printable rune at the cursor and advances it.
func (t *Terminal) print(r rune) {
	if r >= 0x80 && r < 0xa0 {
		// C1 controls decoded from UTF-8 draw nothing.
		return
	}
	if t.charsets[t.gl] && r >= 0x5f && r <= 0x7e {
		r = decGraphics[r-0x5f]
	}
	w := runeWidth(r)
	if w == 0 {
		t.combine(r)
		return
	}
	if w == 2 && t.cols < 2 {
		w = 1
	}
	if t.wrapNext {
		t.wrapNext = false
		t.wrapLine()
	}
	if w == 2 && t.x == t.cols-1 {
		if !t.autowrap {
			return
		}
		// A wide character does not fit in the last column: xterm leaves the
		// column empty and wraps the character to the next row.
		t.eraseCells(t.y, t.x, t.cols)
		t.wrapLine()
	}
	if t.insert {
		t.shiftRight(t.y, t.x, w)
	}
	cells := t.grid()[t.y].cells
	t.splitWide(cells, t.x)
	if w == 2 {
		t.splitWide(cells, t.x+1)
		cells[t.x] = cell{r: r, st: t.pen, kind: cellWide}
		cells[t.x+1] = cell{st: t.pen, kind: cellTail}
	} else {
		cells[t.x] = cell{r: r, st: t.pen}
	}
	t.last = r
	t.x += w
	if t.x >= t.cols {
		t.x = t.cols - 1
		t.wrapNext = t.autowrap
	}
}

// wrapLine moves to the start of the next row, marking the current row as
// soft-wrapped so readers can join the two.
func (t *Terminal) wrapLine() {
	t.grid()[t.y].wrapped = true
	t.x = 0
	t.index()
}

// splitWide clears the other half of a wide character whose head or tail is
// at x, before x is overwritten.
func (t *Terminal) splitWide(cells []cell, x int) {
	if x < 0 || x >= len(cells) {
		return
	}
	switch cells[x].kind {
	case cellTail:
		if x > 0 && cells[x-1].kind == cellWide {
			cells[x-1] = cell{st: cells[x-1].st}
		}
		cells[x] = cell{st: cells[x].st}
	case cellWide:
		if x+1 < len(cells) && cells[x+1].kind == cellTail {
			cells[x+1] = cell{st: cells[x+1].st}
		}
		cells[x] = cell{st: cells[x].st}
	}
}

// combine attaches a zero-width rune (a combining mark, joiner or variation
// selector) to the character before the cursor.
func (t *Terminal) combine(r rune) {
	x := t.x - 1
	if t.wrapNext {
		x = t.x
	}
	if x < 0 {
		return
	}
	cells := t.grid()[t.y].cells
	if cells[x].kind == cellTail && x > 0 {
		x--
	}
	c := &cells[x]
	if c.r == 0 {
		return
	}
	c.r = t.intern(t.cellText(*c) + string(r))
}

func (t *Terminal) backspace() {
	t.wrapNext = false
	if t.x > 0 {
		t.x--
	}
}

// tab moves to the n-th next tab stop, or the last column.
func (t *Terminal) tab(n int) {
	t.wrapNext = false
	for ; n > 0 && t.x < t.cols-1; n-- {
		t.x++
		for t.x < t.cols-1 && !t.tabs[t.x] {
			t.x++
		}
	}
}

// backTab moves to the n-th previous tab stop, or the first column.
func (t *Terminal) backTab(n int) {
	t.wrapNext = false
	for ; n > 0 && t.x > 0; n-- {
		t.x--
		for t.x > 0 && !t.tabs[t.x] {
			t.x--
		}
	}
}

// index moves the cursor down one row, scrolling the region when the cursor
// is on its bottom row. Below the region the cursor stops at the last row.
func (t *Terminal) index() {
	switch {
	case t.y == t.bottom:
		t.scrollUp(t.top, t.bottom, 1, true)
	case t.y < t.rows-1:
		t.y++
	}
}

// reverseIndex moves the cursor up one row, scrolling the region down when
// the cursor is on its top row.
func (t *Terminal) reverseIndex() {
	switch {
	case t.y == t.top:
		t.scrollDown(t.top, t.bottom, 1)
	case t.y > 0:
		t.y--
	}
}

// scrollUp moves rows top..bottom up by n and blanks the rows that open at
// the bottom. When the region starts at the top of the main screen and keep
// is set, the rows that leave go to scrollback, even when the region ends
// above the last row: Codex draws its history above an inline viewport that
// way.
func (t *Terminal) scrollUp(top, bottom, n int, keep bool) {
	n = min(n, bottom-top+1)
	if n <= 0 {
		return
	}
	g := t.grid()
	keep = keep && t.active == 0 && top == 0
	gone := append(t.tmpRows[:0], g[top:top+n]...)
	copy(g[top:], g[top+n:bottom+1])
	b := t.blank()
	for i, r := range gone {
		if keep {
			t.pushScrollback(r)
		}
		fill(r.cells, b)
		r.wrapped = false
		g[bottom-n+1+i] = r
	}
	t.tmpRows = gone[:0]
}

// scrollDown moves rows top..bottom down by n and blanks the rows that open
// at the top. Rows pushed past the bottom are lost.
func (t *Terminal) scrollDown(top, bottom, n int) {
	n = min(n, bottom-top+1)
	if n <= 0 {
		return
	}
	g := t.grid()
	gone := append(t.tmpRows[:0], g[bottom-n+1:bottom+1]...)
	copy(g[top+n:bottom+1], g[top:bottom-n+1])
	b := t.blank()
	for i, r := range gone {
		fill(r.cells, b)
		r.wrapped = false
		g[top+i] = r
	}
	t.tmpRows = gone[:0]
}

func fill(cells []cell, c cell) {
	for i := range cells {
		cells[i] = c
	}
}

// pushScrollback stores a copy of a row that left the top of the main
// screen. Unwrapped rows are stored without trailing blanks to save memory;
// wrapped rows keep every cell so joining them stays exact.
func (t *Terminal) pushScrollback(r row) {
	n := len(r.cells)
	if !r.wrapped {
		n = trimmedLen(r.cells, true)
	}
	cells := make([]cell, n)
	copy(cells, r.cells)
	t.scrollback.push(row{cells: cells, wrapped: r.wrapped})
}

// trimmedLen is the length of cells without trailing blanks. With styling a
// blank is a space in the default style, so a styled run keeps its padding
// (herdr renders it the same way). In plain text, where styles do not show,
// every trailing space is a blank.
func trimmedLen(cells []cell, styled bool) int {
	n := len(cells)
	for n > 0 && blankCell(cells[n-1], styled) {
		n--
	}
	return n
}

func blankCell(c cell, styled bool) bool {
	if (c.r != 0 && c.r != ' ') || c.kind == cellTail {
		return false
	}
	return !styled || c.st == style{}
}

// rowBlank reports whether a row renders as nothing in the given format.
func rowBlank(r row, styled bool) bool { return trimmedLen(r.cells, styled) == 0 }

func (t *Terminal) cursorUp(n int) {
	t.wrapNext = false
	limit := 0
	if t.y >= t.top {
		limit = t.top
	}
	t.y = max(t.y-n, limit)
}

func (t *Terminal) cursorDown(n int) {
	t.wrapNext = false
	limit := t.rows - 1
	if t.y <= t.bottom {
		limit = t.bottom
	}
	t.y = min(t.y+n, limit)
}

// moveTo places the cursor at a 0-based row and column; in origin mode the
// row counts from the top of the scroll region and stays inside it.
func (t *Terminal) moveTo(y, x int) {
	t.wrapNext = false
	if t.origin {
		y = min(max(y+t.top, t.top), t.bottom)
	} else {
		y = min(max(y, 0), t.rows-1)
	}
	t.y, t.x = y, min(max(x, 0), t.cols-1)
}

func (t *Terminal) home() { t.moveTo(0, 0) }

// eraseCells blanks cells [from, to) of row y, along with the other half of a
// wide character cut at either edge.
func (t *Terminal) eraseCells(y, from, to int) {
	if from >= to {
		return
	}
	cells := t.grid()[y].cells
	t.splitWide(cells, from)
	t.splitWide(cells, to-1)
	fill(cells[from:to], t.blank())
}

func (t *Terminal) eraseLine(mode int) {
	t.wrapNext = false
	g := t.grid()
	switch mode {
	case 0:
		t.eraseCells(t.y, t.x, t.cols)
		g[t.y].wrapped = false
	case 1:
		t.eraseCells(t.y, 0, t.x+1)
	case 2:
		t.eraseCells(t.y, 0, t.cols)
		g[t.y].wrapped = false
	}
}

func (t *Terminal) eraseDisplay(mode int) {
	t.wrapNext = false
	g := t.grid()
	switch mode {
	case 0:
		t.eraseLine(0)
		for y := t.y + 1; y < t.rows; y++ {
			t.eraseCells(y, 0, t.cols)
			g[y].wrapped = false
		}
	case 1:
		for y := 0; y < t.y; y++ {
			t.eraseCells(y, 0, t.cols)
			g[y].wrapped = false
		}
		t.eraseLine(1)
	case 2:
		for y := 0; y < t.rows; y++ {
			t.eraseCells(y, 0, t.cols)
			g[y].wrapped = false
		}
	case 3:
		t.scrollback.clear()
	}
}

// shiftRight opens n blank cells at x on row y; cells pushed past the right
// edge are lost.
func (t *Terminal) shiftRight(y, x, n int) {
	cells := t.grid()[y].cells
	n = min(n, t.cols-x)
	t.splitWide(cells, x)
	copy(cells[x+n:], cells[x:t.cols-n])
	fill(cells[x:x+n], t.blank())
	if last := t.cols - 1; cells[last].kind == cellWide {
		cells[last] = cell{st: cells[last].st}
	}
}

// insertChars is ICH: n blanks open at the cursor.
func (t *Terminal) insertChars(n int) {
	t.wrapNext = false
	t.shiftRight(t.y, t.x, n)
}

// deleteChars is DCH: n cells at the cursor are removed and the rest of the
// row moves left.
func (t *Terminal) deleteChars(n int) {
	t.wrapNext = false
	cells := t.grid()[t.y].cells
	n = min(n, t.cols-t.x)
	t.splitWide(cells, t.x)
	t.splitWide(cells, t.x+n-1)
	copy(cells[t.x:], cells[t.x+n:])
	fill(cells[t.cols-n:], t.blank())
	if cells[t.x].kind == cellTail {
		cells[t.x] = cell{st: cells[t.x].st}
	}
}

// insertLines is IL: n blank rows open at the cursor row, inside the scroll
// region only.
func (t *Terminal) insertLines(n int) {
	if t.y < t.top || t.y > t.bottom {
		return
	}
	t.wrapNext = false
	t.scrollDown(t.y, t.bottom, n)
	t.x = 0
}

// deleteLines is DL: n rows at the cursor are removed and the region below
// moves up. Deleted rows never enter scrollback.
func (t *Terminal) deleteLines(n int) {
	if t.y < t.top || t.y > t.bottom {
		return
	}
	t.wrapNext = false
	t.scrollUp(t.y, t.bottom, n, false)
	t.x = 0
}

// saveCursor is DECSC: the active screen keeps its own saved cursor.
func (t *Terminal) saveCursor() {
	t.saved[t.active] = savedCursor{
		valid:    true,
		x:        t.x,
		y:        t.y,
		wrapNext: t.wrapNext,
		pen:      t.pen,
		origin:   t.origin,
		charsets: t.charsets,
		gl:       t.gl,
	}
}

// restoreCursor is DECRC. With nothing saved it homes the cursor and resets
// the pen, as xterm does.
func (t *Terminal) restoreCursor() {
	s := t.saved[t.active]
	if !s.valid {
		t.pen = style{}
		t.origin = false
		t.charsets = [2]bool{}
		t.gl = 0
		t.home()
		return
	}
	t.x, t.y = min(s.x, t.cols-1), min(s.y, t.rows-1)
	t.wrapNext = s.wrapNext && t.x == t.cols-1
	t.pen = s.pen
	t.origin = s.origin
	t.charsets = s.charsets
	t.gl = s.gl
}

// switchScreen selects the alternate (true) or main screen. The cursor
// position carries over; the callers save and restore it as each mode
// requires.
func (t *Terminal) switchScreen(alt bool) {
	next := 0
	if alt {
		next = 1
	}
	if next == t.active {
		return
	}
	t.active = next
	t.wrapNext = false
}

// clearGrid blanks every row of screen s.
func (t *Terminal) clearGrid(s int) {
	b := t.blank()
	for i := range t.screens[s] {
		fill(t.screens[s][i].cells, b)
		t.screens[s][i].wrapped = false
	}
}

// fullReset is RIS (ESC c): both screens clear and every mode, margin and
// tab stop returns to its initial state. Scrollback and the title stay.
func (t *Terminal) fullReset() {
	t.active = 0
	t.resetModes()
	t.bracketedPaste = false
	t.synchronized = false
	t.clearGrid(0)
	t.clearGrid(1)
	t.x, t.y, t.wrapNext = 0, 0, false
	t.saved = [2]savedCursor{}
	t.tabs = defaultTabs(t.cols)
	t.last = 0
}

// softReset is DECSTR (CSI ! p): modes, margins and the pen reset without
// touching the screen.
func (t *Terminal) softReset() {
	t.resetModes()
	t.wrapNext = false
	t.saved[t.active] = savedCursor{}
}
