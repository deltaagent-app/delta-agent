package vt

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// term returns a terminal and the buffer its replies are written to.
func term(rows, cols int) (*Terminal, *bytes.Buffer) {
	var replies bytes.Buffer
	t := New(rows, cols, Options{Reply: func(b []byte) { replies.Write(b) }})
	return t, &replies
}

func feed(t *Terminal, s string) {
	if n, err := t.Write([]byte(s)); n != len(s) || err != nil {
		panic("Write must consume everything")
	}
}

func TestScreenText(t *testing.T) {
	tests := []struct {
		name       string
		rows, cols int
		in         string
		want       string
	}{
		{"plain", 3, 10, "hello", "hello"},
		{"crlf", 3, 10, "ab\r\ncd", "ab\ncd"},
		{"lf keeps column", 3, 10, "ab\ncd", "ab\n  cd"},
		{"carriage return overwrites", 3, 10, "abcdef\rXY", "XYcdef"},
		{"autowrap", 3, 4, "abcdefg", "abcd\nefg"},
		{"pending wrap then CR stays on row", 3, 4, "abcd\rX", "Xbcd"},
		{"pending wrap then LF", 3, 4, "abcd\r\nX", "abcd\nX"},
		{"no autowrap overwrites last column", 3, 4, "\x1b[?7labcdef", "abcf"},
		{"backspace", 3, 10, "abc\b\bX", "aXc"},
		{"tab stops", 2, 20, "a\tb\tc", "a       b       c"},
		{"tab clamps at last column", 1, 10, "abc\t\tX", "abc      X"},
		{"cursor position", 4, 10, "\x1b[2;3HX\x1b[4;1HY", "\n  X\n\nY"},
		{"cursor relative moves", 4, 10, "\x1b[3;5H\x1b[AU\x1b[2BD\x1b[3DL\x1b[2CR", "\n    U\n\n   L DR"},
		{"cursor moves clamp", 3, 5, "\x1b[99;99HX\x1b[99AY\x1b[99DZ", "Z   Y\n\n    X"},
		{"CHA and VPA", 3, 10, "\x1b[5GX\x1b[3dY", "    X\n\n     Y"},
		{"CNL and CPL", 4, 10, "ab\x1b[2Ecd\x1b[Fef", "ab\nef\ncd"},
		{"erase to end of line", 2, 10, "abcdef\x1b[1;3H\x1b[K", "ab"},
		{"erase to start of line", 2, 10, "abcdef\x1b[1;3H\x1b[1K", "   def"},
		{"erase whole line", 2, 10, "abcdef\x1b[2K", ""},
		{"erase below", 3, 10, "aaa\r\nbbb\r\nccc\x1b[2;2H\x1b[J", "aaa\nb"},
		{"erase above", 3, 10, "aaa\r\nbbb\r\nccc\x1b[2;2H\x1b[1J", "\n  b\nccc"},
		{"erase screen", 3, 10, "aaa\r\nbbb\x1b[2J", ""},
		{"erase chars", 2, 10, "abcdef\x1b[1;2H\x1b[3X", "a   ef"},
		{"insert chars", 2, 6, "abcdef\x1b[1;2H\x1b[2@", "a  bcd"},
		{"delete chars", 2, 6, "abcdef\x1b[1;2H\x1b[2P", "adef"},
		{"insert mode", 2, 6, "abcd\x1b[1;2H\x1b[4hXY\x1b[4l", "aXYbcd"},
		{"repeat", 2, 10, "x\x1b[3b", "xxxx"},
		{"save and restore", 3, 10, "\x1b[2;3H\x1b7\x1b[1;1HA\x1b8B", "A\n  B"},
		{"SCO save and restore", 3, 10, "\x1b[2;3H\x1b[s\x1b[1;1HA\x1b[uB", "A\n  B"},
		{"reverse index at top scrolls down", 3, 10, "aaa\r\nbbb\x1b[H\x1bMx", "x\naaa\nbbb"},
		{"next line", 3, 10, "ab\x1bEcd", "ab\ncd"},
		{"DEC line drawing", 2, 10, "\x1b(0lqqk\x1b(Bx", "┌──┐x"},
		{"shift out selects G1", 2, 10, "\x1b)0a\x0eq\x0fq", "a─q"},
		{"stray controls ignored", 2, 10, "a\x07\x00\x7fb", "ab"},
		{"invalid utf8 replaced", 2, 10, "a\xffb\xe2(c", "a�b�(c"},
		{"full reset", 3, 10, "abc\x1b[31m\x1bcX", "X"},
		{"unknown CSI ignored", 2, 10, "a\x1b[?1000h\x1b[>4;2m\x1b[0%mb", "ab"},
		{"DCS and APC swallowed", 2, 10, "a\x1bPzz\x1b\\b\x1b_Gx=1\x1b\\c", "abc"},
		{"OSC ends at ESC without backslash", 2, 10, "a\x1b]0;t\x1b[1mb", "ab"},
		{"C0 inside CSI executes", 2, 10, "ab\x1b[\r1;1HX", "Xb"},
		{"cancel aborts sequence", 2, 10, "a\x1b[3\x18b", "ab"},
		{"selective erase acts as erase", 2, 10, "abcdef\x1b[1;3H\x1b[?K", "ab"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := term(tc.rows, tc.cols)
			feed(vt, tc.in)
			if got := vt.Visible(false); got != tc.want {
				t.Errorf("Visible = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScrollbackAndRecent(t *testing.T) {
	vt, _ := term(3, 5)
	feed(vt, "abcdefgh\r\nij\r\nkl\r\nmn")
	checks := []struct {
		name      string
		lines     int
		unwrapped bool
		want      string
	}{
		{"all rows", 0, false, "abcde\nfgh\nij\nkl\nmn"},
		{"last rows", 3, false, "ij\nkl\nmn"},
		{"unwrapped joins soft wraps", 0, true, "abcdefgh\nij\nkl\nmn"},
		{"unwrapped counts logical lines", 4, true, "abcdefgh\nij\nkl\nmn"},
		{"unwrapped limit", 2, true, "kl\nmn"},
	}
	if got := vt.Visible(false); got != "ij\nkl\nmn" {
		t.Fatalf("Visible = %q", got)
	}
	for _, c := range checks {
		if got := vt.Recent(c.lines, c.unwrapped, false); got != c.want {
			t.Errorf("%s: Recent(%d, %v) = %q, want %q", c.name, c.lines, c.unwrapped, got, c.want)
		}
	}
}

func TestRecentUnwrapKeepsSpaceAtWrap(t *testing.T) {
	vt, _ := term(3, 6)
	feed(vt, "hello world")
	if got := vt.Recent(0, true, false); got != "hello world" {
		t.Errorf("Recent unwrapped = %q", got)
	}
	if got := vt.Recent(0, false, false); got != "hello\nworld" {
		t.Errorf("Recent wrapped = %q", got)
	}
	// An erased tail ends the logical line.
	feed(vt, "\x1b[1;3H\x1b[K")
	if got := vt.Recent(0, true, false); got != "he\nworld" {
		t.Errorf("Recent after erase = %q", got)
	}
}

func TestScrollbackLimit(t *testing.T) {
	vt := New(2, 10, Options{Scrollback: 3})
	for _, s := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		feed(vt, s+"\r\n")
	}
	if got := vt.Recent(0, false, false); got != "4\n5\n6\n7" {
		t.Errorf("Recent = %q", got)
	}
	feed(vt, "\x1b[3J")
	if got := vt.Recent(0, false, false); got != "7" {
		t.Errorf("Recent after ED 3 = %q", got)
	}
}

func TestScrollRegions(t *testing.T) {
	const five = "1\r\n2\r\n3\r\n4\r\n5"
	tests := []struct {
		name    string
		in      string
		visible string
		recent  string
	}{
		{
			name:    "insert lines inside region",
			in:      five + "\x1b[2;4r\x1b[3;1H\x1b[L",
			visible: "1\n2\n\n3\n5",
			recent:  "1\n2\n\n3\n5",
		},
		{
			name:    "delete lines inside region",
			in:      five + "\x1b[2;4r\x1b[2;1H\x1b[2M",
			visible: "1\n4\n\n\n5",
			recent:  "1\n4\n\n\n5",
		},
		{
			name:    "insert lines outside region ignored",
			in:      five + "\x1b[2;4r\x1b[5;1H\x1b[L",
			visible: "1\n2\n3\n4\n5",
			recent:  "1\n2\n3\n4\n5",
		},
		{
			name:    "index at region bottom scrolls region only",
			in:      five + "\x1b[2;4r\x1b[4;1H\nx",
			visible: "1\n3\n4\nx\n5",
			recent:  "1\n3\n4\nx\n5",
		},
		{
			// Codex keeps an inline viewport at the bottom and scrolls the
			// rows above it; those rows must reach scrollback.
			name:    "region at top feeds scrollback",
			in:      five + "\x1b[1;3r\x1b[3;1H\r\nA\r\nB",
			visible: "3\nA\nB\n4\n5",
			recent:  "1\n2\n3\nA\nB\n4\n5",
		},
		{
			name:    "scroll up feeds scrollback",
			in:      five + "\x1b[2S",
			visible: "3\n4\n5",
			recent:  "1\n2\n3\n4\n5",
		},
		{
			name:    "scroll down",
			in:      five + "\x1b[2T",
			visible: "\n\n1\n2\n3",
			recent:  "\n\n1\n2\n3",
		},
		{
			name:    "reverse index at region top",
			in:      five + "\x1b[2;4r\x1b[2;1H\x1bMx",
			visible: "1\nx\n2\n3\n5",
			recent:  "1\nx\n2\n3\n5",
		},
		{
			name:    "origin mode addresses the region",
			in:      five + "\x1b[2;4r\x1b[?6h\x1b[1;1HX\x1b[9;1HY",
			visible: "1\nX\n3\nY\n5",
			recent:  "1\nX\n3\nY\n5",
		},
		{
			name:    "invalid region ignored",
			in:      five + "\x1b[4;2r\x1b[5;1H\nz",
			visible: "2\n3\n4\n5\nz",
			recent:  "1\n2\n3\n4\n5\nz",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := term(5, 10)
			feed(vt, tc.in)
			if got := vt.Visible(false); got != tc.visible {
				t.Errorf("Visible = %q, want %q", got, tc.visible)
			}
			if got := vt.Recent(0, false, false); got != tc.recent {
				t.Errorf("Recent = %q, want %q", got, tc.recent)
			}
		})
	}
}

func TestAltScreen(t *testing.T) {
	vt, _ := term(3, 10)
	feed(vt, "main1\r\nmain2\x1b[1;3H")
	feed(vt, "\x1b[?1049h")
	if !vt.AltScreen() {
		t.Fatal("alt screen not active")
	}
	if got := vt.Visible(false); got != "" {
		t.Fatalf("alt screen not cleared: %q", got)
	}
	feed(vt, "\x1b[2;1Halt\r\n\r\n\r\nscrolled")
	if got := vt.Visible(false); got != "\n\nscrolled" {
		t.Errorf("alt Visible = %q", got)
	}
	// The alternate screen keeps no scrollback; Recent reads its rows only.
	if got := vt.Recent(0, false, false); got != "\n\nscrolled" {
		t.Errorf("alt Recent = %q", got)
	}
	feed(vt, "\x1b[?1049l")
	if vt.AltScreen() {
		t.Fatal("alt screen still active")
	}
	if got := vt.Visible(false); got != "main1\nmain2" {
		t.Errorf("main Visible = %q", got)
	}
	if r, c := vt.Cursor(); r != 0 || c != 2 {
		t.Errorf("cursor = %d,%d, want 0,2", r, c)
	}
	feed(vt, "X")
	if got := vt.Visible(false); got != "maXn1\nmain2" {
		t.Errorf("after restore = %q", got)
	}

	// 1047 clears the alternate screen when leaving it; 47 does not.
	feed(vt, "\x1b[?47hkeep\x1b[?47l\x1b[?47h")
	if got := vt.Visible(false); !strings.Contains(got, "keep") {
		t.Errorf("47 lost the alternate screen: %q", got)
	}
	feed(vt, "\x1b[?47l\x1b[?1047h\x1b[Hgone\x1b[?1047l\x1b[?47h")
	if got := vt.Visible(false); strings.Contains(got, "gone") {
		t.Errorf("1047 kept the alternate screen: %q", got)
	}
}

func TestSGRRendering(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"unstyled", "plain", "plain"},
		{"truecolor bold", " \x1b[1;38;2;255;193;7mAccessing workspace:\x1b[0m",
			" \x1b[0m\x1b[1m\x1b[38;2;255;193;7mAccessing workspace:\x1b[0m"},
		{"colon truecolor", "\x1b[38:2::1:2:3mx", "\x1b[0m\x1b[38;2;1;2;3mx\x1b[0m"},
		{"colon truecolor without colorspace", "\x1b[38:2:1:2:3mx", "\x1b[0m\x1b[38;2;1;2;3mx\x1b[0m"},
		{"palette", "\x1b[38;5;244mx\x1b[48;5;17my", "\x1b[0m\x1b[38;5;244mx\x1b[0m\x1b[38;5;244m\x1b[48;5;17my\x1b[0m"},
		{"basic and bright", "\x1b[31ma\x1b[91mb\x1b[44mc\x1b[104md",
			"\x1b[0m\x1b[31ma\x1b[0m\x1b[91mb\x1b[0m\x1b[91m\x1b[44mc\x1b[0m\x1b[91m\x1b[104md\x1b[0m"},
		{"dim and reverse", "\x1b[2mdim\x1b[22;1;7mrev", "\x1b[0m\x1b[2mdim\x1b[0m\x1b[1m\x1b[7mrev\x1b[0m"},
		{"italic underline strike", "\x1b[3;4;9mx\x1b[23;24;29my", "\x1b[0m\x1b[3m\x1b[4m\x1b[9mx\x1b[0my"},
		{"underline style off", "\x1b[4:3mx\x1b[4:0my", "\x1b[0m\x1b[4mx\x1b[0my"},
		{"default colors reset", "\x1b[31;42mx\x1b[39;49my", "\x1b[0m\x1b[31m\x1b[42mx\x1b[0my"},
		{"empty parameter resets", "\x1b[1mx\x1b[;3my", "\x1b[0m\x1b[1mx\x1b[0m\x1b[3my\x1b[0m"},
		{"underline colour ignored", "\x1b[58;2;1;2;3;1mx", "\x1b[0m\x1b[1mx\x1b[0m"},
		{"reverse padding kept", "\x1b[7mab  \x1b[m", "\x1b[0m\x1b[7mab  \x1b[0m"},
		{"styled padding kept", "\x1b[94m~   \x1b[m", "\x1b[0m\x1b[94m~   \x1b[0m"},
		{"background erase kept", "x\x1b[44m\x1b[K", "x\x1b[0m\x1b[44m" + strings.Repeat(" ", 39) + "\x1b[0m"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := term(2, 40)
			feed(vt, tc.in)
			if got := vt.Visible(true); got != tc.want {
				t.Errorf("Visible(ansi) =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestPlainTrimsStyledPadding(t *testing.T) {
	vt, _ := term(3, 10)
	feed(vt, "\x1b[44mab   \x1b[m\r\n\x1b[44m\x1b[K\x1b[m")
	if got := vt.Visible(false); got != "ab" {
		t.Errorf("Visible = %q", got)
	}
	if got := vt.Visible(true); got != "\x1b[0m\x1b[44mab   \x1b[0m\n\x1b[0m\x1b[44m          \x1b[0m" {
		t.Errorf("Visible(ansi) = %q", got)
	}
}

func TestWideAndCombining(t *testing.T) {
	tests := []struct {
		name string
		cols int
		in   string
		want string
	}{
		{"wide", 10, "a世b", "a世b"},
		{"wide cursor advance", 10, "世\x1b[1;3HX", "世X"},
		{"overwrite tail clears head", 10, "世\x1b[1;2HX", " X"},
		{"overwrite head clears tail", 10, "世\x1b[1;1HX", "X"},
		{"wide wraps at last column", 3, "ab世", "ab\n世"},
		{"combining mark attaches", 10, "éx", "éx"},
		{"variation selector attaches", 10, "✔️ok", "✔️ok"},
		{"combining after wide", 10, "世́x", "世́x"},
		{"combining at pending wrap", 3, "abć", "abć"},
		{"combining with nothing before", 10, "́x", "x"},
		{"erase half of wide", 10, "a世b\x1b[1;3H\x1b[X", "a  b"},
		{"delete before wide", 10, "a世b\x1b[1;1H\x1b[P", "世b"},
		{"insert pushes wide off edge", 4, "ab世\x1b[1;1H\x1b[@", " ab"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := term(3, tc.cols)
			feed(vt, tc.in)
			if got := vt.Visible(false); got != tc.want {
				t.Errorf("Visible = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReplies(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"cursor position", "\x1b[6n", "\x1b[1;1R"},
		{"cursor position after moves", "ab\r\ncde\x1b[6n", "\x1b[2;4R"},
		{"cursor position at pending wrap", "\x1b[1;1H" + strings.Repeat("x", 80) + "\x1b[6n", "\x1b[1;80R"},
		{"cursor position in origin mode", "\x1b[3;5r\x1b[?6h\x1b[2;2H\x1b[6n", "\x1b[2;2R"},
		{"extended cursor position", "\x1b[2;3H\x1b[?6n", "\x1b[?2;3;1R"},
		{"status", "\x1b[5n", "\x1b[0n"},
		{"primary device attributes", "\x1b[c\x1b[0c", "\x1b[?62;22c\x1b[?62;22c"},
		{"secondary device attributes", "\x1b[>c", "\x1b[>1;10;0c"},
		{"tertiary device attributes ignored", "\x1b[=c", ""},
		{"version", "\x1b[>q", "\x1bP>|platform(1)\x1b\\"},
		{"background colour with BEL", "\x1b]11;?\x07", "\x1b]11;rgb:0000/0000/0000\x07"},
		{"background colour with ST", "\x1b]11;?\x1b\\", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
		{"foreground and background", "\x1b]10;?;?\x07", "\x1b]10;rgb:ffff/ffff/ffff\x07\x1b]11;rgb:0000/0000/0000\x07"},
		{"cursor colour", "\x1b]12;?\x1b\\", "\x1b]12;rgb:ffff/ffff/ffff\x1b\\"},
		{"palette entries", "\x1b]4;1;?;196;?;244;?\x07",
			"\x1b]4;1;rgb:cdcd/0000/0000\x07\x1b]4;196;rgb:ffff/0000/0000\x07\x1b]4;244;rgb:8080/8080/8080\x07"},
		{"synchronized output mode", "\x1b[?2026$p\x1b[?2026h\x1b[?2026$p", "\x1b[?2026;2$y\x1b[?2026;1$y"},
		{"unknown private mode", "\x1b[?9999$p", "\x1b[?9999;0$y"},
		{"ANSI mode", "\x1b[4h\x1b[4$p\x1b[20$p\x1b[7$p", "\x1b[4;1$y\x1b[20;2$y\x1b[7;0$y"},
		{"text area size", "\x1b[18t", "\x1b[8;24;80t"},
		{"pixel size", "\x1b[14t\x1b[16t", "\x1b[4;384;640t\x1b[6;16;8t"},
		{"keyboard protocol query unanswered", "\x1b[?u\x1b[>1u\x1b[<u\x1b[=1;1u", ""},
		{"window ops without reply", "\x1b[22;0;0t\x1b[23;0;0t", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vt, replies := term(24, 80)
			feed(vt, tc.in)
			if got := replies.String(); got != tc.want {
				t.Errorf("replies = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNilReply(t *testing.T) {
	vt := New(5, 10, Options{})
	feed(vt, "\x1b[6n\x1b[c\x1b]11;?\x07ok")
	if got := vt.Visible(false); got != "ok" {
		t.Errorf("Visible = %q", got)
	}
}

func TestSplitWrites(t *testing.T) {
	in := "\x1b[1;38;2;10;20;30mhé世\x1b]0;tïtle\x07\x1b[2;1H✳ done\x1b[6n"
	want := New(3, 20, Options{})
	feed(want, in)
	for split := 1; split < len(in); split++ {
		var replies bytes.Buffer
		vt := New(3, 20, Options{Reply: func(b []byte) { replies.Write(b) }})
		feed(vt, in[:split])
		feed(vt, in[split:])
		if got, w := vt.Visible(true), want.Visible(true); got != w {
			t.Fatalf("split at %d: Visible = %q, want %q", split, got, w)
		}
		if vt.Title() != "tïtle" {
			t.Fatalf("split at %d: Title = %q", split, vt.Title())
		}
		if replies.String() != "\x1b[2;7R" {
			t.Fatalf("split at %d: replies = %q", split, replies.String())
		}
	}
	// Byte by byte.
	vt := New(3, 20, Options{})
	for i := 0; i < len(in); i++ {
		feed(vt, in[i:i+1])
	}
	if got, w := vt.Visible(true), want.Visible(true); got != w {
		t.Fatalf("byte by byte: Visible = %q, want %q", got, w)
	}
}

func TestTitleAndProgress(t *testing.T) {
	vt, _ := term(3, 10)
	if vt.Title() != "" || vt.Progress() != "" {
		t.Fatal("fresh terminal has a title or progress")
	}
	feed(vt, "\x1b]0;✳ Claude Code\x07")
	if got := vt.Title(); got != "✳ Claude Code" {
		t.Errorf("Title = %q", got)
	}
	feed(vt, "\x1b]2;⠋ working\x1b\\\x1b]1;icon\x07")
	if got := vt.Title(); got != "⠋ working" {
		t.Errorf("Title = %q", got)
	}
	feed(vt, "\x1b]9;4;1;50\x07")
	if got := vt.Progress(); got != "4;1;50" {
		t.Errorf("Progress = %q", got)
	}
	feed(vt, "\x1b]9;notification text\x07\x1b]9;4;0\x1b\\")
	if got := vt.Progress(); got != "4;0" {
		t.Errorf("Progress = %q", got)
	}
}

func TestModeFlags(t *testing.T) {
	vt, _ := term(3, 10)
	if vt.BracketedPaste() || vt.AppCursorKeys() || vt.Synchronized() {
		t.Fatal("modes set on a fresh terminal")
	}
	feed(vt, "\x1b[?2004h\x1b[?1h\x1b[?2026h")
	if !vt.BracketedPaste() || !vt.AppCursorKeys() || !vt.Synchronized() {
		t.Fatal("modes not set")
	}
	feed(vt, "\x1b[?2026l\x1b[?1;2004l")
	if vt.BracketedPaste() || vt.AppCursorKeys() || vt.Synchronized() {
		t.Fatal("modes not reset")
	}
	feed(vt, "\x1b[?2004h\x1b[!p")
	if !vt.BracketedPaste() {
		t.Error("soft reset cleared bracketed paste")
	}
}

func TestResize(t *testing.T) {
	vt, _ := term(4, 10)
	feed(vt, "one\r\ntwo\r\nthree\r\nfour")
	vt.Resize(2, 4)
	if r, c := vt.Size(); r != 2 || c != 4 {
		t.Fatalf("Size = %d,%d", r, c)
	}
	if got := vt.Visible(false); got != "thre\nfour" {
		t.Errorf("Visible after shrink = %q", got)
	}
	if got := vt.Recent(0, false, false); got != "one\ntwo\nthre\nfour" {
		t.Errorf("Recent after shrink = %q", got)
	}
	if r, c := vt.Cursor(); r != 1 || c != 3 {
		t.Errorf("cursor = %d,%d", r, c)
	}
	vt.Resize(3, 8)
	feed(vt, "\x1b[3;1Hnew row")
	if got := vt.Visible(false); got != "thre\nfour\nnew row" {
		t.Errorf("Visible after grow = %q", got)
	}

	// Blank rows below the cursor go before content leaves the top.
	vt2, _ := term(5, 10)
	feed(vt2, "a\r\nb")
	vt2.Resize(2, 10)
	if got := vt2.Visible(false); got != "a\nb" {
		t.Errorf("Visible = %q", got)
	}
	if got := vt2.Recent(0, false, false); got != "a\nb" {
		t.Errorf("Recent = %q", got)
	}

	// A wide character cut by the new width disappears whole.
	vt3, _ := term(2, 4)
	feed(vt3, "ab世")
	vt3.Resize(2, 3)
	if got := vt3.Visible(false); got != "ab" {
		t.Errorf("Visible = %q", got)
	}
}

// TestVimCapture replays what vim wrote to a 12x40 pseudo-terminal (captured
// with script(1)): alternate screen, scroll region, cursor and colour
// queries, a DCS request and a modifier-keys sequence that must not be read
// as SGR.
func TestVimCapture(t *testing.T) {
	data, err := os.ReadFile("testdata/vim_start.out")
	if err != nil {
		t.Fatal(err)
	}
	// vim's teardown starts by turning focus reporting off again.
	teardown := bytes.Index(data, []byte("\x1b[?1004l"))
	if teardown < 0 {
		t.Fatal("capture has no teardown")
	}
	vt, replies := term(12, 40)
	feed(vt, string(data[:teardown]))
	if !vt.AltScreen() {
		t.Fatal("vim screen not on the alternate screen")
	}
	want := []string{
		"first line",
		"second line with some text",
		"        indented",
		"~", "~", "~", "~", "~", "~", "~", "~",
		`"sample.txt" 3L, 48B`,
	}
	if got := vt.Visible(false); got != strings.Join(want, "\n") {
		t.Errorf("Visible =\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	styled := vt.Visible(true)
	if !strings.Contains(styled, "\x1b[0m\x1b[94m~"+strings.Repeat(" ", 39)+"\x1b[0m") {
		t.Errorf("tilde rows not styled bright blue: %q", styled)
	}
	if strings.Contains(styled, "\x1b[4m") {
		t.Errorf("CSI > 4;2 m was read as SGR: %q", styled)
	}
	for _, r := range []string{"\x1b[2;2R", "\x1b[>1;10;0c", "\x1b]10;rgb:ffff/ffff/ffff\x07", "\x1b]11;rgb:0000/0000/0000\x07"} {
		if !strings.Contains(replies.String(), r) {
			t.Errorf("replies %q lack %q", replies.String(), r)
		}
	}
	if !vt.BracketedPaste() || !vt.AppCursorKeys() {
		t.Error("vim's bracketed paste and cursor key modes not tracked")
	}

	feed(vt, string(data[teardown:]))
	if vt.AltScreen() {
		t.Fatal("still on the alternate screen after vim exited")
	}
	if vt.BracketedPaste() || vt.AppCursorKeys() {
		t.Error("modes still set after vim exited")
	}
	// The final newline on the last row scrolled the first message into
	// scrollback.
	if got := vt.Recent(0, false, false); got != "Vim: Caught deadly signal TERM\nVim: Finished." {
		t.Errorf("main screen after exit = %q", got)
	}
}

func TestRuneWidth(t *testing.T) {
	tests := []struct {
		r    rune
		want int
	}{
		{'a', 1}, {'é', 1}, {0x00ad, 1}, {'─', 1}, {'❯', 1}, {'✳', 1},
		{'世', 2}, {'界', 2}, {'🙂', 2}, {'Ａ', 2},
		{0x0301, 0}, {0x200b, 0}, {0x200d, 0}, {0xfe0f, 0}, {0xe0101, 0}, {0x1160, 0},
	}
	for _, tc := range tests {
		if got := runeWidth(tc.r); got != tc.want {
			t.Errorf("runeWidth(%U) = %d, want %d", tc.r, got, tc.want)
		}
	}
}
