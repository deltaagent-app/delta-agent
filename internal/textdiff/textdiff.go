// Package textdiff computes a bounded line diff between two texts, grouped
// into unified-diff hunks. It uses Myers' O((N+M)·D) algorithm after trimming
// the common prefix and suffix, and gives up with TooLarge rather than spend
// unbounded time or memory: past MaxLines lines on a side, or past MaxEdits
// changed lines (a pure insertion or deletion needs no search and has no edit
// limit). The output is plain data; callers render it as escaped text.
package textdiff

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kinds of a diff line.
const (
	Context = "context"
	Add     = "add"
	Del     = "del"
)

// Defaults for a zero Options.
const (
	DefaultContext      = 3
	DefaultMaxLines     = 40_000
	DefaultMaxEdits     = 2_000
	DefaultMaxLineBytes = 2_000
	DefaultMaxOutput    = 5_000
)

// Options bound the diff. Zero values take the defaults.
type Options struct {
	// Context is the number of unchanged lines shown around each change.
	Context int
	// MaxLines is the largest side, in lines, that is diffed at all.
	MaxLines int
	// MaxEdits is the largest number of added plus removed lines searched
	// for. Myers keeps one row per edit, so this bounds memory (about
	// MaxEdits² integers) and time.
	MaxEdits int
	// MaxLineBytes cuts a longer line in the output (UTF-8 safe) and marks
	// it Cut. Comparison always uses the whole line.
	MaxLineBytes int
	// MaxOutput is the most hunk lines returned; later hunks are left out and
	// Truncated is set.
	MaxOutput int
}

// Line is one line of a hunk.
type Line struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Cut is set when Text was shortened to MaxLineBytes.
	Cut bool `json:"cut,omitempty"`
}

// Hunk is a run of changes with its context. Starts are 1-based line
// numbers; a side with no lines in the hunk has its start at the line before.
type Hunk struct {
	FromStart int    `json:"from_start"`
	FromLines int    `json:"from_lines"`
	ToStart   int    `json:"to_start"`
	ToLines   int    `json:"to_lines"`
	Lines     []Line `json:"lines"`
}

