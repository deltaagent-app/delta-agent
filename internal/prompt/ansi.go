package prompt

import (
	"strconv"
	"strings"
)

// style is the SGR state of one terminal cell. Only the attributes that
// distinguish a highlighted option from its siblings are tracked.
type style struct {
	fg, bg  string
	bold    bool
	dim     bool
	reverse bool
}

// line is one row of a pane capture: its text and the style of each rune.
type line struct {
	text   []rune
	styles []style
	// gutter is set when an OpenCode-style "┃" gutter was stripped from it.
	gutter bool
	// bg is the background of the first column, which a blank row keeps too.
	bg string
}

func (l line) String() string { return string(l.text) }

// slice returns the runes of l in [from, to), clamped to the line.
func (l line) slice(from, to int) line {
	from, to = max(0, min(from, len(l.text))), max(0, min(to, len(l.text)))
	if from >= to {
		return line{}
	}
	return line{text: l.text[from:to], styles: l.styles[from:to], gutter: l.gutter}
}

// styleAt returns the style of the rune at col, or the zero style.
func (l line) styleAt(col int) style {
	if col < 0 || col >= len(l.styles) {
		return style{}
	}
	return l.styles[col]
}

// splitStyled turns a capture into lines, interpreting SGR escapes and
// dropping every other control sequence. It reports whether the capture had
// any styling at all, so callers know whether style comparisons mean anything.
func splitStyled(capture string) ([]line, bool) {
	var (
		lines  []line
		cur    line
		st     style
		styled bool
	)
	rs := []rune(capture)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == 0x1b:
			var sgr bool
			i, sgr = consumeEscape(rs, i, &st)
			styled = styled || sgr
		case r == '\n':
			lines = append(lines, cur)
			cur = line{}
		case r == '\t':
			cur.text = append(cur.text, ' ')
			cur.styles = append(cur.styles, st)
		case r < 0x20 || r == 0x7f:
			// \r and other controls carry no text.
		default:
			cur.text = append(cur.text, r)
			cur.styles = append(cur.styles, st)
		}
	}
	lines = append(lines, cur)
	for i := range lines {
		lines[i].bg = lines[i].styleAt(0).bg
		lines[i] = trimRight(lines[i])
		lines[i] = stripGutter(lines[i])
	}
	return lines, styled
}

// consumeEscape skips the escape sequence starting at rs[i] and applies it to
// st when it is SGR. It returns the index of the sequence's last rune.
func consumeEscape(rs []rune, i int, st *style) (int, bool) {
	if i+1 >= len(rs) {
		return i, false
	}
	switch rs[i+1] {
	case '[':
		j := i + 2
		for j < len(rs) && (rs[j] < 0x40 || rs[j] > 0x7e) {
			j++
		}
		if j >= len(rs) {
			return len(rs) - 1, false
		}
		if rs[j] == 'm' {
			applySGR(string(rs[i+2:j]), st)
			return j, true
		}
		return j, false
	case ']':
		// OSC: ends at BEL or ESC \.
		for j := i + 2; j < len(rs); j++ {
			if rs[j] == 0x07 {
				return j, false
			}
			if rs[j] == 0x1b && j+1 < len(rs) && rs[j+1] == '\\' {
				return j + 1, false
			}
		}
		return len(rs) - 1, false
	default:
		return i + 1, false
	}
}

func applySGR(params string, st *style) {
	if params == "" {
		*st = style{}
		return
	}
	codes := strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' })
	for k := 0; k < len(codes); k++ {
		n, err := strconv.Atoi(codes[k])
		if err != nil {
			continue
		}
		switch {
		case n == 0:
			*st = style{}
		case n == 1:
			st.bold = true
		case n == 2:
			st.dim = true
		case n == 22:
			st.bold, st.dim = false, false
		case n == 7:
			st.reverse = true
		case n == 27:
			st.reverse = false
		case n >= 30 && n <= 37, n >= 90 && n <= 97:
			st.fg = codes[k]
		case n == 39:
			st.fg = ""
		case n >= 40 && n <= 47, n >= 100 && n <= 107:
			st.bg = codes[k]
		case n == 49:
			st.bg = ""
		case n == 38 || n == 48:
			color, used := extendedColor(codes[k+1:])
			if n == 38 {
				st.fg = color
			} else {
				st.bg = color
			}
			k += used
		}
	}
}

// extendedColor reads the arguments of a 38/48 SGR code: "5;n" or "2;r;g;b".
func extendedColor(args []string) (string, int) {
	if len(args) >= 2 && args[0] == "5" {
		return "5;" + args[1], 2
	}
	if len(args) >= 4 && args[0] == "2" {
		return "2;" + args[1] + ";" + args[2] + ";" + args[3], 4
	}
	return "", len(args)
}

func trimRight(l line) line {
	n := len(l.text)
	for n > 0 && l.text[n-1] == ' ' {
		n--
	}
	l.text, l.styles = l.text[:n], l.styles[:n]
	return l
}

// stripGutter removes OpenCode's heavy left gutter ("  ┃  text") so its
// dialogs parse like every other agent's.
func stripGutter(l line) line {
	i := 0
	for i < len(l.text) && l.text[i] == ' ' {
		i++
	}
	if i >= len(l.text) || l.text[i] != '┃' {
		return l
	}
	i++
	for k := 0; k < 2 && i < len(l.text) && l.text[i] == ' '; k++ {
		i++
	}
	return line{text: l.text[i:], styles: l.styles[i:], gutter: true}
}

// muted reports whether most visible runes of l are drawn dim or in a gray
// foreground: how agents render an option's description, as opposed to the
// continuation of a wrapped label.
func (l line) muted() bool {
	visible, quiet := 0, 0
	for i, r := range l.text {
		if r == ' ' {
			continue
		}
		visible++
		if s := l.styles[i]; s.dim || isGray(s.fg) {
			quiet++
		}
	}
	return visible > 0 && quiet*2 > visible
}

// isGray reports whether an SGR foreground is a mid or dark gray.
func isGray(fg string) bool {
	switch fg {
	case "90", "37", "30":
		return true
	}
	if rest, ok := strings.CutPrefix(fg, "2;"); ok {
		parts := strings.Split(rest, ";")
		if len(parts) != 3 {
			return false
		}
		r, _ := strconv.Atoi(parts[0])
		g, _ := strconv.Atoi(parts[1])
		b, _ := strconv.Atoi(parts[2])
		return r == g && g == b && r <= 180
	}
	if rest, ok := strings.CutPrefix(fg, "5;"); ok {
		n, _ := strconv.Atoi(rest)
		return n >= 232 && n <= 250
	}
	return false
}

// Plain returns capture as text without escape sequences or OpenCode's gutter,
// with trailing blank lines removed.
func Plain(capture string) string {
	lines, _ := splitStyled(capture)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.String()
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n ")
}
