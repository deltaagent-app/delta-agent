package vt

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Parser states, after the DEC/ECMA-48 state machine.
const (
	stGround = iota
	stEscape
	stEscInter
	stCSI
	stCSIIgnore
	stOSC
	stOSCEsc
	// stString swallows DCS, SOS, PM and APC strings up to their terminator.
	stString
	stStringEsc
)

const (
	maxParamBytes = 128
	maxInter      = 4
	maxFields     = 32
	maxOSC        = 8192
	maxParamValue = 65535
)

// Write interprets p as terminal output. Escape sequences and UTF-8
// characters split across calls are completed by later calls. It always
// returns len(p), nil.
func (t *Terminal) Write(p []byte) (int, error) {
	for _, b := range p {
		t.feed(b)
	}
	return len(p), nil
}

func (t *Terminal) feed(b byte) {
	if t.utf8n > 0 {
		if b&0xc0 == 0x80 {
			t.utf8[t.utf8n] = b
			t.utf8n++
			if utf8.FullRune(t.utf8[:t.utf8n]) {
				r, _ := utf8.DecodeRune(t.utf8[:t.utf8n])
				t.utf8n = 0
				t.print(r)
			}
			return
		}
		// The sequence ended early: draw a replacement and handle b afresh.
		t.utf8n = 0
		t.print(utf8.RuneError)
	}

	switch t.state {
	case stGround:
		switch {
		case b == 0x1b:
			t.enterEscape()
		case b < 0x20:
			t.execute(b)
		case b == 0x7f:
		case b < 0x80:
			t.print(rune(b))
		case b >= 0xc2 && b <= 0xf4:
			t.utf8[0] = b
			t.utf8n = 1
		default:
			t.print(utf8.RuneError)
		}

	case stEscape:
		switch {
		case b == 0x18 || b == 0x1a:
			t.state = stGround
		case b == 0x1b:
			t.enterEscape()
		case b < 0x20:
			t.execute(b)
		case b < 0x30:
			t.inter = append(t.inter, b)
			t.state = stEscInter
		case b == '[':
			t.prefix = 0
			t.inter = t.inter[:0]
			t.params = t.params[:0]
			t.state = stCSI
		case b == ']':
			t.osc = t.osc[:0]
			t.oscOver = false
			t.state = stOSC
		case b == 'P' || b == 'X' || b == '^' || b == '_':
			t.state = stString
		case b < 0x7f:
			t.state = stGround
			t.escDispatch(b)
		case b == 0x7f:
		default:
			t.state = stGround
			t.feed(b)
		}

	case stEscInter:
		switch {
		case b == 0x18 || b == 0x1a:
			t.state = stGround
		case b == 0x1b:
			t.enterEscape()
		case b < 0x20:
			t.execute(b)
		case b < 0x30:
			if len(t.inter) < maxInter {
				t.inter = append(t.inter, b)
			}
		case b < 0x7f:
			t.state = stGround
			t.escDispatch(b)
		case b == 0x7f:
		default:
			t.state = stGround
			t.feed(b)
		}

	case stCSI:
		switch {
		case b == 0x18 || b == 0x1a:
			t.state = stGround
		case b == 0x1b:
			t.enterEscape()
		case b < 0x20:
			t.execute(b)
		case b >= 0x3c && b <= 0x3f:
			if len(t.params) == 0 && len(t.inter) == 0 && t.prefix == 0 {
				t.prefix = b
			} else {
				t.state = stCSIIgnore
			}
		case b >= '0' && b <= ';':
			if len(t.inter) > 0 || len(t.params) >= maxParamBytes {
				t.state = stCSIIgnore
				return
			}
			t.params = append(t.params, b)
		case b < 0x30:
			if len(t.inter) >= maxInter {
				t.state = stCSIIgnore
				return
			}
			t.inter = append(t.inter, b)
		case b < 0x7f:
			t.state = stGround
			t.parseFields()
			t.csiDispatch(b)
		}

	case stCSIIgnore:
		switch {
		case b == 0x18 || b == 0x1a:
			t.state = stGround
		case b == 0x1b:
			t.enterEscape()
		case b < 0x20:
			t.execute(b)
		case b >= 0x40 && b < 0x7f:
			t.state = stGround
		}

	case stOSC:
		switch {
		case b == 0x07:
			t.state = stGround
			t.oscDispatch("\x07")
		case b == 0x1b:
			t.state = stOSCEsc
		case b == 0x18 || b == 0x1a:
			t.state = stGround
		case b < 0x20:
		default:
			if len(t.osc) < maxOSC {
				t.osc = append(t.osc, b)
			} else {
				t.oscOver = true
			}
		}

	case stOSCEsc:
		// ESC ends the string whether or not a backslash follows; any other
		// byte then starts a new escape sequence.
		t.state = stGround
		t.oscDispatch("\x1b\\")
		if b != '\\' {
			t.enterEscape()
			t.feed(b)
		}

	case stString:
		switch b {
		case 0x1b:
			t.state = stStringEsc
		case 0x18, 0x1a:
			t.state = stGround
		}

	case stStringEsc:
		t.state = stGround
		if b != '\\' {
			t.enterEscape()
			t.feed(b)
		}
	}
}

