package termhost

import "testing"

func TestEncodeKey(t *testing.T) {
	cases := []struct {
		name      string
		appCursor bool
		want      string
	}{
		{"Enter", false, "\r"},
		{"enter", false, "\r"},
		{"Escape", false, "\x1b"},
		{"esc", false, "\x1b"},
		{"Tab", false, "\t"},
		{"shift+tab", false, "\x1b[Z"},
		{"BackSpace", false, "\x7f"},
		{"backspace", false, "\x7f"},
		{"space", false, " "},
		{"Up", false, "\x1b[A"},
		{"down", false, "\x1b[B"},
		{"Right", true, "\x1bOC"},
		{"left", true, "\x1bOD"},
		{"ctrl+c", false, "\x03"},
		{"ctrl+d", false, "\x04"},
		{"alt+enter", false, "\x1b\r"},
		{"shift+up", false, "\x1b[1;2A"},
		{"ctrl+right", false, "\x1b[1;5C"},
		{"F1", false, "\x1bOP"},
		{"f5", false, "\x1b[15~"},
		{"1", false, "1"},
		{"y", false, "y"},
		{"é", false, "é"},
	}
	for _, c := range cases {
		got, err := encodeKey(c.name, c.appCursor)
		if err != nil {
			t.Errorf("encodeKey(%q): %v", c.name, err)
			continue
		}
		if string(got) != c.want {
			t.Errorf("encodeKey(%q, %v) = %q, want %q", c.name, c.appCursor, got, c.want)
		}
	}
}

func TestEncodeKeyRejectsUnknown(t *testing.T) {
	for _, name := range []string{"", "Hyper", "ctrl+", "nonsense+x"} {
		if got, err := encodeKey(name, false); err == nil {
			t.Errorf("encodeKey(%q) = %q, want an error", name, got)
		}
	}
}