// Result is a diff of From against To.
type Result struct {
	Identical bool `json:"identical"`
	// TooLarge means no diff was computed; Reason says which limit.
	TooLarge bool   `json:"too_large"`
	Reason   string `json:"reason,omitempty"`
	// FromLines and ToLines count each side's lines.
	FromLines int `json:"from_lines"`
	ToLines   int `json:"to_lines"`
	// Added and Removed count every changed line, also those of hunks left
	// out by MaxOutput.
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
	Hunks     []Hunk `json:"hunks"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Lines diffs from against to line by line. A trailing newline does not make
// an extra empty line, and CRLF compares equal to LF.
func Lines(from, to string, opt Options) Result {
	opt = opt.withDefaults()
	a, b := splitLines(from), splitLines(to)
	res := Result{FromLines: len(a), ToLines: len(b), Hunks: []Hunk{}}
	if equalLines(a, b) {
		res.Identical = true
		return res
	}
	if len(a) > opt.MaxLines || len(b) > opt.MaxLines {
		res.TooLarge = true
		res.Reason = "more than " + grouped(opt.MaxLines) + " lines"
		return res
	}

	// The common prefix and suffix are context only; Myers sees the middle.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	midA, midB := a[pre:len(a)-suf], b[pre:len(b)-suf]
	var ops []byte
	switch {
	case len(midA) == 0 || len(midB) == 0:
		// A pure insertion or deletion needs no search.
		ops = append([]byte(strings.Repeat("-", len(midA))), strings.Repeat("+", len(midB))...)
	case abs(len(midA)-len(midB)) > opt.MaxEdits:
		// The size difference alone is more edits than the budget.
		res.TooLarge = true
		res.Reason = "more than " + grouped(opt.MaxEdits) + " changed lines"
		return res
	default:
		var ok bool
		ops, ok = myers(internLines(midA, midB), opt.MaxEdits)
		if !ok {
			res.TooLarge = true
			res.Reason = "more than " + grouped(opt.MaxEdits) + " changed lines"
			return res
		}
	}

	script := make([]byte, 0, len(a)+len(b))
	for range pre {
		script = append(script, ' ')
	}
	script = append(script, ops...)
	for range suf {
		script = append(script, ' ')
	}
	for _, op := range script {
		switch op {
		case '+':
			res.Added++
		case '-':
			res.Removed++
		}
	}
	res.Hunks, res.Truncated = hunks(a, b, script, opt)
	return res
}

func (o Options) withDefaults() Options {
	if o.Context <= 0 {
		o.Context = DefaultContext
	}
	if o.MaxLines <= 0 {
		o.MaxLines = DefaultMaxLines
	}
	if o.MaxEdits <= 0 {
		o.MaxEdits = DefaultMaxEdits
	}
	if o.MaxLineBytes <= 0 {
		o.MaxLineBytes = DefaultMaxLineBytes
	}
	if o.MaxOutput <= 0 {
		o.MaxOutput = DefaultMaxOutput
	}
	return o
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// interned is both sides as small integers, so Myers compares ints.
type interned struct{ a, b []int32 }

func internLines(a, b []string) interned {
	ids := make(map[string]int32, len(a)+len(b))
	conv := func(lines []string) []int32 {
		out := make([]int32, len(lines))
		for i, line := range lines {
			id, ok := ids[line]
			if !ok {
				id = int32(len(ids))
				ids[line] = id
			}
			out[i] = id
		}
		return out
	}
	return interned{a: conv(a), b: conv(b)}
}

// myers returns the edit script of a → b as ' ' (keep), '-' (delete from a)
// and '+' (insert from b), or false when it needs more than maxEdits edits.
// It keeps a copy of the furthest-reaching row for each edit count d, only
// the 2d+1 diagonals reachable at d, and walks them back to the start.
func myers(in interned, maxEdits int) ([]byte, bool) {
	a, b := in.a, in.b
	n, m := len(a), len(b)
	limit := min(n+m, maxEdits)
	offset := limit + 1
	v := make([]int32, 2*limit+3)
	trace := make([][]int32, 0, 16)
	found := -1
	for d := 0; d <= limit && found < 0; d++ {
		row := make([]int32, 2*d+1)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = int(v[offset+k+1]) // down: insertion
			} else {
				x = int(v[offset+k-1]) + 1 // right: deletion
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = int32(x)
			row[k+d] = int32(x)
			if x >= n && y >= m {
				found = d
			}
		}
		trace = append(trace, row)
	}
	if found < 0 {
		return nil, false
	}

	// Walk back from (n, m), collecting the script in reverse.
	rev := make([]byte, 0, n+m)
	x, y := n, m
	for d := found; d > 0; d-- {
		prev := trace[d-1]
		at := func(k int) int { return int(prev[k+(d-1)]) }
		k := x - y
		var prevK int
		if k == -d || (k != d && at(k-1) < at(k+1)) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := at(prevK)
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			rev = append(rev, ' ')
			x--
			y--
		}
		if x == prevX {
			rev = append(rev, '+')
			y--
		} else {
			rev = append(rev, '-')
			x--
		}
	}
	for x > 0 && y > 0 {
		rev = append(rev, ' ')
		x--
		y--
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, true
}

// hunks groups an edit script into hunks with opt.Context lines of context,
// merging changes whose context would overlap.
func hunks(a, b []string, script []byte, opt Options) ([]Hunk, bool) {
	out := []Hunk{}
	emitted := 0
	// Positions in the script of the changes.
	i := 0
	for i < len(script) {
		if script[i] == ' ' {
			i++
			continue
		}
		// A hunk starts Context lines before this change and runs until a gap
		// of more than 2·Context unchanged lines.
		start := max(0, i-opt.Context)
		end := i
		for end < len(script) {
			if script[end] != ' ' {
				end++
				continue
			}
			run := end
			for run < len(script) && script[run] == ' ' {
				run++
			}
			if run == len(script) || run-end > 2*opt.Context {
				end = min(len(script), end+opt.Context)
				break
			}
			end = run
		}
		h := Hunk{}
		ai, bi := linePos(script[:start])
		h.FromStart, h.ToStart = ai+1, bi+1
		for _, op := range script[start:end] {
			var line Line
			switch op {
			case ' ':
				line = cutLine(Context, a[ai], opt.MaxLineBytes)
				ai++
				bi++
				h.FromLines++
				h.ToLines++
			case '-':
				line = cutLine(Del, a[ai], opt.MaxLineBytes)
				ai++
				h.FromLines++
			case '+':
				line = cutLine(Add, b[bi], opt.MaxLineBytes)
				bi++
				h.ToLines++
			}
			h.Lines = append(h.Lines, line)
		}
		if h.FromLines == 0 {
			h.FromStart--
		}
		if h.ToLines == 0 {
			h.ToStart--
		}
		if emitted > 0 && emitted+len(h.Lines) > opt.MaxOutput {
			return out, true
		}
		if len(h.Lines) > opt.MaxOutput {
			h.Lines = h.Lines[:opt.MaxOutput]
			out = append(out, h)
			return out, true
		}
		emitted += len(h.Lines)
		out = append(out, h)
		i = end
	}
	return out, false
}

// linePos counts the lines of each side consumed by a script prefix.
func linePos(script []byte) (int, int) {
	a, b := 0, 0
	for _, op := range script {
		switch op {
		case ' ':
			a++
			b++
		case '-':
			a++
		case '+':
			b++
		}
	}
	return a, b
}

func cutLine(kind, text string, maxBytes int) Line {
	if len(text) <= maxBytes {
		return Line{Kind: kind, Text: text}
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return Line{Kind: kind, Text: text[:cut], Cut: true}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// grouped writes n with thousands separators for a reason text.
func grouped(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	head := len(s) % 3
	b.WriteString(s[:head])
	for j := head; j < len(s); j += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[j : j+3])
	}
	return b.String()
}
