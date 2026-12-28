package datafile

import (
	"encoding/csv"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// maxDistinct caps the different values counted per column.
	maxDistinct = 10_000
	topValues   = 3
	maxTopBytes = 60
	maxDigits   = 40
)

// profileCSV reads the whole table strictly; a quote out of place makes it
// read again leniently, with the place reported.
func profileCSV(text string, comma rune) model.FileProfile {
	p, err := analyse(text, comma, false)
	var perr *csv.ParseError
	if errors.As(err, &perr) {
		p, _ = analyse(text, comma, true)
		p.LenientQuotes = true
		p.Problems = append([]model.FileProblem{{Code: ProblemBadQuotes, Line: perr.Line}}, p.Problems...)
	}
	return p
}

func analyse(text string, comma rune, lenient bool) (model.FileProfile, error) {
	p := model.FileProfile{Delimiter: string(comma), HasHeader: true, Problems: []model.FileProblem{}}
	var cols []*column
	var header []string
	ragged := model.FileProblem{Code: ProblemRaggedRows}
	formulas := 0
	err := records(text, comma, lenient, func(rec []string, line int) bool {
		if header == nil {
			header = slices.Clone(rec)
			p.ColumnsInFile = len(header)
			if allNumbers(header) {
				p.HasHeader = false
				p.Problems = append(p.Problems, model.FileProblem{Code: ProblemNoHeader})
			}
			names := columnNames(&p, header)
			cols = make([]*column, len(names))
			for i, name := range names {
				cols[i] = newColumn(name, comma != ',')
			}
			if p.HasHeader {
				return true
			}
		}
		p.RowsInFile++
		if len(rec) != p.ColumnsInFile {
			if ragged.Count == 0 {
				ragged.Row, ragged.Line, ragged.Expected, ragged.Got = p.RowsInFile, line, p.ColumnsInFile, len(rec)
			}
			ragged.Count++
		}
		if p.RowsInFile > MaxRows {
			return true
		}
		p.Rows++
		for i, c := range cols {
			cell := ""
			if i < len(rec) {
				cell = rec[i]
			}
			c.add(cell)
			if FormulaLike(cell) {
				formulas++
			}
		}
		return true
	})
	if err != nil {
		return p, err
	}
	var ambiguous []string
	for _, c := range cols {
		p.Columns = append(p.Columns, c.result())
		if c.ambiguous() {
			ambiguous = append(ambiguous, c.name)
		}
	}
	if ragged.Count > 0 {
		p.Problems = append(p.Problems, ragged)
	}
	if p.RowsInFile > MaxRows {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemRowsTruncated, Count: p.RowsInFile, Limit: MaxRows})
	}
	if p.RowsInFile == 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemNoRows})
	}
	if formulas > 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemFormulaCells, Count: formulas})
	}
	if len(ambiguous) > 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemAmbiguousNumbers, Count: len(ambiguous), Columns: ambiguous})
	}
	return p, nil
}

// columnNames trims the header, names blank and repeated columns and keeps
// the first MaxColumns.
func columnNames(p *model.FileProfile, header []string) []string {
	if len(header) > MaxColumns {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemColumnsTruncated, Count: len(header), Limit: MaxColumns})
		header = header[:MaxColumns]
	}
	names := make([]string, len(header))
	seen := map[string]bool{}
	blank, dup := 0, 0
	for i, h := range header {
		name, _ := Cut(strings.TrimSpace(h), 200)
		if !p.HasHeader || name == "" {
			if p.HasHeader {
				blank++
			}
			name = fmt.Sprintf("column %d", i+1)
		}
		if seen[name] {
			dup++
			base := name
			for n := 2; seen[name]; n++ {
				name = fmt.Sprintf("%s (%d)", base, n)
			}
		}
		seen[name] = true
		names[i] = name
	}
	if blank > 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemBlankHeader, Count: blank})
	}
	if dup > 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemDuplicateHeader, Count: dup})
	}
	return names
}

