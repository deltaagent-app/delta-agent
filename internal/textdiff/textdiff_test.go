package textdiff

import (
	"math/rand"
	"strings"
	"testing"
)

// apply rebuilds both sides from the hunks plus the unchanged lines between
// them, so a test can check that a diff is a faithful script.
func apply(t *testing.T, from string, res Result) string {
	t.Helper()
	a := splitLines(from)
	var out []string
	ai := 0
	for _, h := range res.Hunks {
		start := h.FromStart - 1
		if h.FromLines == 0 {
			start = h.FromStart
		}
		out = append(out, a[ai:start]...)
		ai = start
		for _, line := range h.Lines {
			switch line.Kind {
			case Context:
				if a[ai] != line.Text {
					t.Fatalf("context %q != source %q", line.Text, a[ai])
				}
				out = append(out, line.Text)
				ai++
			case Del:
				if a[ai] != line.Text {
					t.Fatalf("deleted %q != source %q", line.Text, a[ai])
				}
				ai++
			case Add:
				out = append(out, line.Text)
			}
		}
	}
	out = append(out, a[ai:]...)
	return strings.Join(out, "\n")
}

func TestIdentical(t *testing.T) {
	doc := "<h1>Plan</h1>\n<p>One</p>\n"
	res := Lines(doc, strings.ReplaceAll(doc, "\n", "\r\n"), Options{})
	if !res.Identical || res.TooLarge || len(res.Hunks) != 0 || res.Added+res.Removed != 0 {
		t.Fatalf("identical = %+v", res)
	}
	if res.FromLines != 2 || res.ToLines != 2 {
		t.Fatalf("line counts = %d/%d", res.FromLines, res.ToLines)
	}
	if empty := Lines("", "", Options{}); !empty.Identical {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestSmallChangeHasContextAndPositions(t *testing.T) {
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, "line "+strings.Repeat("x", i%3)+string(rune('a'+i)))
	}
	from := strings.Join(lines, "\n")
	changed := append([]string(nil), lines...)
	changed[9] = "changed ten"
	changed = append(changed[:15], append([]string{"inserted"}, changed[15:]...)...)
	to := strings.Join(changed, "\n")

	res := Lines(from, to, Options{})
	if res.Identical || res.TooLarge {
		t.Fatalf("result = %+v", res)
	}
	if res.Added != 2 || res.Removed != 1 {
		t.Fatalf("added/removed = %d/%d, want 2/1", res.Added, res.Removed)
	}
	// Lines 10 and 16 are 6 apart: their context (3 each) touches, so they
	// share a hunk running from line 7 to line 18 of the old side.
	if len(res.Hunks) != 1 {
		t.Fatalf("hunks = %+v", res.Hunks)
	}
	h := res.Hunks[0]
	if h.FromStart != 7 || h.ToStart != 7 || h.FromLines != 12 || h.ToLines != 13 {
		t.Fatalf("hunk = %d,%d +%d,%d", h.FromStart, h.FromLines, h.ToStart, h.ToLines)
	}
	if got := apply(t, from, res); got != to {
		t.Fatalf("applied:\n%s\nwant:\n%s", got, to)
	}

	// Far-apart changes are two hunks.
	far := append([]string(nil), lines...)
	far[1] = "first"
	far[18] = "last"
	res = Lines(from, strings.Join(far, "\n"), Options{})
	if len(res.Hunks) != 2 || res.Added != 2 || res.Removed != 2 {
		t.Fatalf("far hunks = %+v", res)
	}
	if got := apply(t, from, res); got != strings.Join(far, "\n") {
		t.Fatalf("far applied = %q", got)
	}
}

func TestInsertAtStartAndDeleteAll(t *testing.T) {
	res := Lines("b\nc", "a\nb\nc", Options{})
	if res.Added != 1 || res.Removed != 0 || len(res.Hunks) != 1 {
		t.Fatalf("insert = %+v", res)
	}
	if h := res.Hunks[0]; h.FromStart != 1 || h.ToStart != 1 || h.Lines[0].Kind != Add {
		t.Fatalf("insert hunk = %+v", h)
	}
	res = Lines("a\nb", "", Options{})
	if res.Removed != 2 || res.ToLines != 0 || len(res.Hunks) != 1 {
		t.Fatalf("delete all = %+v", res)
	}
	if h := res.Hunks[0]; h.ToStart != 0 || h.ToLines != 0 {
		t.Fatalf("delete all hunk = %+v", h)
	}
}

