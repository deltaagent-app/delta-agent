package datafile

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func read(t *testing.T, name, content string) *File {
	t.Helper()
	f, err := Read(name, []byte(content))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

func col(t *testing.T, p model.FileProfile, name string) model.FileColumn {
	t.Helper()
	for _, c := range p.Columns {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no column %q in %+v", name, p.Columns)
	return model.FileColumn{}
}

func problem(p model.FileProfile, code string) *model.FileProblem {
	for i := range p.Problems {
		if p.Problems[i].Code == code {
			return &p.Problems[i]
		}
	}
	return nil
}

// The fixture's totals were added up by hand: units 10+7+3+5, revenue
// 100.50+250.25+49.25+0.00, with one value missing in every column but
// region.
func TestFixtureProfile(t *testing.T) {
	data, err := os.ReadFile("testdata/orders.csv")
	if err != nil {
		t.Fatal(err)
	}
	f := read(t, "orders.csv", string(data))
	p := f.Profile
	if f.Kind != model.FileKindCSV || p.Delimiter != "," || !p.HasHeader || p.Rows != 5 || p.RowsInFile != 5 || p.ColumnsInFile != 5 || len(p.Problems) != 0 {
		t.Fatalf("profile: %+v", p)
	}
	want := map[string]model.FileColumn{
		"region": {Name: "region", Type: "text", Count: 5, Distinct: 4,
			Top: []model.FileCount{{Value: "North", Count: 2}, {Value: "East", Count: 1}, {Value: "South", Count: 1}}},
		"units":   {Name: "units", Type: "number", Count: 4, Missing: 1, Sum: "25", Mean: "6.25", Min: "3", Max: "10"},
		"revenue": {Name: "revenue", Type: "number", Count: 4, Missing: 1, Sum: "400.00", Mean: "100.0000", Min: "0.00", Max: "250.25"},
		"shipped": {Name: "shipped", Type: "boolean", Count: 4, Missing: 1, Distinct: 2,
			Top: []model.FileCount{{Value: "no", Count: 2}, {Value: "yes", Count: 2}}},
		"closed_on": {Name: "closed_on", Type: "date", Count: 4, Missing: 1, Min: "2026-01-05", Max: "2026-03-01"},
	}
	for name, w := range want {
		if got := col(t, p, name); !reflect.DeepEqual(got, w) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, w)
		}
	}
	var rows []string
	if err := Rows(f.Text, p, 2, func(n, line int, cells []string) bool {
		rows = append(rows, strings.Join(append([]string{string(rune('0' + n)), string(rune('0' + line))}, cells...), "|"))
		return n < 3
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rows, []string{"2|3|South||250.25|no|2026-02-10", "3|4|East|7||yes|"}) {
		t.Fatalf("rows: %q", rows)
	}
}

func TestExactDecimalsAndLocales(t *testing.T) {
	p := read(t, "a.csv", "x,y\n0.1,-1\n0.2,+2\n.5,-0.25\n").Profile
	if x := col(t, p, "x"); x.Sum != "0.8" || x.Min != "0.1" || x.Max != "0.5" {
		t.Fatalf("x: %+v", x)
	}
	if y := col(t, p, "y"); y.Sum != "0.75" || y.Min != "-1" || y.Max != "2" || y.Mean != "0.2500" {
		t.Fatalf("y: %+v", y)
	}
	// A Dutch export: semicolons, decimal commas, a byte-order mark.
	f := read(t, "export.csv", "\ufeffNaam;Bedrag;Code\nA;1,50;1.000\nB;2,25;2.000\n")
	if f.Profile.Delimiter != ";" || !f.Profile.BOM || strings.HasPrefix(f.Text, "\ufeff") {
		t.Fatalf("sniff: %+v", f.Profile)
	}
	if b := col(t, f.Profile, "Naam"); b.Type != "text" {
		t.Fatalf("BOM left in the header: %+v", f.Profile.Columns)
	}
	if b := col(t, f.Profile, "Bedrag"); b.Type != "number" || !b.DecimalComma || b.Sum != "3.75" || b.Max != "2.25" {
		t.Fatalf("decimal comma: %+v", b)
	}
	// Grouped thousands, currency and percentages are text, never guessed.
	for _, v := range []string{"1,234.50", "€ 12", "12%", "1e3", "0x10", "١٢"} {
		if c := col(t, read(t, "v.csv", "v;w\n"+v+";1\n2;1\n").Profile, "v"); c.Type != "text" {
			t.Errorf("%q read as %s", v, c.Type)
		}
	}
}

func TestProblemsAreExplained(t *testing.T) {
	p := read(t, "r.csv", "a,b,c\n1,2,3\n4,5\n6,7,8,9\n10,11,12\n").Profile
	if r := problem(p, ProblemRaggedRows); r == nil || !reflect.DeepEqual(*r, model.FileProblem{Code: ProblemRaggedRows, Row: 2, Line: 3, Count: 2, Expected: 3, Got: 2}) {
		t.Fatalf("ragged: %+v", p.Problems)
	}
	if c := col(t, p, "c"); c.Missing != 1 || c.Sum != "23" {
		t.Fatalf("short row's cell is missing: %+v", c)
	}

	p = read(t, "q.csv", "name,note\nann,\"said \"hi\" twice\"\nbob,ok\n").Profile
	if q := problem(p, ProblemBadQuotes); q == nil || q.Line != 2 || !p.LenientQuotes || p.Rows != 2 {
		t.Fatalf("bad quotes: %+v", p)
	}

	p = read(t, "h.csv", ",dup,dup,\n1,2,3,4\n5,6,7,8\n").Profile
	names := []string{}
	for _, c := range p.Columns {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"column 1", "dup", "dup (2)", "column 4"}) ||
		problem(p, ProblemBlankHeader).Count != 2 || problem(p, ProblemDuplicateHeader).Count != 1 {
		t.Fatalf("header: %v %+v", names, p.Problems)
	}

	p = read(t, "n.csv", "1,2\n3,4\n").Profile
	if p.HasHeader || p.Rows != 2 || problem(p, ProblemNoHeader) == nil || col(t, p, "column 2").Sum != "6" {
		t.Fatalf("no header: %+v", p)
	}

	p = read(t, "e.csv", "a,b\n").Profile
	// One line is not a table; a header alone is read as text.
	if read(t, "e.csv", "a,b\n").Kind != model.FileKindText || problem(p, ProblemReadAsText) == nil {
		t.Fatalf("header only: %+v", p)
	}

	p = read(t, "f.csv", "cmd,n\n=HYPERLINK(\"http://x\"),-5\n@SUM(A1),+3\n-,1\n").Profile
	if f := problem(p, ProblemFormulaCells); f == nil || f.Count != 3 {
		t.Fatalf("formulas: %+v", p.Problems)
	}
	if c := col(t, p, "cmd"); c.Type != "text" || c.Top[0].Value != "-" {
		t.Fatalf("formula kept as text: %+v", c)
	}
}