// allNumbers is a first row of numbers only: data, not a header.
func allNumbers(rec []string) bool {
	for _, cell := range rec {
		v := strings.TrimSpace(cell)
		if _, ok := parseDecimal(v, '.'); !ok {
			return false
		}
	}
	return len(rec) > 0
}

// column accumulates one column. Every reading (number with either decimal
// mark, date, boolean) stays possible until a value rules it out.
//
// In a semicolon or tab file a comma may be the decimal mark, and a dot may
// then group thousands: 1.500;2.250;750 is 4500 in a Dutch export and 753.75
// in an English one. grouped counts dotted values that read both ways (one
// to three digits, the first not 0, a dot, three digits); one that cannot
// be a group (0.5, 1234.500) settles it as a decimal mark.
type column struct {
	name           string
	count, missing int
	dot, comma     numbers
	dates          dates
	booleans       bool
	distinct       map[string]int
	capped         bool
	commaDecimals  bool
	grouped        int
	decimalDot     bool
}

func newColumn(name string, commaDecimals bool) *column {
	return &column{
		name: name, dot: numbers{ok: true}, comma: numbers{ok: commaDecimals},
		dates: dates{ok: true}, booleans: true, distinct: map[string]int{},
		commaDecimals: commaDecimals,
	}
}

// ambiguous is a number column whose dots may group thousands: it is
// reported and kept as text, never totalled.
func (c *column) ambiguous() bool {
	return c.commaDecimals && c.count > 0 && c.dot.ok && c.grouped > 0 && !c.decimalDot
}

// thousandsGroup reads v as a number with one thousands dot: 1.500, -12.000.
func thousandsGroup(v string) bool {
	if v != "" && (v[0] == '+' || v[0] == '-') {
		v = v[1:]
	}
	whole, frac, ok := strings.Cut(v, ".")
	return ok && len(whole) >= 1 && len(whole) <= 3 && whole[0] != '0' && digits(whole) && len(frac) == 3 && digits(frac)
}

func (c *column) add(cell string) {
	v := strings.TrimSpace(cell)
	if v == "" {
		c.missing++
		return
	}
	c.count++
	c.dot.add(v, '.')
	c.comma.add(v, ',')
	if c.commaDecimals && c.dot.ok && strings.Contains(v, ".") {
		if thousandsGroup(v) {
			c.grouped++
		} else {
			c.decimalDot = true
		}
	}
	c.dates.add(v)
	if c.booleans {
		switch strings.ToLower(v) {
		case "true", "false", "yes", "no":
		default:
			c.booleans = false
		}
	}
	if _, ok := c.distinct[v]; ok || len(c.distinct) < maxDistinct {
		c.distinct[v]++
	} else {
		c.capped = true
	}
}

func (c *column) result() model.FileColumn {
	out := model.FileColumn{Name: c.name, Count: c.count, Missing: c.missing}
	switch {
	case c.count == 0:
		out.Type = "empty"
	case c.ambiguous():
		out.Type = "text"
		out.Distinct, out.DistinctCapped = len(c.distinct), c.capped
		if !c.capped {
			out.Top = top(c.distinct)
		}
	case c.dot.ok:
		out.Type = "number"
		c.dot.fill(&out, c.count)
	case c.comma.ok:
		out.Type = "number"
		out.DecimalComma = true
		c.comma.fill(&out, c.count)
	case c.dates.ok:
		out.Type = "date"
		out.Min, out.Max = c.dates.minText, c.dates.maxText
	default:
		out.Type = "text"
		if c.booleans {
			out.Type = "boolean"
		}
		out.Distinct, out.DistinctCapped = len(c.distinct), c.capped
		if !c.capped {
			out.Top = top(c.distinct)
		}
	}
	return out
}

