package vt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestHerdrFixtureParity replays the screen captures the dialog parser is
// tested against, which herdr rendered in its ANSI format, and checks that
// Visible(true) renders them back byte for byte. That keeps the styled output
// of this package interchangeable with herdr's for internal/prompt.
//
// The captures are not exact screen dumps: some lines lack the trailing
// spaces the screen held, some end in lines holding a single space, and a few
// carry stray carriage returns. normalizeCapture irons those out on both
// sides.
func TestHerdrFixtureParity(t *testing.T) {
	files, err := filepath.Glob("../prompt/testdata/*.ansi")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no captures found in ../prompt/testdata")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			want := normalizeCapture(string(data))
			lines := strings.Split(want, "\n")
			width := 0
			for _, l := range lines {
				width = max(width, utf8.RuneCountInString(stripSGR(l)))
			}
			// Leave room so nothing wraps or scrolls.
			term := New(len(lines)+1, width+2, Options{})
			feed(term, strings.ReplaceAll(want, "\n", "\r\n"))
			got := normalizeCapture(term.Visible(true))
			if got == want {
				return
			}
			gotLines := strings.Split(got, "\n")
			for i := range max(len(lines), len(gotLines)) {
				var g, w string
				if i < len(gotLines) {
					g = gotLines[i]
				}
				if i < len(lines) {
					w = lines[i]
				}
				if g != w {
					t.Fatalf("line %d:\n got %q\nwant %q", i, g, w)
				}
			}
		})
	}
}

// stripSGR removes SGR sequences, leaving the text a line shows.
func stripSGR(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// normalizeCapture drops carriage returns, trailing spaces outside a styled
// run and trailing empty lines.
func normalizeCapture(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if !strings.HasSuffix(l, "\x1b[0m") {
			lines[i] = strings.TrimRight(l, " ")
		}
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
