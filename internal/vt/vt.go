// Package vt is an in-memory terminal emulator: it interprets the output a
// program writes to a pseudo-terminal and keeps the resulting screen, so the
// screen can be read back as text the way a person would see it.
//
// It covers what interactive coding agents (Claude Code, Codex, OpenCode,
// Antigravity CLI) draw: cursor addressing, erasing, insert and delete, scroll regions, the
// alternate screen, SGR styling with 16, 256 and 24-bit colours, wide and
// combining characters, DEC line drawing, and the terminal queries those
// programs send at startup (cursor position, device attributes, colours,
// window size), which are answered through Options.Reply. Mouse tracking,
// keyboard protocols and graphics are consumed and ignored.
//
// Visible and Recent render the screen in two formats: plain text, or text
// with one SGR sequence per attribute around each styled run. The styled form
// matches the captures the dialog parser in internal/prompt reads.
package vt

import "fmt"

const (
	// defaultScrollback is the scrollback depth when Options.Scrollback is
	// not positive.
	defaultScrollback = 5000
	// defaultRecent is the number of lines Recent returns when asked for a
	// non-positive count.
	defaultRecent = 1000
	// maxClusters caps the grapheme clusters (a base rune plus combining
	// runes) the terminal interns. Past it a cluster keeps only its base rune.
	maxClusters = 4096
	// clusterBase is the first cell rune value that refers to an interned
	// cluster rather than a code point. It lies beyond Unicode's range.
	clusterBase rune = 0x110000
)

// Options configures a Terminal.
type Options struct {
	// Scrollback is the number of lines that scrolled off the top of the
	// main screen kept for Recent. A non-positive value keeps 5000.
	Scrollback int
	// Reply receives the terminal's answers to queries the program sends:
	// cursor position and status reports, device attributes, the version
	// string, mode reports, colour queries and window size reports. The bytes
	// must be written back to the program's input. It is called synchronously
	// from Write, so it must not call back into the Terminal. It may be nil.
	Reply func([]byte)
}

// Cell kinds. A wide rune occupies a head cell and the tail cell after it.
const (
	cellNarrow uint8 = iota
	cellWide
	cellTail
)

// cell is one character position. A zero cell is a blank in the default
// style.
type cell struct {
	// r is the rune drawn in the cell: 0 for a blank, a code point, or
	// clusterBase plus the index of an interned grapheme cluster.
	r    rune
	st   style
	kind uint8
}

// row is one line of the screen or of scrollback.
type row struct {
	cells []cell
	// wrapped is set when autowrap continued this row's text onto the next
	// row, so the two are one logical line.
	wrapped bool
}

// savedCursor is what DECSC (ESC 7) and its equivalents store.
type savedCursor struct {
	valid    bool
	x, y     int
	wrapNext bool
	pen      style
	origin   bool
	charsets [2]bool
	gl       int
}

// Terminal is an emulated terminal screen.
//
// A Terminal is not safe for concurrent use: the caller serialises Write,
// Resize and the readers with its own lock.
type Terminal struct {
	rows, cols int
	reply      func([]byte)

	// screens holds the main (0) and alternate (1) screens; active selects
	// the one being drawn on.
	screens [2][]row
	active  int

	scrollback ring

	// Cursor state.
	x, y int
	// wrapNext is xterm's pending wrap: a character was just written in the
	// last column and the next printable character wraps first.
	wrapNext bool
	pen      style
	saved    [2]savedCursor

	// Scroll region, inclusive, as 0-based rows.
	top, bottom int
	tabs        []bool

	// Modes.
	insert         bool // IRM
	origin         bool // DECOM
	autowrap       bool // DECAWM
	cursorVisible  bool // DECTCEM
	appCursor      bool // DECCKM
	bracketedPaste bool
	synchronized   bool

	// charsets marks G0 and G1 as DEC special graphics; gl is the set shifted
	// in (SI selects G0, SO selects G1).
	charsets [2]bool
	gl       int

	title    string
	progress string

	// last is the most recent printed rune, repeated by REP.
	last rune

	clusters   []string
	clusterIDs map[string]rune

	// Parser state.
	state   int
	prefix  byte
	inter   []byte
	params  []byte
	fields  []field
	osc     []byte
	oscOver bool
	utf8    [4]byte
	utf8n   int

	// tmpRows is scratch space for scrolling.
	tmpRows []row
}

// New returns a terminal of the given size, with an empty screen and the
// cursor at the top left. Sizes below one are raised to one.
func New(rows, cols int, opts Options) *Terminal {
	rows, cols = max(rows, 1), max(cols, 1)
	sb := opts.Scrollback
	if sb <= 0 {
		sb = defaultScrollback
	}
	t := &Terminal{
		rows:       rows,
		cols:       cols,
		reply:      opts.Reply,
		scrollback: ring{max: sb},
		clusterIDs: make(map[string]rune),
	}
	t.screens[0] = newGrid(rows, cols)
	t.screens[1] = newGrid(rows, cols)
	t.resetModes()
	t.tabs = defaultTabs(cols)
	return t
}

// resetModes puts the modes, margins and pen in their power-on state.
func (t *Terminal) resetModes() {
	t.insert = false
	t.origin = false
	t.autowrap = true
	t.cursorVisible = true
	t.appCursor = false
	t.pen = style{}
	t.charsets = [2]bool{}
	t.gl = 0
	t.top, t.bottom = 0, t.rows-1
}

func newGrid(rows, cols int) []row {
	g := make([]row, rows)
	for i := range g {
		g[i].cells = make([]cell, cols)
	}
	return g
}

