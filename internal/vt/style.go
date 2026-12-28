package vt

import (
	"strconv"
	"strings"
)

// color is a cell colour. The top byte holds the kind and the low 24 bits the
// value: a basic colour index (0-15), a 256-colour palette index, or packed
// RGB. Zero is the terminal's default colour.
type color uint32

const (
	colorDefault uint32 = iota << 24
	colorBasic
	colorPalette
	colorRGB
)

func basicColor(i int) color   { return color(colorBasic | uint32(i)) }
func paletteColor(i int) color { return color(colorPalette | uint32(clampByte(i))) }
func rgbColor(r, g, b int) color {
	return color(colorRGB | uint32(clampByte(r))<<16 | uint32(clampByte(g))<<8 | uint32(clampByte(b)))
}

func (c color) kind() uint32 { return uint32(c) & 0xff000000 }
func (c color) value() int   { return int(uint32(c) & 0x00ffffff) }

func clampByte(v int) int { return min(max(v, 0), 255) }

// attr is a set of text attributes.
type attr uint8

const (
	attrBold attr = 1 << iota
	attrDim
	attrItalic
	attrUnderline
	attrReverse
	attrStrike
)

// style is the SGR state applied to a cell. The zero style is the default.
type style struct {
	fg, bg color
	at     attr
}

// field is one parameter of a control sequence with its colon-separated
// subparameters. An omitted subparameter is -1.
type field struct {
	v [6]int
	n int
}

// sgr applies Select Graphic Rendition to the pen.
func (t *Terminal) sgr() {
	fields := t.fields
	if len(fields) == 0 {
		t.pen = style{}
		return
	}
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		v := max(f.v[0], 0)
		switch {
		case v == 0:
			t.pen = style{}
		case v == 1:
			t.pen.at |= attrBold
		case v == 2:
			t.pen.at |= attrDim
		case v == 3:
			t.pen.at |= attrItalic
		case v == 4:
			// 4:0 turns underline off; 4:1 to 4:5 pick an underline style.
			if f.n > 1 && f.v[1] == 0 {
				t.pen.at &^= attrUnderline
			} else {
				t.pen.at |= attrUnderline
			}
		case v == 7:
			t.pen.at |= attrReverse
		case v == 9:
			t.pen.at |= attrStrike
		case v == 21:
			t.pen.at |= attrUnderline
		case v == 22:
			t.pen.at &^= attrBold | attrDim
		case v == 23:
			t.pen.at &^= attrItalic
		case v == 24:
			t.pen.at &^= attrUnderline
		case v == 27:
			t.pen.at &^= attrReverse
		case v == 29:
			t.pen.at &^= attrStrike
		case v >= 30 && v <= 37:
			t.pen.fg = basicColor(v - 30)
		case v == 39:
			t.pen.fg = 0
		case v >= 40 && v <= 47:
			t.pen.bg = basicColor(v - 40)
		case v == 49:
			t.pen.bg = 0
		case v >= 90 && v <= 97:
			t.pen.fg = basicColor(v - 90 + 8)
		case v >= 100 && v <= 107:
			t.pen.bg = basicColor(v - 100 + 8)
		case v == 38 || v == 48 || v == 58:
			var c color
			var ok bool
			if f.n > 1 {
				c, ok = colonColor(f)
			} else {
				var used int
				c, used, ok = semicolonColor(fields[i+1:])
				i += used
			}
			if !ok {
				continue
			}
			switch v {
			case 38:
				t.pen.fg = c
			case 48:
				t.pen.bg = c
			}
			// 58 sets the underline colour, which is not kept.
		}
	}
}

// colonColor reads an extended colour written with subparameters:
// 38:5:n, 38:2:r:g:b or 38:2:colorspace:r:g:b.
func colonColor(f field) (color, bool) {
	sub := func(i int) int { return max(f.v[i], 0) }
	switch sub(1) {
	case 5:
		if f.n >= 3 {
			return paletteColor(sub(2)), true
		}
	case 2:
		switch {
		case f.n >= 6:
			return rgbColor(sub(3), sub(4), sub(5)), true
		case f.n == 5:
			return rgbColor(sub(2), sub(3), sub(4)), true
		}
	}
	return 0, false
}