func (t *Terminal) enterEscape() {
	t.state = stEscape
	t.inter = t.inter[:0]
}

// parseFields splits the collected CSI parameter bytes into fields.
func (t *Terminal) parseFields() {
	t.fields = t.fields[:0]
	if len(t.params) == 0 {
		return
	}
	f := field{n: 1}
	f.v = [6]int{-1, -1, -1, -1, -1, -1}
	sub := 0
	for _, b := range t.params {
		switch {
		case b >= '0' && b <= '9':
			if f.v[sub] < 0 {
				f.v[sub] = 0
			}
			f.v[sub] = min(f.v[sub]*10+int(b-'0'), maxParamValue)
		case b == ':':
			if sub < len(f.v)-1 {
				sub++
				f.n = sub + 1
			}
		case b == ';':
			if len(t.fields) < maxFields {
				t.fields = append(t.fields, f)
			}
			f = field{n: 1}
			f.v = [6]int{-1, -1, -1, -1, -1, -1}
			sub = 0
		}
	}
	if len(t.fields) < maxFields {
		t.fields = append(t.fields, f)
	}
}

// arg returns parameter i, or def when it is missing or empty.
func (t *Terminal) arg(i, def int) int {
	if i >= len(t.fields) || t.fields[i].v[0] < 0 {
		return def
	}
	return t.fields[i].v[0]
}

// count returns parameter i as a repeat count: missing or zero means one.
func (t *Terminal) count(i int) int {
	return max(t.arg(i, 1), 1)
}

// execute runs a C0 control character.
func (t *Terminal) execute(b byte) {
	switch b {
	case 0x08:
		t.backspace()
	case 0x09:
		t.tab(1)
	case 0x0a, 0x0b, 0x0c:
		t.wrapNext = false
		t.index()
	case 0x0d:
		t.x = 0
		t.wrapNext = false
	case 0x0e:
		t.gl = 1
	case 0x0f:
		t.gl = 0
	}
}

// escDispatch runs an escape sequence that is not CSI, OSC or a string.
func (t *Terminal) escDispatch(final byte) {
	if len(t.inter) > 0 {
		switch t.inter[0] {
		case '(':
			t.charsets[0] = final == '0'
		case ')':
			t.charsets[1] = final == '0'
		}
		// ESC # 8 (screen alignment test), ESC SP F and the rest are ignored.
		return
	}
	switch final {
	case '7':
		t.saveCursor()
	case '8':
		t.restoreCursor()
	case 'D':
		t.wrapNext = false
		t.index()
	case 'E':
		t.wrapNext = false
		t.x = 0
		t.index()
	case 'M':
		t.wrapNext = false
		t.reverseIndex()
	case 'H':
		t.tabs[t.x] = true
	case 'c':
		t.fullReset()
	}
	// ESC = and ESC > (keypad modes), ESC \ (a stray string terminator) and
	// single shifts are ignored.
}