func TestOverLimitsIsTooLarge(t *testing.T) {
	var a, b []string
	for i := range 300 {
		a = append(a, "a"+strings.Repeat("-", i))
		b = append(b, "b"+strings.Repeat("-", i))
	}
	res := Lines(strings.Join(a, "\n"), strings.Join(b, "\n"), Options{MaxEdits: 100})
	if !res.TooLarge || !strings.Contains(res.Reason, "100 changed lines") || len(res.Hunks) != 0 {
		t.Fatalf("over edits = %+v", res)
	}
	res = Lines(strings.Join(a, "\n"), "x", Options{MaxLines: 100})
	if !res.TooLarge || !strings.Contains(res.Reason, "100 lines") {
		t.Fatalf("over lines = %+v", res)
	}
	// The size gap alone exceeds the budget without a search.
	res = Lines("x\n"+strings.Join(a, "\n"), "y", Options{MaxEdits: 10})
	if !res.TooLarge {
		t.Fatalf("size gap = %+v", res)
	}
	// A pure insertion needs no search and has no edit limit.
	res = Lines("top", "top\n"+strings.Join(a, "\n"), Options{MaxEdits: 10})
	if res.TooLarge || res.Added != 300 {
		t.Fatalf("pure insert = %+v", res)
	}
	if res := Lines("x", "y", Options{}); res.Reason != "" {
		t.Fatalf("reason without limit = %q", res.Reason)
	}
	if got := grouped(40000); got != "40,000" {
		t.Fatalf("grouped = %q", got)
	}
}

func TestLongLinesAreCutAndOutputCapped(t *testing.T) {
	long := strings.Repeat("é", 2000) // 4000 bytes
	res := Lines("<p>"+long+"</p>", "<p>"+long+"!</p>", Options{MaxLineBytes: 101})
	if len(res.Hunks) != 1 || len(res.Hunks[0].Lines) != 2 {
		t.Fatalf("long = %+v", res)
	}
	for _, line := range res.Hunks[0].Lines {
		if !line.Cut || len(line.Text) > 101 || !strings.HasPrefix(line.Text, "<p>é") {
			t.Fatalf("cut line = %+v (%d bytes)", line, len(line.Text))
		}
		if !strings.HasSuffix(line.Text, "é") {
			t.Fatalf("cut inside a rune: %q", line.Text[len(line.Text)-3:])
		}
	}

	var a, b []string
	for i := range 100 {
		a = append(a, "same", "same", "same", "same", "same", "same", "same", "old"+string(rune('a'+i%26)))
		b = append(b, "same", "same", "same", "same", "same", "same", "same", "new"+string(rune('a'+i%26)))
	}
	res = Lines(strings.Join(a, "\n"), strings.Join(b, "\n"), Options{MaxOutput: 40})
	if !res.Truncated || res.Added != 100 || res.Removed != 100 {
		t.Fatalf("capped = truncated %v, +%d -%d", res.Truncated, res.Added, res.Removed)
	}
	total := 0
	for _, h := range res.Hunks {
		total += len(h.Lines)
	}
	if total > 40 || total == 0 {
		t.Fatalf("output lines = %d", total)
	}
}

// lcs is the textbook dynamic program, the reference for the edit count.
func lcs(a, b []string) int {
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	return dp[0][0]
}

func TestMinimalAgainstLCS(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	alphabet := []string{"a", "b", "c", "d"}
	gen := func() []string {
		n := rng.Intn(30)
		out := make([]string, n)
		for i := range out {
			out[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return out
	}
	for range 500 {
		a, b := gen(), gen()
		from, to := strings.Join(a, "\n"), strings.Join(b, "\n")
		res := Lines(from, to, Options{Context: 1})
		if res.TooLarge {
			t.Fatalf("too large for %d/%d lines", len(a), len(b))
		}
		want := len(a) + len(b) - 2*lcs(a, b)
		if res.Added+res.Removed != want {
			t.Fatalf("edits = %d, want %d\nfrom %q\nto %q", res.Added+res.Removed, want, a, b)
		}
		if res.Identical != (want == 0 && len(a) == len(b)) {
			t.Fatalf("identical = %v for %q / %q", res.Identical, a, b)
		}
		if got := apply(t, from, res); got != to {
			t.Fatalf("applied %q, want %q (from %q)", got, to, from)
		}
	}
}

// BenchmarkWorstCase diffs two 40,000-line sides that differ in 1,900 lines
// spread through them: the search runs close to the edit budget.
func BenchmarkWorstCase(b *testing.B) {
	var x, y []string
	for i := range DefaultMaxLines {
		line := "<div class=\"row\">" + strings.Repeat("·", i%50) + "</div>"
		x = append(x, line)
		if i%42 == 0 {
			line = "changed " + line
		}
		y = append(y, line)
	}
	from, to := strings.Join(x, "\n"), strings.Join(y, "\n")
	b.ReportAllocs()
	for b.Loop() {
		if res := Lines(from, to, Options{}); res.TooLarge {
			b.Fatal(res.Reason)
		}
	}
}