// semicolonColor reads an extended colour written as separate parameters
// (38;5;n or 38;2;r;g;b) and reports how many parameters it used.
func semicolonColor(rest []field) (color, int, bool) {
	if len(rest) == 0 {
		return 0, 0, false
	}
	switch max(rest[0].v[0], 0) {
	case 5:
		if len(rest) >= 2 {
			return paletteColor(max(rest[1].v[0], 0)), 2, true
		}
		return 0, len(rest), false
	case 2:
		if len(rest) >= 4 {
			return rgbColor(max(rest[1].v[0], 0), max(rest[2].v[0], 0), max(rest[3].v[0], 0)), 4, true
		}
		return 0, len(rest), false
	}
	return 0, 1, false
}

// writeSGR writes the escape sequences that select s, starting from a reset:
// one sequence per attribute, then the foreground, then the background.
func writeSGR(b *strings.Builder, s style) {
	b.WriteString("\x1b[0m")
	for _, a := range [...]struct {
		bit  attr
		code string
	}{
		{attrBold, "1"}, {attrDim, "2"}, {attrItalic, "3"},
		{attrUnderline, "4"}, {attrReverse, "7"}, {attrStrike, "9"},
	} {
		if s.at&a.bit != 0 {
			b.WriteString("\x1b[")
			b.WriteString(a.code)
			b.WriteByte('m')
		}
	}
	writeColor(b, s.fg, 30, 90, 38)
	writeColor(b, s.bg, 40, 100, 48)
}

// writeColor writes one colour: base and bright are the first codes of the
// basic and bright 8-colour ranges, ext the extended-colour introducer.
func writeColor(b *strings.Builder, c color, base, bright, ext int) {
	v := c.value()
	switch c.kind() {
	case colorBasic:
		code := base + v
		if v >= 8 {
			code = bright + v - 8
		}
		b.WriteString("\x1b[")
		b.WriteString(strconv.Itoa(code))
		b.WriteByte('m')
	case colorPalette:
		b.WriteString("\x1b[")
		b.WriteString(strconv.Itoa(ext))
		b.WriteString(";5;")
		b.WriteString(strconv.Itoa(v))
		b.WriteByte('m')
	case colorRGB:
		b.WriteString("\x1b[")
		b.WriteString(strconv.Itoa(ext))
		b.WriteString(";2;")
		b.WriteString(strconv.Itoa(v >> 16 & 0xff))
		b.WriteByte(';')
		b.WriteString(strconv.Itoa(v >> 8 & 0xff))
		b.WriteByte(';')
		b.WriteString(strconv.Itoa(v & 0xff))
		b.WriteByte('m')
	}
}

// basic16 is xterm's default 16-colour palette.
var basic16 = [16][3]int{
	{0x00, 0x00, 0x00}, {0xcd, 0x00, 0x00}, {0x00, 0xcd, 0x00}, {0xcd, 0xcd, 0x00},
	{0x00, 0x00, 0xee}, {0xcd, 0x00, 0xcd}, {0x00, 0xcd, 0xcd}, {0xe5, 0xe5, 0xe5},
	{0x7f, 0x7f, 0x7f}, {0xff, 0x00, 0x00}, {0x00, 0xff, 0x00}, {0xff, 0xff, 0x00},
	{0x5c, 0x5c, 0xff}, {0xff, 0x00, 0xff}, {0x00, 0xff, 0xff}, {0xff, 0xff, 0xff},
}

// paletteRGB returns xterm's default value for a 256-colour palette entry.
func paletteRGB(i int) (r, g, b int) {
	switch {
	case i < 16:
		c := basic16[i]
		return c[0], c[1], c[2]
	case i < 232:
		levels := [6]int{0, 95, 135, 175, 215, 255}
		i -= 16
		return levels[i/36], levels[i/6%6], levels[i%6]
	default:
		v := 8 + 10*(i-232)
		return v, v, v
	}
}