// csiDispatch runs a control sequence once its final byte arrived.
func (t *Terminal) csiDispatch(final byte) {
	inter := byte(0)
	if len(t.inter) == 1 {
		inter = t.inter[0]
	} else if len(t.inter) > 1 {
		return
	}

	switch t.prefix {
	case '?':
		switch {
		case inter == 0 && (final == 'h' || final == 'l'):
			for i := range t.fields {
				t.setPrivateMode(t.arg(i, 0), final == 'h')
			}
		case inter == 0 && final == 'n':
			if t.arg(0, 0) == 6 {
				row, col := t.reportPosition()
				t.replyf("\x1b[?%d;%d;1R", row, col)
			}
		case inter == 0 && final == 'J':
			t.eraseDisplay(t.arg(0, 0))
		case inter == 0 && final == 'K':
			t.eraseLine(t.arg(0, 0))
		case inter == '$' && final == 'p':
			mode := t.arg(0, 0)
			t.replyf("\x1b[?%d;%d$y", mode, t.privateModeState(mode))
		}
		// CSI ? u (keyboard protocol query) and the rest get no answer.
		return
	case '>':
		switch {
		case inter == 0 && final == 'c':
			t.replyf("\x1b[>1;10;0c")
		case inter == 0 && final == 'q':
			t.replyf("\x1bP>|platform(1)\x1b\\")
		}
		return
	case '<', '=':
		return
	}

	switch inter {
	case 0:
	case '$':
		if final == 'p' {
			mode := t.arg(0, 0)
			state := 0
			switch mode {
			case 4:
				state = modeState(t.insert)
			case 20:
				state = 2
			}
			t.replyf("\x1b[%d;%d$y", mode, state)
		}
		return
	case '!':
		if final == 'p' {
			t.softReset()
		}
		return
	default:
		// DECSCUSR (CSI SP q) and other intermediates are ignored.
		return
	}

	switch final {
	case '@':
		t.insertChars(t.count(0))
	case 'A':
		t.cursorUp(t.count(0))
	case 'B', 'e':
		t.cursorDown(t.count(0))
	case 'C', 'a':
		t.wrapNext = false
		t.x = min(t.x+t.count(0), t.cols-1)
	case 'D':
		t.wrapNext = false
		t.x = max(t.x-t.count(0), 0)
	case 'E':
		t.cursorDown(t.count(0))
		t.x = 0
	case 'F':
		t.cursorUp(t.count(0))
		t.x = 0
	case 'G', '`':
		t.wrapNext = false
		t.x = min(t.count(0)-1, t.cols-1)
	case 'H', 'f':
		t.moveTo(t.count(0)-1, t.count(1)-1)
	case 'I':
		t.tab(t.count(0))
	case 'J':
		t.eraseDisplay(t.arg(0, 0))
	case 'K':
		t.eraseLine(t.arg(0, 0))
	case 'L':
		t.insertLines(t.count(0))
	case 'M':
		t.deleteLines(t.count(0))
	case 'P':
		t.deleteChars(t.count(0))
	case 'S':
		t.scrollUp(t.top, t.bottom, t.count(0), true)
	case 'T':
		// With five parameters this is a mouse highlight sequence.
		if len(t.fields) <= 1 {
			t.scrollDown(t.top, t.bottom, t.count(0))
		}
	case 'X':
		t.wrapNext = false
		t.eraseCells(t.y, t.x, min(t.x+t.count(0), t.cols))
	case 'Z':
		t.backTab(t.count(0))
	case 'b':
		if t.last != 0 {
			for n := min(t.count(0), t.rows*t.cols); n > 0; n-- {
				t.print(t.last)
			}
		}
	case 'c':
		if t.arg(0, 0) == 0 {
			t.replyf("\x1b[?62;22c")
		}
	case 'd':
		t.moveTo(t.count(0)-1, t.x)
	case 'g':
		switch t.arg(0, 0) {
		case 0:
			t.tabs[t.x] = false
		case 3:
			for i := range t.tabs {
				t.tabs[i] = false
			}
		}
	case 'h', 'l':
		for i := range t.fields {
			if t.arg(i, 0) == 4 {
				t.insert = final == 'h'
			}
		}
	case 'm':
		t.sgr()
	case 'n':
		switch t.arg(0, 0) {
		case 5:
			t.replyf("\x1b[0n")
		case 6:
			row, col := t.reportPosition()
			t.replyf("\x1b[%d;%dR", row, col)
		}
	case 'r':
		top, bottom := t.count(0)-1, t.arg(1, t.rows)
		if bottom <= 0 {
			bottom = t.rows
		}
		bottom = min(bottom, t.rows) - 1
		if top < bottom {
			t.top, t.bottom = top, bottom
			t.home()
		}
	case 's':
		if len(t.fields) == 0 {
			t.saveCursor()
		}
	case 't':
		switch t.arg(0, 0) {
		case 18:
			t.replyf("\x1b[8;%d;%dt", t.rows, t.cols)
		case 14:
			t.replyf("\x1b[4;%d;%dt", t.rows*16, t.cols*8)
		case 16:
			t.replyf("\x1b[6;16;8t")
		}
	case 'u':
		if len(t.fields) == 0 {
			t.restoreCursor()
		}
	}
}