func defaultTabs(cols int) []bool {
	tabs := make([]bool, cols)
	for i := 8; i < cols; i += 8 {
		tabs[i] = true
	}
	return tabs
}

// grid returns the active screen.
func (t *Terminal) grid() []row { return t.screens[t.active] }

// Size returns the screen size.
func (t *Terminal) Size() (rows, cols int) { return t.rows, t.cols }

// Title returns the window title last set with OSC 0 or OSC 2.
func (t *Terminal) Title() string { return t.title }

// Progress returns the payload of the last OSC 9;4 progress report, such as
// "4;0" or "4;1;50", or "" when the program never sent one.
func (t *Terminal) Progress() string { return t.progress }

// AltScreen reports whether the alternate screen is active.
func (t *Terminal) AltScreen() bool { return t.active == 1 }

// BracketedPaste reports whether the program enabled bracketed paste (mode
// 2004), in which pasted text is expected between ESC[200~ and ESC[201~.
func (t *Terminal) BracketedPaste() bool { return t.bracketedPaste }

// AppCursorKeys reports whether application cursor keys (DECCKM) are on, in
// which arrow keys are sent as ESC O A rather than ESC [ A.
func (t *Terminal) AppCursorKeys() bool { return t.appCursor }

// Synchronized reports whether the program is between the start and end of a
// synchronized update (mode 2026): the screen may show a half-drawn frame.
func (t *Terminal) Synchronized() bool { return t.synchronized }

// Cursor returns the 0-based cursor position.
func (t *Terminal) Cursor() (row, col int) { return t.y, t.x }

// CursorVisible reports whether the program shows the cursor (DECTCEM).
func (t *Terminal) CursorVisible() bool { return t.cursorVisible }

// Resize changes the screen size. Rows and columns are truncated or padded
// rather than reflowed. When the screen gets shorter, blank rows below the
// cursor go first; the rest leave from the top, into scrollback on the main
// screen. The scroll region resets to the whole screen.
func (t *Terminal) Resize(rows, cols int) {
	rows, cols = max(rows, 1), max(cols, 1)
	if rows == t.rows && cols == t.cols {
		return
	}
	for s := range t.screens {
		g := t.screens[s]
		if rows < len(g) {
			excess := len(g) - rows
			cursorY := t.y
			if s != t.active {
				cursorY = -1
				if t.saved[s].valid {
					cursorY = t.saved[s].y
				}
			}
			for excess > 0 && len(g)-1 > cursorY && rowBlank(g[len(g)-1], true) {
				g = g[:len(g)-1]
				excess--
			}
			if excess > 0 {
				if s == 0 {
					for i := 0; i < excess; i++ {
						t.pushScrollback(g[i])
					}
				}
				g = g[excess:]
				if s == t.active {
					t.y = max(t.y-excess, 0)
				} else if t.saved[s].valid {
					t.saved[s].y = max(t.saved[s].y-excess, 0)
				}
			}
		}
		next := make([]row, rows)
		copy(next, g)
		for i := range next {
			if next[i].cells == nil {
				next[i].cells = make([]cell, cols)
				continue
			}
			next[i].cells = resizeCells(next[i].cells, cols)
		}
		t.screens[s] = next
	}
	t.rows, t.cols = rows, cols
	t.top, t.bottom = 0, rows-1
	t.x, t.y = min(t.x, cols-1), min(t.y, rows-1)
	t.wrapNext = false
	tabs := defaultTabs(cols)
	copy(tabs, t.tabs)
	t.tabs = tabs
	for i := range t.saved {
		t.saved[i].x = min(t.saved[i].x, cols-1)
		t.saved[i].y = min(t.saved[i].y, rows-1)
	}
}

// resizeCells truncates or pads one row to cols cells, never leaving half of
// a wide character at the edge.
func resizeCells(cells []cell, cols int) []cell {
	if cols <= len(cells) {
		out := make([]cell, cols)
		copy(out, cells[:cols])
		if out[cols-1].kind == cellWide {
			out[cols-1] = cell{st: out[cols-1].st}
		}
		return out
	}
	out := make([]cell, cols)
	copy(out, cells)
	return out
}

// reply sends an answer to a terminal query.
func (t *Terminal) replyf(format string, args ...any) {
	if t.reply == nil {
		return
	}
	t.reply([]byte(fmt.Sprintf(format, args...)))
}

// intern returns the cell rune for a grapheme cluster.
func (t *Terminal) intern(s string) rune {
	if id, ok := t.clusterIDs[s]; ok {
		return id
	}
	if len(t.clusters) >= maxClusters {
		for _, r := range s {
			return r
		}
	}
	id := clusterBase + rune(len(t.clusters))
	t.clusters = append(t.clusters, s)
	t.clusterIDs[s] = id
	return id
}

// cellText returns the text a cell draws: a blank is a space.
func (t *Terminal) cellText(c cell) string {
	switch {
	case c.r == 0:
		return " "
	case c.r >= clusterBase:
		return t.clusters[c.r-clusterBase]
	default:
		return string(c.r)
	}
}

// ring is the scrollback: the most recent max rows, oldest first.
type ring struct {
	rows  []row
	start int
	n     int
	max   int
}

func (r *ring) push(x row) {
	if r.n < r.max {
		if len(r.rows) < r.max {
			r.rows = append(r.rows, x)
		} else {
			r.rows[(r.start+r.n)%r.max] = x
		}
		r.n++
		return
	}
	r.rows[r.start] = x
	r.start = (r.start + 1) % r.max
}

func (r *ring) at(i int) row { return r.rows[(r.start+i)%r.max] }

func (r *ring) clear() {
	r.rows = nil
	r.start, r.n = 0, 0
}
