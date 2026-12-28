package termhost

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/vt"
)

func TestBuildFrame(t *testing.T) {
	term := vt.New(10, 20, vt.Options{})
	for i := 0; i < 8; i++ {
		fmt.Fprintf(term, "%d-line\r\n", i)
	}
	// The cursor waits on row 8, under eight rows of output.

	f := buildFrame(term, 0, 0)
	if len(f.Rows) != 10 || f.Top != 0 || f.PaneRows != 10 || f.PaneCols != 20 {
		t.Fatalf("whole screen: %d rows from %d of %dx%d", len(f.Rows), f.Top, f.PaneRows, f.PaneCols)
	}
	if f.CursorRow != 8 || f.CursorCol != 0 || !f.CursorVisible {
		t.Fatalf("whole screen cursor = %d,%d visible %v", f.CursorRow, f.CursorCol, f.CursorVisible)
	}

	// A smaller client sees the bottom of what is drawn, down to the cursor,
	// clipped to its width.
	f = buildFrame(term, 4, 5)
	if want := "5-lin|6-lin|7-lin|"; strings.Join(f.Rows, "|") != want || f.Top != 5 {
		t.Fatalf("small client rows = %q from %d, want %q from 5", f.Rows, f.Top, want)
	}
	if f.CursorRow != 3 || !f.CursorVisible {
		t.Fatalf("small client cursor row %d visible %v, want 3 visible", f.CursorRow, f.CursorVisible)
	}

	// Output below the cursor (an agent's footer) wins over the cursor.
	fmt.Fprint(term, "\x1b[2;1H")
	f = buildFrame(term, 4, 20)
	if f.Top != 4 || f.CursorVisible {
		t.Fatalf("cursor above the view: top %d, cursor visible %v", f.Top, f.CursorVisible)
	}

	// A cursor past the clipped width, or hidden, is not shown.
	fmt.Fprint(term, "\x1b[9;15H")
	if f = buildFrame(term, 10, 10); f.CursorVisible {
		t.Fatal("cursor past the client's width is visible")
	}
	fmt.Fprint(term, "\x1b[?25l\x1b[?1h\x1b[?2004h")
	f = buildFrame(term, 0, 0)
	if f.CursorVisible || !f.AppCursor || !f.BracketedPaste {
		t.Fatalf("modes: cursor visible %v, app cursor %v, bracketed paste %v", f.CursorVisible, f.AppCursor, f.BracketedPaste)
	}
}

func TestPainter(t *testing.T) {
	local := vt.New(6, 40, vt.Options{})
	var out bytes.Buffer
	p := &painter{out: io.MultiWriter(local, &out), rows: 6, cols: 40, label: "task-x"}
	p.enter()
	if !local.AltScreen() {
		t.Fatal("attach does not use the alternate screen")
	}
	f := Frame{
		Rows: []string{"hello", "", "\x1b[0m\x1b[1mworld\x1b[0m"}, PaneRows: 3, PaneCols: 30,
		CursorRow: 2, CursorCol: 5, CursorVisible: true, BracketedPaste: true,
		Agent: "claude", AgentStatus: "idle",
	}
	p.paint(f)
	// The footer is as wide as the pane.
	want := "hello\n\nworld\n task-x · claude idle · Ctrl-]"
	if got := local.Visible(false); got != want {
		t.Fatalf("screen after the first frame:\n%q\nwant\n%q", got, want)
	}
	if r, c := local.Cursor(); r != 2 || c != 5 || !local.CursorVisible() {
		t.Fatalf("cursor at %d,%d visible %v, want 2,5 visible", r, c, local.CursorVisible())
	}
	if !local.BracketedPaste() || local.AppCursorKeys() {
		t.Fatal("input modes not mirrored")
	}

	// Only the changed row is rewritten.
	out.Reset()
	f.Rows = []string{"HELLO", "", f.Rows[2]}
	f.AgentStatus = "working"
	p.paint(f)
	if strings.Contains(out.String(), "world") || !strings.Contains(out.String(), "HELLO") {
		t.Fatalf("second frame wrote %q", out.String())
	}
	if got := local.Visible(false); !strings.HasPrefix(got, "HELLO\n\nworld\n task-x · claude working") {
		t.Fatalf("screen after the second frame:\n%s", got)
	}

	p.leave()
	if local.AltScreen() || local.BracketedPaste() {
		t.Fatal("leave did not restore the main screen and input modes")
	}
}

func TestFooterText(t *testing.T) {
	f := Frame{Rows: make([]string, 3), Top: 37, PaneRows: 40, PaneCols: 120}
	got := footerText(f, "task-x", 100)
	if utf8.RuneCountInString(got) != 100 {
		t.Fatalf("footer is %d columns, want 100", utf8.RuneCountInString(got))
	}
	for _, want := range []string{"task-x · no agent · Ctrl-] detaches", "rows 38-40 of 40", "columns 1-100 of 120"} {
		if !strings.Contains(got, want) {
			t.Fatalf("footer %q lacks %q", got, want)
		}
	}
	if got := footerText(f, "task-x", 8); got != " task-x " {
		t.Fatalf("narrow footer = %q", got)
	}
}
