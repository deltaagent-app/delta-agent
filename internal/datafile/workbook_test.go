package datafile

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A sheet of each workbook reads exactly as its CSV export, and profiles
// as that export would, with only the workbook's own problems on top.
func TestWorkbookSheetsMatchTheirCSVExport(t *testing.T) {
	extra := map[string][]model.FileProblem{
		"Orders": {
			{Code: ProblemMergedCells, Count: 1, Cell: "C2"},
			{Code: ProblemErrorCells, Count: 1, Cell: "F4"},
		},
	}
	for _, format := range []string{WorkbookXLSX, WorkbookXLS, WorkbookODS} {
		data, err := os.ReadFile("testdata/workbook." + format)
		if err != nil {
			t.Fatal(err)
		}
		for _, sheet := range []string{"Orders", "Notes", "Archive"} {
			export, err := os.ReadFile("testdata/workbook-" + sheet + ".csv")
			if err != nil {
				t.Fatal(err)
			}
			f, err := ReadSheet("workbook."+format, data, sheet)
			if err != nil {
				t.Fatalf("%s %s: %v", format, sheet, err)
			}
			if f.Text != string(export) {
				t.Errorf("%s %s text:\n%s\nwant\n%s", format, sheet, f.Text, export)
			}
			want := profileCSV(string(export), ',')
			want.Workbook, want.Sheet = format, sheet
			want.Problems = append(want.Problems, extra[sheet]...)
			if f.Kind != model.FileKindCSV || !reflect.DeepEqual(f.Profile, want) {
				t.Errorf("%s %s profile:\n got %+v\nwant %+v", format, sheet, f.Profile, want)
			}
			// A CSV upload of the export is sniffed to the same table
			// (a single column stays a table only when read from a sheet).
			if sheet != "Notes" {
				upload := read(t, sheet+".csv", string(export)).Profile
				upload.Workbook, upload.Sheet = format, sheet
				upload.Problems = append(upload.Problems, extra[sheet]...)
				if !reflect.DeepEqual(f.Profile, upload) {
					t.Errorf("%s %s against the upload:\n got %+v\nwant %+v", format, sheet, f.Profile, upload)
				}
			}
		}
		orders, _ := ReadSheet("workbook."+format, data, "Orders")
		p := orders.Profile
		for name, typ := range map[string]string{"Order": "number", "Date": "date", "Amount": "number", "Paid": "boolean", "Total": "text", "Share": "number", "Start": "text"} {
			if c := col(t, p, name); c.Type != typ {
				t.Errorf("%s %s: %+v, want %s", format, name, c, typ)
			}
		}
		if c := col(t, p, "Amount"); c.Sum != "1234587.491" || c.Min != "0.1" || c.Max != "1234567.891" {
			t.Errorf("%s Amount: %+v", format, c)
		}
		if c := col(t, p, "Date"); c.Min != "2026-03-01" || c.Max != "2026-03-15 10:30:00" || c.Missing != 1 {
			t.Errorf("%s Date: %+v", format, c)
		}
	}
}

func TestWorkbookOffersItsSheets(t *testing.T) {
	want := []model.FileSheet{
		{Name: "Orders", Rows: 5, Columns: 9},
		{Name: "Notes", Rows: 3, Columns: 1},
		{Name: "Empty"},
		{Name: "Archive", Hidden: true, Rows: 2, Columns: 2},
	}
	for _, format := range []string{WorkbookXLSX, WorkbookXLS, WorkbookODS} {
		data, _ := os.ReadFile("testdata/workbook." + format)
		for _, asked := range []string{"", "orders"} {
			_, err := ReadSheet("workbook."+format, data, asked)
			var choice *SheetChoice
			if !errors.As(err, &choice) || choice.Workbook != format || choice.Asked != asked || !reflect.DeepEqual(choice.Sheets, want) {
				t.Fatalf("%s %q: %v %+v", format, asked, err, choice)
			}
		}
		var refusal *Refusal
		if _, err := ReadSheet("workbook."+format, data, "Empty"); !errors.As(err, &refusal) || refusal.Code != RefuseEmpty || refusal.Sheet != "Empty" {
			t.Fatalf("%s empty sheet: %v", format, err)
		}
		// Read, without a sheet, cannot choose for the person.
		if _, err := Read("workbook."+format, data); !errors.As(err, new(*SheetChoice)) {
			t.Fatalf("%s Read: %v", format, err)
		}
	}
}