// reportPosition returns the 1-based cursor position for a report, relative
// to the scroll region in origin mode.
func (t *Terminal) reportPosition() (row, col int) {
	row = t.y + 1
	if t.origin {
		row = t.y - t.top + 1
	}
	return row, t.x + 1
}

func modeState(on bool) int {
	if on {
		return 1
	}
	return 2
}

// privateModeState answers DECRQM for a DEC private mode: 1 set, 2 reset,
// 0 not recognised.
func (t *Terminal) privateModeState(mode int) int {
	switch mode {
	case 1:
		return modeState(t.appCursor)
	case 6:
		return modeState(t.origin)
	case 7:
		return modeState(t.autowrap)
	case 25:
		return modeState(t.cursorVisible)
	case 47, 1047, 1049:
		return modeState(t.active == 1)
	case 2004:
		return modeState(t.bracketedPaste)
	case 2026:
		return modeState(t.synchronized)
	}
	return 0
}

// setPrivateMode handles DECSET and DECRST for one mode.
func (t *Terminal) setPrivateMode(mode int, on bool) {
	switch mode {
	case 1:
		t.appCursor = on
	case 6:
		t.origin = on
		t.home()
	case 7:
		t.autowrap = on
		if !on {
			t.wrapNext = false
		}
	case 25:
		t.cursorVisible = on
	case 47:
		t.switchScreen(on)
	case 1047:
		if on {
			t.switchScreen(true)
		} else {
			if t.active == 1 {
				t.clearGrid(1)
			}
			t.switchScreen(false)
		}
	case 1048:
		if on {
			t.saveCursor()
		} else {
			t.restoreCursor()
		}
	case 1049:
		if on {
			if t.active == 0 {
				t.saveCursor()
				t.switchScreen(true)
			}
			t.clearGrid(1)
		} else if t.active == 1 {
			t.switchScreen(false)
			t.restoreCursor()
		}
	case 2004:
		t.bracketedPaste = on
	case 2026:
		t.synchronized = on
	}
	// Mouse tracking, focus reporting and the rest are ignored.
}

// oscDispatch handles an operating system command. term is the terminator
// the program used, which replies mirror.
func (t *Terminal) oscDispatch(term string) {
	if t.oscOver {
		return
	}
	s := string(t.osc)
	cmd, rest, _ := strings.Cut(s, ";")
	switch cmd {
	case "0", "2":
		t.title = rest
	case "9":
		if strings.HasPrefix(rest, "4;") || rest == "4" {
			t.progress = rest
		}
	case "10", "11", "12":
		base, _ := strconv.Atoi(cmd)
		for i, q := range strings.Split(rest, ";") {
			if q != "?" || base+i > 19 {
				continue
			}
			switch base + i {
			case 10, 12:
				t.replyf("\x1b]%d;rgb:ffff/ffff/ffff%s", base+i, term)
			case 11:
				t.replyf("\x1b]%d;rgb:0000/0000/0000%s", base+i, term)
			}
		}
	case "4":
		parts := strings.Split(rest, ";")
		for i := 0; i+1 < len(parts); i += 2 {
			if parts[i+1] != "?" {
				continue
			}
			n, err := strconv.Atoi(parts[i])
			if err != nil || n < 0 || n > 255 {
				continue
			}
			r, g, b := paletteRGB(n)
			t.replyf("\x1b]4;%d;rgb:%04x/%04x/%04x%s", n, r*0x101, g*0x101, b*0x101, term)
		}
	}
}