func top(counts map[string]int) []model.FileCount {
	all := make([]model.FileCount, 0, len(counts))
	for v, n := range counts {
		all = append(all, model.FileCount{Value: v, Count: n})
	}
	slices.SortFunc(all, func(a, b model.FileCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Value, b.Value)
	})
	all = all[:min(len(all), topValues)]
	for i := range all {
		all[i].Value, _ = Cut(all[i].Value, maxTopBytes)
	}
	return all
}

// decimal is an exact number: m × 10^-scale.
type decimal struct {
	m     *big.Int
	scale int
}

// parseDecimal reads a plain decimal with mark as its decimal mark: an
// optional sign, digits, and digits after the mark. No exponent, grouping,
// currency or percent: those columns stay text rather than be guessed.
func parseDecimal(s string, mark byte) (decimal, bool) {
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg, s = s[0] == '-', s[1:]
	}
	if s == "" || len(s) > maxDigits {
		return decimal{}, false
	}
	whole, frac, marked := strings.Cut(s, string(mark))
	if (marked && frac == "") || (whole == "" && !marked) || !digits(whole) || !digits(frac) {
		return decimal{}, false
	}
	m, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok {
		return decimal{}, false
	}
	if neg {
		m.Neg(m)
	}
	return decimal{m: m, scale: len(frac)}, true
}

func digits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var ten = big.NewInt(10)

// at is d's mantissa at a scale at least d's own.
func (d decimal) at(scale int) *big.Int {
	if scale == d.scale {
		return d.m
	}
	f := new(big.Int).Exp(ten, big.NewInt(int64(scale-d.scale)), nil)
	return f.Mul(f, d.m)
}

func (d decimal) cmp(o decimal) int {
	s := max(d.scale, o.scale)
	return d.at(s).Cmp(o.at(s))
}

func (d decimal) String() string {
	neg := d.m.Sign() < 0
	s := new(big.Int).Abs(d.m).String()
	if d.scale > 0 {
		if len(s) <= d.scale {
			s = strings.Repeat("0", d.scale-len(s)+1) + s
		}
		s = s[:len(s)-d.scale] + "." + s[len(s)-d.scale:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// numbers sums a column exactly while every value reads as a number.
type numbers struct {
	ok       bool
	sum      decimal
	min, max decimal
	seen     bool
}

func (n *numbers) add(v string, mark byte) {
	if !n.ok {
		return
	}
	d, ok := parseDecimal(v, mark)
	if !ok {
		n.ok = false
		return
	}
	if !n.seen {
		n.seen, n.sum, n.min, n.max = true, decimal{m: new(big.Int).Set(d.m), scale: d.scale}, d, d
		return
	}
	s := max(n.sum.scale, d.scale)
	n.sum = decimal{m: new(big.Int).Add(n.sum.at(s), d.at(s)), scale: s}
	if d.cmp(n.min) < 0 {
		n.min = d
	}
	if d.cmp(n.max) > 0 {
		n.max = d
	}
}

func (n *numbers) fill(out *model.FileColumn, count int) {
	out.Sum, out.Min, out.Max = n.sum.String(), n.min.String(), n.max.String()
	den := new(big.Int).Exp(ten, big.NewInt(int64(n.sum.scale)), nil)
	den.Mul(den, big.NewInt(int64(count)))
	out.Mean = new(big.Rat).SetFrac(n.sum.m, den).FloatString(n.sum.scale + 2)
}

// dates keeps the earliest and latest of a column of ISO 8601 dates.
type dates struct {
	ok               bool
	min, max         time.Time
	minText, maxText string
}

var dateLayouts = []string{"2006-01-02", time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"}

func (d *dates) add(v string) {
	if !d.ok {
		return
	}
	if len(v) < 10 || v[4] != '-' || v[7] != '-' {
		d.ok = false
		return
	}
	for _, layout := range dateLayouts {
		t, err := time.Parse(layout, v)
		if err != nil {
			continue
		}
		if d.minText == "" || t.Before(d.min) {
			d.min, d.minText = t, v
		}
		if d.maxText == "" || t.After(d.max) {
			d.max, d.maxText = t, v
		}
		return
	}
	d.ok = false
}
