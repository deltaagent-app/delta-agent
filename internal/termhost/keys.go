package termhost

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// encodeKey turns one key name, as agent.send_keys and pane.send_input take
// them ("enter", "esc", "down", "ctrl+c", "shift+tab", "1", "a", …), into the
// bytes a terminal sends when that key is pressed. appCursor selects the
// application cursor-key encoding an agent can switch on (DECCKM), in which
// arrows, Home and End are sent as SS3 rather than CSI sequences.
func encodeKey(name string, appCursor bool) ([]byte, error) {
	if name == "" {
		return nil, fmt.Errorf("empty key")
	}
	// A single character is typed as is, whatever its case.
	if utf8.RuneCountInString(name) == 1 {
		return []byte(name), nil
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	mods, base := splitModifiers(lower)
	if base == "" {
		return nil, fmt.Errorf("unknown key %q", name)
	}

	// Keys with their own modified forms first.
	if code, final, ok := cursorKey(base); ok {
		if mods == 0 {
			if appCursor && code == "1" {
				return []byte("\x1bO" + final), nil
			}
			if code == "1" {
				return []byte("\x1b[" + final), nil
			}
			return []byte("\x1b[" + code + final), nil
		}
		return []byte("\x1b[" + code + ";" + strconv.Itoa(1+mods) + final), nil
	}
	if seq, ok := functionKey(base); ok && mods == 0 {
		return []byte(seq), nil
	}

	switch base {
	case "tab":
		switch mods {
		case 0:
			return []byte("\t"), nil
		case modShift:
			return []byte("\x1b[Z"), nil
		}
	case "enter", "return", "cr":
		switch mods {
		case 0:
			return []byte("\r"), nil
		case modAlt:
			return []byte("\x1b\r"), nil
		}
	case "esc", "escape":
		if mods == 0 {
			return []byte("\x1b"), nil
		}
	case "backspace", "bs", "bspace":
		switch mods {
		case 0:
			return []byte("\x7f"), nil
		case modAlt:
			return []byte("\x1b\x7f"), nil
		case modCtrl:
			return []byte("\x08"), nil
		}
	case "space", "spc":
		switch mods {
		case 0:
			return []byte(" "), nil
		case modCtrl:
			return []byte{0}, nil
		case modAlt:
			return []byte("\x1b "), nil
		}
	case "linefeed", "lf":
		if mods == 0 {
			return []byte("\n"), nil
		}
	}

	// A modified single character: ctrl+c, alt+b, shift+a.
	if utf8.RuneCountInString(base) == 1 {
		r, _ := utf8.DecodeRuneInString(base)
		out := []byte(base)
		if mods&modShift != 0 {
			out = []byte(strings.ToUpper(base))
		}
		if mods&modCtrl != 0 {
			c, ok := ctrlByte(r)
			if !ok {
				return nil, fmt.Errorf("unknown key %q", name)
			}
			out = []byte{c}
		}
		if mods&modAlt != 0 {
			out = append([]byte{0x1b}, out...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown key %q", name)
}

// Modifier bits, numbered as the xterm modifier parameter minus one.
const (
	modShift = 1
	modAlt   = 2
	modCtrl  = 4
)

// splitModifiers peels "ctrl+", "alt+"/"meta+"/"option+" and "shift+"
// prefixes off a lower-cased key name. "ctrl++" names the plus key.
func splitModifiers(name string) (int, string) {
	mods := 0
	for {
		prefix, rest, ok := strings.Cut(name, "+")
		if !ok || rest == "" {
			return mods, name
		}
		switch prefix {
		case "ctrl", "control", "c":
			mods |= modCtrl
		case "alt", "meta", "option", "opt", "m":
			mods |= modAlt
		case "shift", "s":
			mods |= modShift
		default:
			return mods, name
		}
		name = rest
	}
}

// cursorKey returns the CSI parameter and final byte of a cursor or editing
// key. A parameter of "1" marks the keys whose unmodified form has none.
func cursorKey(name string) (code, final string, ok bool) {
	switch name {
	case "up":
		return "1", "A", true
	case "down":
		return "1", "B", true
	case "right":
		return "1", "C", true
	case "left":
		return "1", "D", true
	case "home":
		return "1", "H", true
	case "end":
		return "1", "F", true
	case "insert", "ins":
		return "2", "~", true
	case "delete", "del":
		return "3", "~", true
	case "pageup", "pgup", "page_up", "ppage":
		return "5", "~", true
	case "pagedown", "pgdn", "page_down", "npage":
		return "6", "~", true
	}
	return "", "", false
}

// functionKey returns the xterm sequence of F1 to F12.
func functionKey(name string) (string, bool) {
	switch name {
	case "f1":
		return "\x1bOP", true
	case "f2":
		return "\x1bOQ", true
	case "f3":
		return "\x1bOR", true
	case "f4":
		return "\x1bOS", true
	case "f5":
		return "\x1b[15~", true
	case "f6":
		return "\x1b[17~", true
	case "f7":
		return "\x1b[18~", true
	case "f8":
		return "\x1b[19~", true
	case "f9":
		return "\x1b[20~", true
	case "f10":
		return "\x1b[21~", true
	case "f11":
		return "\x1b[23~", true
	case "f12":
		return "\x1b[24~", true
	}
	return "", false
}

// ctrlByte returns the control character Ctrl+r produces.
func ctrlByte(r rune) (byte, bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return byte(r-'a') + 1, true
	case r == '@' || r == ' ' || r == '2':
		return 0, true
	case r == '[' || r == '3':
		return 0x1b, true
	case r == '\\' || r == '4':
		return 0x1c, true
	case r == ']' || r == '5':
		return 0x1d, true
	case r == '^' || r == '6':
		return 0x1e, true
	case r == '_' || r == '-' || r == '7':
		return 0x1f, true
	case r == '?' || r == '8':
		return 0x7f, true
	}
	return 0, false
}
