package vt

import "strings"

// Visible returns the screen as the program shows it: the alternate screen
// when it is active, otherwise the main screen. Rows are joined with "\n";
// trailing blanks on each row and trailing empty rows are dropped. With ansi
// set, each styled run is wrapped in SGR sequences (see writeSGR) and only
// default-styled trailing blanks are dropped; plain text drops every trailing
// space.
func (t *Terminal) Visible(ansi bool) string {
	g := t.grid()
	end := len(g)
	for end > 0 && rowBlank(g[end-1], ansi) {
		end--
	}
	var b strings.Builder
	for i := 0; i < end; i++ {
		if i > 0 {
			b.WriteByte('\n')
		}
		t.renderRow(&b, g[i], true, ansi)
	}
	return b.String()
}

// Rows returns every row of the visible screen, one string per screen row,
// rendered with SGR styling as Visible(true) renders a row and clipped to the
// first cols columns (all of them when cols is not positive). A wide
// character that would straddle the clip is left out. A blank row is "".
func (t *Terminal) Rows(cols int) []string {
	g := t.grid()
	out := make([]string, len(g))
	var b strings.Builder
	for i, r := range g {
		cells := r.cells
		if cols > 0 && cols < len(cells) {
			cells = cells[:cols]
			if cells[cols-1].kind == cellWide {
				cells = cells[:cols-1]
			}
		}
		b.Reset()
		t.renderRow(&b, row{cells: cells}, true, true)
		out[i] = b.String()
	}
	return out
}

// Recent returns the last lines rows of output. On the main screen these come
// from scrollback followed by the screen; the alternate screen keeps no
// scrollback, so while it is active only its rows are read. Trailing empty
// rows are dropped first. With unwrapped set, rows that autowrap continued
// are joined into one logical line and lines counts logical lines. A
// non-positive lines reads 1000.
func (t *Terminal) Recent(lines int, unwrapped, ansi bool) string {
	if lines <= 0 {
		lines = defaultRecent
	}
	g := t.grid()
	sb := 0
	if t.active == 0 {
		sb = t.scrollback.n
	}
	at := func(i int) row {
		if i < sb {
			return t.scrollback.at(i)
		}
		return g[i-sb]
	}
	end := sb + len(g)
	for end > 0 && rowBlank(at(end-1), ansi) {
		end--
	}

	// Walk back from the end, collecting [start, end) spans of rows that
	// form one output line each.
	type span struct{ from, to int }
	var spans []span
	for e := end; e > 0 && len(spans) < lines; {
		s := e - 1
		if unwrapped {
			for s > 0 && at(s-1).wrapped {
				s--
			}
		}
		spans = append(spans, span{s, e})
		e = s
	}

	var b strings.Builder
	for k := len(spans) - 1; k >= 0; k-- {
		if k < len(spans)-1 {
			b.WriteByte('\n')
		}
		sp := spans[k]
		for i := sp.from; i < sp.to; i++ {
			// Inner rows of a wrapped line keep their trailing blanks: the
			// wrap may have fallen on a space.
			t.renderRow(&b, at(i), i == sp.to-1, ansi)
		}
	}
	return b.String()
}

// renderRow appends one row's text. trim drops trailing blanks (see
// trimmedLen).
func (t *Terminal) renderRow(b *strings.Builder, r row, trim, ansi bool) {
	cells := r.cells
	if trim {
		cells = cells[:trimmedLen(cells, ansi)]
	}
	var cur style
	for _, c := range cells {
		if c.kind == cellTail {
			continue
		}
		if ansi && c.st != cur {
			// Every style change starts from a reset, as herdr renders it:
			// one ESC[0m, then the new run's attributes.
			if c.st == (style{}) {
				b.WriteString("\x1b[0m")
			} else {
				writeSGR(b, c.st)
			}
			cur = c.st
		}
		b.WriteString(t.cellText(c))
	}
	if ansi && cur != (style{}) {
		b.WriteString("\x1b[0m")
	}
}