// sheet is one worksheet of a synthetic .xlsx file.
type sheet struct {
	name, state, xml string
}

// makeXLSX builds a minimal workbook; parts overrides or adds parts.
func makeXLSX(t testing.TB, sheets []sheet, parts map[string]string) []byte {
	t.Helper()
	var wb, rels strings.Builder
	wb.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	rels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	all := map[string]string{}
	for i, s := range sheets {
		state := ""
		if s.state != "" {
			state = ` state="` + s.state + `"`
		}
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d"%s r:id="rId%d"/>`, s.name, i+1, state, i+1)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
		all[fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)] = `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + s.xml + `</sheetData></worksheet>`
	}
	wb.WriteString(`</sheets></workbook>`)
	rels.WriteString(`<Relationship Id="rS" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/><Relationship Id="rT" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="/xl/styles.xml"/></Relationships>`)
	all["xl/workbook.xml"] = wb.String()
	all["xl/_rels/workbook.xml.rels"] = rels.String()
	for name, content := range parts {
		all[name] = content
	}
	return zipOf(t, all)
}

func zipOf(t testing.TB, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	names := make([]string, 0, len(parts))
	for name := range parts {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(parts[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const styles = `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<numFmts count="3"><numFmt numFmtId="164" formatCode="yyyy\-mm\-dd\ hh:mm"/><numFmt numFmtId="165" formatCode="[h]:mm"/><numFmt numFmtId="166" formatCode="&quot;TRUE&quot;;&quot;TRUE&quot;;&quot;FALSE&quot;"/></numFmts>
<cellStyleXfs count="1"><xf numFmtId="14"/></cellStyleXfs>
<cellXfs count="6"><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/><xf numFmtId="20"><alignment/></xf><xf numFmtId="165"/><xf numFmtId="166"/></cellXfs>
<dxfs count="1"><dxf><numFmt numFmtId="166" formatCode="yyyy"/></dxf></dxfs>
</styleSheet>`

const sharedStrings = `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<si><t>name</t></si><si><r><t>split </t></r><r><t>runs</t></r><rPh><t>ふりがな</t></rPh></si><si><t>line_x000D_
break</t></si></sst>`

// Every kind of value an .xlsx cell stores becomes the text a raw export
// gives, and only what is in a cell (not a style alone) makes the sheet
// larger.
func TestXLSXValues(t *testing.T) {
	data := makeXLSX(t, []sheet{{name: "Data", xml: `
<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="inlineStr"><is><t>B</t></is></c><c t="inlineStr"><is><r><t>C</t></r><r><t>!</t></r></is></c><c r="D1" t="str"><v>tab_x0009_ and nul_x0000_ and bell_x0007_</v></c></row>
<row r="2"><c r="A2" t="s"><v>1</v></c><c r="B2" s="1"><v>46082</v></c><c r="C2" s="2"><v>46082.5</v></c><c r="D2" s="3"><v>0.5</v></c></row>
<row><c r="A3" t="s"><v>2</v></c><c r="B3" s="4"><v>1.5</v></c><c r="C3"><v>0.30000000000000004</v></c><c r="D3"><v>1E-20</v></c></row>
<row r="4"><c r="A4" t="b"><v>1</v></c><c r="B4" t="e"><v>#N/A</v></c><c r="C4"><f>SUM(A1:A3)</f></c><c r="D4" t="d"><v>2026-03-01T08:00:00</v></c></row>
<row r="5"><c r="A5" s="1"><v>60</v></c><c r="B5" s="5"><v>1</v></c><c r="C5" t="s"><v>99</v></c><c r="D5"><v>-0</v></c><c r="Z5" s="1"/></row>
`}}, map[string]string{"xl/styles.xml": styles, "xl/sharedStrings.xml": sharedStrings})
	f, err := ReadSheet("data.xlsx", data, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "name,B,C!,tab\t and nul and bell\a\n" +
		"split runs,2026-03-01,2026-03-01 12:00:00,12:00:00\n" +
		"\"line\r\nbreak\",36:00:00,0.3,0.00000000000000000001\n" +
		"TRUE,#N/A,,2026-03-01 08:00:00\n" +
		"60,1,,0\n"
	if f.Text != want {
		t.Fatalf("text:\n%q\nwant\n%q", f.Text, want)
	}
	if p := problem(f.Profile, ProblemFormulaNoValue); p == nil || p.Count != 1 || p.Cell != "C4" {
		t.Fatalf("formula without a value: %+v", f.Profile.Problems)
	}
	if p := problem(f.Profile, ProblemErrorCells); p == nil || p.Count != 1 || p.Cell != "B4" {
		t.Fatalf("errors: %+v", f.Profile.Problems)
	}
	if p := problem(f.Profile, ProblemControlChars); p == nil || p.Count != 1 {
		t.Fatalf("controls: %+v", f.Profile.Problems)
	}
	if f.Profile.Workbook != WorkbookXLSX || f.Profile.Sheet != "Data" || f.Profile.ColumnsInFile != 4 {
		t.Fatalf("profile: %+v", f.Profile)
	}

	// The 1904 date system counts from 1 January 1904.
	data = makeXLSX(t, []sheet{{name: "Mac", xml: `<row r="1"><c r="A1" s="1"><v>0</v></c><c r="B1" s="1"><v>366</v></c></row>`}},
		map[string]string{"xl/styles.xml": styles, "xl/workbook.xml": `<workbook xmlns:r="r"><workbookPr date1904="1"/><sheets><sheet name="Mac" sheetId="1" r:id="rId1"/></sheets></workbook>`})
	if f := mustSheet(t, data, ""); f.Text != "1904-01-01,1905-01-01\n" {
		t.Fatalf("1904: %q", f.Text)
	}
}

func mustSheet(t *testing.T, data []byte, name string) *File {
	t.Helper()
	f, err := ReadSheet("book.xlsx", data, name)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWorkbookPicksTheOnlySheetWithValues(t *testing.T) {
	data := makeXLSX(t, []sheet{
		{name: "Cover", xml: `<row r="1"><c r="A1" s="1"/></row>`},
		{name: "Chart", state: "hidden"},
		{name: "Data", xml: `<row r="2"><c r="B2"><v>1</v></c></row>`},
	}, nil)
	f := mustSheet(t, data, "")
	if f.Profile.Sheet != "Data" || f.Text != ",\n,1\n" {
		t.Fatalf("only sheet: %+v %q", f.Profile, f.Text)
	}
	// A merged range counts when its first cell holds the value.
	data = makeXLSX(t, []sheet{{name: "M", xml: `<row r="1"><c r="A1" t="inlineStr"><is><t>a</t></is></c><c r="B1"><v>2</v></c></row></sheetData><mergeCells><mergeCell ref="A1:A3"/><mergeCell ref="C5:D9"/></mergeCells><sheetData>`}}, nil)
	if p := problem(mustSheet(t, data, "M").Profile, ProblemMergedCells); p == nil || p.Count != 1 || p.Cell != "A1" {
		t.Fatalf("merged: %+v", p)
	}
}

func TestWorkbookRefusals(t *testing.T) {
	big := strings.Repeat(`<row><c t="inlineStr"><is><t>`+strings.Repeat("x", 1000)+`</t></is></c></row>`, 1100)
	// Empty cells cost nothing to keep but must not cost unbounded work.
	bomb := `<row r="1"><c r="A1"><v>1</v></c></row>` + strings.Repeat(`<row><c s="1"/><c s="1"/><c s="1"/><c s="1"/></row>`, 700_000)
	for name, tc := range map[string]struct {
		data  []byte
		sheet string
		code  string
		named string
	}{
		"xlsb":          {data: zipOf(t, map[string]string{"xl/workbook.bin": "\x00"}), code: RefuseSpreadsheet},
		"damaged":       {data: makeXLSX(t, []sheet{{name: "S", xml: `<row><c><v>1</v></row>`}}, nil), code: RefuseSpreadsheet},
		"no sheet":      {data: makeXLSX(t, nil, nil), code: RefuseEmpty},
		"all empty":     {data: makeXLSX(t, []sheet{{name: "A"}, {name: "B", xml: `<row r="9"><c r="C9" s="1"/></row>`}}, nil), code: RefuseEmpty},
		"too large":     {data: makeXLSX(t, []sheet{{name: "Big", xml: big}}, nil), code: RefuseSheetTooLarge, named: "Big"},
		"named large":   {data: makeXLSX(t, []sheet{{name: "Big", xml: big}}, nil), sheet: "Big", code: RefuseSheetTooLarge, named: "Big"},
		"far corner":    {data: makeXLSX(t, []sheet{{name: "Far", xml: `<row r="1"><c r="A1"><v>1</v></c></row><row r="1048576"><c r="XFD1048576"><v>2</v></c></row>`}}, nil), sheet: "Far", code: RefuseSheetTooLarge, named: "Far"},
		"xml bomb":      {data: makeXLSX(t, []sheet{{name: "Bomb", xml: bomb}}, nil), code: RefuseSheetTooLarge},
		"other zip":     {data: zipOf(t, map[string]string{"notes/readme.txt": "hi"}), code: RefuseArchive},
		"ods no body":   {data: zipOf(t, map[string]string{"mimetype": "application/vnd.oasis.opendocument.spreadsheet"}), code: RefuseSpreadsheet},
		"docx":          {data: zipOf(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w/>"}), code: RefuseArchive},
		"ods encrypted": {data: zipOf(t, map[string]string{"mimetype": "application/vnd.oasis.opendocument.spreadsheet", "content.xml": "\x8f\x01binary"}), code: RefuseSpreadsheet},
	} {
		if len(tc.data) > MaxBytes {
			t.Fatalf("%s: the fixture is %d bytes", name, len(tc.data))
		}
		_, err := ReadSheet(name, tc.data, tc.sheet)
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != tc.code || refusal.Sheet != tc.named {
			t.Errorf("%s: %v (%+v), want %s %q", name, err, refusal, tc.code, tc.named)
		}
	}
}

func TestODSValues(t *testing.T) {
	content := `<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:style="urn:oasis:names:tc:opendocument:xmlns:style:1.0" xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0"><office:body><office:spreadsheet>
<table:table table:name="One"><table:table-row table:number-rows-repeated="2">
 <table:table-cell office:value-type="float" office:value="2.50" table:number-columns-repeated="2"/>
 <table:table-cell office:value-type="string"><text:p>a<text:tab/>b<text:line-break/>c<text:span>d</text:span></text:p><office:annotation><text:p>a comment</text:p></office:annotation><draw:frame><text:p>drawn</text:p></draw:frame></table:table-cell>
 <table:table-cell office:value-type="time" office:time-value="P1DT2H3M4.6S"/>
 <table:table-cell table:formula="of:=1+1"/>
 <table:table-cell table:number-columns-repeated="16000"/>
</table:table-row><table:table-row table:number-rows-repeated="1048000"><table:table-cell table:number-columns-repeated="1024"/></table:table-row></table:table>
</office:spreadsheet></office:body></office:document-content>`
	data := zipOf(t, map[string]string{"mimetype": "application/vnd.oasis.opendocument.spreadsheet", "content.xml": content})
	f, err := ReadSheet("one.ods", data, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "2.5,2.5,\"a\tb\ncd\",26:03:05\n2.5,2.5,\"a\tb\ncd\",26:03:05\n"
	if f.Text != want || f.Profile.Workbook != WorkbookODS || f.Profile.Sheet != "One" {
		t.Fatalf("text %q profile %+v", f.Text, f.Profile)
	}
	if p := problem(f.Profile, ProblemFormulaNoValue); p == nil || p.Count != 2 || p.Cell != "E1" {
		t.Fatalf("formula without a value: %+v", f.Profile.Problems)
	}
	// A row of a value repeated a million times stops at the limit.
	content = strings.Replace(content, `table:number-rows-repeated="2"`, `table:number-rows-repeated="1000000"`, 1)
	data = zipOf(t, map[string]string{"mimetype": "application/vnd.oasis.opendocument.spreadsheet", "content.xml": content})
	var refusal *Refusal
	if _, err := ReadSheet("one.ods", data, ""); !errors.As(err, &refusal) || refusal.Code != RefuseSheetTooLarge {
		t.Fatalf("repeated: %v", err)
	}
}

func TestNumberAndDateText(t *testing.T) {
	for in, want := range map[float64]string{
		15.125: "15.125", 0.15: "0.15", 1001: "1001", -2.5: "-2.5", 0.1 + 0.2: "0.3",
		1234567890123456789: "1234567890123460000", 1e-7: "0.0000001", 123456.7890123456: "123456.789012346",
	} {
		if got := plainNumber(in); got != want {
			t.Errorf("plainNumber(%v) = %s, want %s", in, got, want)
		}
	}
	for code, want := range map[string]dateKind{
		"General": notDate, "0.00": notDate, "#,##0.00\\ [$€-1]": notDate, `0" days"`: notDate, "0.00E+00": notDate,
		`"TRUE";"TRUE";"FALSE"`: notDate, "[Red]0.0;[Blue]-0.0": notDate, "@": notDate,
		"yyyy-mm-dd": asDate, "d/m/yy": asDate, "mmmm": asDate, "[$-409]mmmm d, yyyy;@": asDate, "dd/mm/yyyy\\ hh:mm": asDate,
		"hh:mm": asTime, "h:mm AM/PM": asTime, "mm:ss.0": asTime, "[h]:mm:ss": asDuration, "[mm]:ss": asDuration,
	} {
		if got := formatKind(code); got != want {
			t.Errorf("formatKind(%q) = %d, want %d", code, got, want)
		}
	}
	for in, want := range map[string]string{
		"PT09H15M00S": "09:15:00", "PT36H": "36:00:00", "-PT1H30M": "-01:30:00", "P1W": "168:00:00", "PT0.4S": "00:00:00", "nonsense": "nonsense", "P1H": "P1H",
	} {
		if got := durationText(in); got != want {
			t.Errorf("durationText(%q) = %s, want %s", in, got, want)
		}
	}
	for serial, want := range map[float64]string{1: "1900-01-01", 59: "1900-02-28", 61: "1900-03-01", 46082.999999: "2026-03-02", 2958465: "9999-12-31"} {
		if got, ok := serialText(serial, asDate, false); !ok || got != want {
			t.Errorf("serialText(%v) = %s %v, want %s", serial, got, ok, want)
		}
	}
	for _, serial := range []float64{0, 60, -1, 2958466} {
		if got, ok := serialText(serial, asDate, false); ok {
			t.Errorf("serialText(%v) = %s, want a number", serial, got)
		}
	}
	for ref, want := range map[string][2]int{"A1": {1, 1}, "$B$7": {7, 2}, "XFD1048576": {1048576, 16384}, "aa10": {10, 27}} {
		if r, c, ok := parseRef(ref); !ok || r != want[0] || c != want[1] || !strings.EqualFold(cellRef(r, c), strings.ReplaceAll(ref, "$", "")) {
			t.Errorf("parseRef(%q) = %d %d %v", ref, r, c, ok)
		}
	}
	for _, ref := range []string{"", "A", "1", "A0", "XFE1", "A1048577", "A1:B2"} {
		if _, _, ok := parseRef(ref); ok {
			t.Errorf("parseRef(%q) accepted", ref)
		}
	}
}

// Whatever the bytes, reading ends without panicking, within the limits.
func FuzzReadSheet(f *testing.F) {
	for _, name := range []string{"testdata/workbook.xlsx", "testdata/workbook.xls", "testdata/workbook.ods"} {
		data, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data, "")
		f.Add(data, "Orders")
	}
	f.Add(makeXLSX(f, []sheet{{name: "S", xml: `<row r="2"><c r="B2" t="s"><v>0</v></c></row>`}}, map[string]string{"xl/sharedStrings.xml": sharedStrings, "xl/styles.xml": styles}), "S")
	f.Add(makeXLS("", xlsSheet{name: "S", body: rec(biffLabel, 1, 1, 0, xlStr("a"))}), "S")
	f.Fuzz(func(t *testing.T, data []byte, sheet string) {
		file, err := ReadSheet("fuzz", data, sheet)
		if err == nil && len(file.Text) > MaxBytes {
			t.Fatalf("%d bytes", len(file.Text))
		}
	})
}
