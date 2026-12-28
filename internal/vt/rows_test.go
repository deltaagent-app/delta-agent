package vt

import (
	"strings"
	"testing"
)

func TestRowsMatchesVisible(t *testing.T) {
	term, _ := term(4, 12)
	feed(term, "ab\x1b[1mcd\x1b[0m\r\n\x1b[41m  \x1b[0m x\r\n\r\n")
	rows := term.Rows(0)
	if len(rows) != 4 {
		t.Fatalf("Rows returned %d rows, want 4", len(rows))
	}
	want := strings.Split(term.Visible(true), "\n")
	for len(want) < 4 {
		want = append(want, "")
	}
	for i := range rows {
		if rows[i] != want[i] {
			t.Errorf("row %d = %q, want %q", i, rows[i], want[i])
		}
	}
}

func TestRowsClip(t *testing.T) {
	term, _ := term(3, 8)
	feed(term, "ab\x1b[1mcdef\x1b[0m\r\n世界x\r\n")
	tests := []struct {
		cols int
		want []string
	}{
		{3, []string{"ab\x1b[0m\x1b[1mc\x1b[0m", "世", ""}},
		{4, []string{"ab\x1b[0m\x1b[1mcd\x1b[0m", "世界", ""}},
		{5, []string{"ab\x1b[0m\x1b[1mcde\x1b[0m", "世界x", ""}},
		{100, []string{"ab\x1b[0m\x1b[1mcdef\x1b[0m", "世界x", ""}},
	}
	for _, tt := range tests {
		got := term.Rows(tt.cols)
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("Rows(%d) = %q, want %q", tt.cols, got, tt.want)
		}
	}
}

func TestCursorVisible(t *testing.T) {
	term, _ := term(2, 5)
	if !term.CursorVisible() {
		t.Fatal("cursor hidden at power-on")
	}
	feed(term, "\x1b[?25l")
	if term.CursorVisible() {
		t.Fatal("cursor visible after DECTCEM reset")
	}
	feed(term, "\x1b[?25h")
	if !term.CursorVisible() {
		t.Fatal("cursor hidden after DECTCEM set")
	}
}