func TestLimitsTruncate(t *testing.T) {
	var b strings.Builder
	b.WriteString("n\n")
	for i := range MaxRows + 5 {
		b.WriteString(string(rune('0'+i%10)) + "\n")
	}
	p := read(t, "big.csv", "n,m\n"+strings.ReplaceAll(b.String()[2:], "\n", ",1\n")).Profile
	if p.Rows != MaxRows || p.RowsInFile != MaxRows+5 || col(t, p, "m").Sum != "20000" {
		t.Fatalf("rows: %d of %d, %+v", p.Rows, p.RowsInFile, p.Columns)
	}
	if r := problem(p, ProblemRowsTruncated); r == nil || r.Count != MaxRows+5 || r.Limit != MaxRows {
		t.Fatalf("truncated: %+v", p.Problems)
	}
	wide := strings.Repeat("h,", MaxColumns+9) + "h\n" + strings.Repeat("1,", MaxColumns+9) + "1\n" + strings.Repeat("2,", MaxColumns+9) + "2\n"
	p = read(t, "wide.csv", wide).Profile
	if len(p.Columns) != MaxColumns || p.ColumnsInFile != MaxColumns+10 || problem(p, ProblemColumnsTruncated) == nil || problem(p, ProblemRaggedRows) != nil {
		t.Fatalf("columns: %d of %d %+v", len(p.Columns), p.ColumnsInFile, p.Problems)
	}
}

func TestSniffRefusesWhatItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		code string
	}{
		"empty":     {"", RefuseEmpty},
		"blank":     {" \n\t\n", RefuseEmpty},
		"bom only":  {"\ufeff", RefuseEmpty},
		"nul":       {"a,b\n1,\x002\n", RefuseBinary},
		"latin-1":   {"naam\ncaf\xe9\n", RefuseNotUTF8},
		"utf-16":    {"\xff\xfea\x00,\x00b\x00", RefuseUTF16},
		"pdf":       {"%PDF-1.7\n...", RefusePDF},
		"xlsx":      {"PK\x03\x04\x14\x00\x00\x00[Content_Types].xml", RefuseSpreadsheet},
		"xls":       {"\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1rest", RefuseSpreadsheet},
		"zip":       {"PK\x03\x04\x14\x00notes/readme", RefuseArchive},
		"png":       {"\x89PNG\r\n\x1a\n", RefuseImage},
		"gzip":      {"\x1f\x8b\x08", RefuseArchive},
		"controls":  {"\x01\x02\x03abc", RefuseBinary},
		"too large": {strings.Repeat("a", MaxBytes+1), RefuseTooLarge},
	} {
		_, err := Read("data.csv", []byte(tc.data))
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != tc.code {
			t.Errorf("%s: %v, want %s", name, err, tc.code)
		}
	}
	var refusal *Refusal
	if _, err := Read("x.txt", []byte("ok\ncaf\xe9")); !errors.As(err, &refusal) || refusal.Offset != 6 {
		t.Fatalf("offset: %+v", err)
	}
	if f := read(t, "max.txt", strings.Repeat("a", MaxBytes)); f.Kind != model.FileKindText || f.Profile.Lines != 1 {
		t.Fatalf("at the limit: %+v", f.Profile)
	}
}

func TestSniffDecidesByContent(t *testing.T) {
	for name, tc := range map[string]struct {
		file, content, kind, problem string
	}{
		"prose":          {"notes.txt", "We met on Monday, discussed the plan, and agreed to wait.\nThen, after lunch, we wrote it all down for the team.\n", model.FileKindText, ""},
		"prose as csv":   {"notes.csv", "We met on Monday, discussed the plan, and agreed to wait.\nThen, after lunch, we wrote it all down for the team.\n", model.FileKindText, ProblemReadAsText},
		"markdown table": {"t.txt", "| a | b |\n|---|---|\n| 1 | 2 |\n", model.FileKindText, ""},
		"table as txt":   {"export.txt", "a\tb\n1\t2\n3\t4\n", model.FileKindCSV, ProblemReadAsTable},
		"html is text":   {"page.csv", "<script>alert(1)</script>\n<b>bold</b>\n", model.FileKindText, ProblemReadAsText},
		"one line":       {"x.csv", "just one line", model.FileKindText, ProblemReadAsText},
	} {
		f := read(t, tc.file, tc.content)
		if f.Kind != tc.kind || (tc.problem != "" && problem(f.Profile, tc.problem) == nil) {
			t.Errorf("%s: %s %+v", name, f.Kind, f.Profile)
		}
	}
	f := read(t, "a.txt", "one\r\ntwo\n\nfour \x1b[31m\n")
	if f.Profile.Lines != 4 || problem(f.Profile, ProblemControlChars).Count != 1 {
		t.Fatalf("text: %+v", f.Profile)
	}
	var lines []string
	Lines(f.Text, 2, func(n int, line string) bool {
		lines = append(lines, line)
		return n < 3
	})
	if !reflect.DeepEqual(lines, []string{"two", ""}) {
		t.Fatalf("lines: %q", lines)
	}
}

// A Dutch Excel export writes 1.500 for fifteen hundred. In a semicolon or
// tab file a column whose dotted values all read as a thousands group is
// reported and kept as text, never summed as 753.750 (or 4500).
func TestDottedThousandsAreAmbiguous(t *testing.T) {
	for _, sep := range []string{";", "\t"} {
		p := read(t, "export.csv", strings.ReplaceAll("Naam;Bedrag;Prijs\nA;1.500;1,50\nB;2.250;2,25\nC;750;3\n", ";", sep)).Profile
		b := col(t, p, "Bedrag")
		if b.Type != "text" || b.Sum != "" || b.Min != "" || b.Count != 3 || b.Distinct != 3 {
			t.Fatalf("%q: Bedrag %+v", sep, b)
		}
		if prijs := col(t, p, "Prijs"); prijs.Type != "number" || prijs.Sum != "6.75" {
			t.Fatalf("%q: the comma column is still a number: %+v", sep, prijs)
		}
		got := problem(p, ProblemAmbiguousNumbers)
		if got == nil || got.Count != 1 || !reflect.DeepEqual(got.Columns, []string{"Bedrag"}) {
			t.Fatalf("%q: problem %+v", sep, p.Problems)
		}
		if words := Describe(*got); !strings.Contains(words, `Column "Bedrag" holds`) || !strings.Contains(words, "not totalled") {
			t.Fatalf("described as %q", words)
		}
	}
	// A dot that cannot group thousands settles it, and so does a comma file.
	for name, content := range map[string]string{
		"leading zero":   "a;b\nx;1.500\ny;0.250\n",
		"four digits":    "a;b\nx;1.500\ny;1234.500\n",
		"two decimals":   "a;b\nx;1.50\ny;2.25\n",
		"comma file":     "a,b\nx,1.500\ny,2.250\n",
		"no dotted cell": "a;b\nx;1500\ny;2250\n",
	} {
		p := read(t, "n.csv", content).Profile
		if b := col(t, p, "b"); b.Type != "number" || b.Sum == "" || problem(p, ProblemAmbiguousNumbers) != nil {
			t.Errorf("%s: %+v %+v", name, b, p.Problems)
		}
	}
	p := read(t, "many.csv", "a;b;c;d;e;f;g\n1.000;1.000;1.000;1.000;1.000;1.000;1.000\n2.000;2.000;2.000;2.000;2.000;2.000;2.000\n").Profile
	if got := problem(p, ProblemAmbiguousNumbers); got == nil || got.Count != 7 || !strings.Contains(Describe(*got), `"e" and 2 more`) {
		t.Fatalf("many columns: %+v", p.Problems)
	}
}

func TestCutAndFormulaLike(t *testing.T) {
	if s, cut := Cut("héllo", 2); s != "h…" || !cut {
		t.Fatalf("cut: %q", s)
	}
	for cell, want := range map[string]bool{"=1+1": true, "+31 6 1234": true, "@x": true, "-": true, " =A1": true,
		"-5": false, "+3.5": false, "-1,5": false, "a=b": false, "": false,
		// A paste strips the quotes around a cell, so these still run.
		`"=1+1"`: true, ` "@SUM(A1)" `: true, `"-5"`: false, `"quoted"`: false, `""`: false, `"`: false} {
		if FormulaLike(cell) != want {
			t.Errorf("%q: want %v", cell, want)
		}
	}
	for _, p := range []string{ProblemRaggedRows, ProblemBadQuotes, ProblemRowsTruncated, ProblemColumnsTruncated, ProblemNoHeader, ProblemBlankHeader,
		ProblemDuplicateHeader, ProblemNoRows, ProblemFormulaCells, ProblemControlChars, ProblemReadAsText, ProblemReadAsTable, ProblemAmbiguousNumbers} {
		if Describe(model.FileProblem{Code: p}) == p {
			t.Errorf("%s has no words", p)
		}
	}
}
