// Package datafile reads the private files a person attaches to an Agent
// thread: CSV and plain text in UTF-8, and one sheet of an .xlsx, .xls or
// .ods workbook, read as the CSV it would export. It sniffs the content and
// never trusts a name or media type, refuses what it cannot read with a
// reason, and profiles what it can, with exact totals, so the model does
// no arithmetic of its own.
//
// Everything here is pure and bounded by MaxBytes. Cells are always text:
// nothing evaluates a formula, markup or code.
package datafile

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/model"
)

// The limits of one file. Rows and columns past a limit are counted and
// reported, never analysed.
const (
	MaxBytes   = 1 << 20
	MaxRows    = 20_000
	MaxColumns = 50
)

// Refusal codes: why a file cannot be read at all.
const (
	RefuseEmpty    = "empty"
	RefuseTooLarge = "too_large"
	RefuseBinary   = "binary"
	RefuseNotUTF8  = "not_utf8"
	RefuseUTF16    = "utf16"
	// RefuseSpreadsheet is a workbook that cannot be read: binary (.xlsb),
	// password-protected, damaged or of Excel 95 or older, and any other
	// compound file.
	RefuseSpreadsheet = "spreadsheet"
	// RefuseSheetTooLarge is a sheet whose CSV would be over MaxBytes, or
	// a workbook too large to read at all (Refusal.Sheet is then empty).
	RefuseSheetTooLarge = "sheet_too_large"
	RefusePDF           = "pdf"
	RefuseImage         = "image"
	RefuseArchive       = "archive"
)

// Problem codes: what the person should know before relying on a file.
const (
	ProblemRaggedRows       = "ragged_rows"
	ProblemBadQuotes        = "bad_quotes"
	ProblemRowsTruncated    = "rows_truncated"
	ProblemColumnsTruncated = "columns_truncated"
	ProblemNoHeader         = "no_header"
	ProblemBlankHeader      = "blank_header"
	ProblemDuplicateHeader  = "duplicate_header"
	ProblemNoRows           = "no_rows"
	ProblemFormulaCells     = "formula_cells"
	ProblemControlChars     = "control_characters"
	ProblemReadAsText       = "read_as_text"
	ProblemReadAsTable      = "read_as_table"
	// ProblemAmbiguousNumbers: in a semicolon or tab file, a column whose
	// dotted values all read as a thousands group (1.500) may mean 1500 or 1.5.
	ProblemAmbiguousNumbers = "ambiguous_numbers"
	// Problems of a workbook's sheet; FileProblem.Cell is the first.
	ProblemMergedCells    = "merged_cells"
	ProblemErrorCells     = "error_cells"
	ProblemFormulaNoValue = "formula_no_value"
)

// Refusal is a file that cannot be read. Offset is the first offending
// byte, when one is to blame; Sheet the workbook's sheet, when it is.
type Refusal struct {
	Code   string
	Offset int
	Sheet  string
}

func (r *Refusal) Error() string {
	return "unreadable file: " + r.Code
}

// File is a readable file: its text without a byte-order mark, and what
// was computed from it.
type File struct {
	Kind    string
	Text    string
	Profile model.FileProfile
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Read sniffs and profiles one upload. name only words a problem when the
// content contradicts it; it never decides how the content is read. A
// workbook with more than one sheet needs ReadSheet.
func Read(name string, data []byte) (*File, error) {
	return ReadSheet(name, data, "")
}

func readText(name string, data []byte) (*File, error) {
	text, bom, controls, err := sniff(data)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(name, `\`, "/")))
	f := &File{Text: text}
	if comma, ok := sniffDelimiter(text); ok {
		f.Kind = model.FileKindCSV
		f.Profile = profileCSV(text, comma)
		if ext == ".txt" {
			f.Profile.Problems = append(f.Profile.Problems, model.FileProblem{Code: ProblemReadAsTable})
		}
	} else {
		f.Kind = model.FileKindText
		f.Profile = model.FileProfile{Lines: countLines(text), Problems: []model.FileProblem{}}
		if ext == ".csv" || ext == ".tsv" {
			f.Profile.Problems = append(f.Profile.Problems, model.FileProblem{Code: ProblemReadAsText})
		}
	}
	f.Profile.BOM = bom
	if controls > 0 {
		f.Profile.Problems = append(f.Profile.Problems, model.FileProblem{Code: ProblemControlChars, Count: controls})
	}
	return f, nil
}

// signatures name the binary formats people most often pick by mistake,
// so the refusal can say what to do instead.
var signatures = []struct {
	prefix []byte
	code   string
}{
	{[]byte{0xFF, 0xFE}, RefuseUTF16},
	{[]byte{0xFE, 0xFF}, RefuseUTF16},
	{[]byte("%PDF-"), RefusePDF},
	{[]byte("\x89PNG"), RefuseImage},
	{[]byte{0xFF, 0xD8, 0xFF}, RefuseImage},
	{[]byte("GIF8"), RefuseImage},
	{[]byte{0x1F, 0x8B}, RefuseArchive},
	{[]byte("7z\xBC\xAF"), RefuseArchive},
	{[]byte("Rar!"), RefuseArchive},
}

func sniff(data []byte) (text string, bom bool, controls int, err error) {
	if len(data) > MaxBytes {
		return "", false, 0, &Refusal{Code: RefuseTooLarge}
	}
	for _, s := range signatures {
		if bytes.HasPrefix(data, s.prefix) {
			return "", false, 0, &Refusal{Code: s.code}
		}
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		// Office and OpenDocument files are ZIP archives that name their
		// parts; one ReadSheet could not open is damaged.
		head := data[:min(len(data), 4096)]
		for _, part := range []string{"xl/", "[Content_Types].xml", "opendocument.spreadsheet"} {
			if bytes.Contains(head, []byte(part)) {
				return "", false, 0, &Refusal{Code: RefuseSpreadsheet}
			}
		}
		return "", false, 0, &Refusal{Code: RefuseArchive}
	}
	if bytes.HasPrefix(data, []byte("RIFF")) && len(data) >= 12 && string(data[8:12]) == "WEBP" {
		return "", false, 0, &Refusal{Code: RefuseImage}
	}
	if bom = bytes.HasPrefix(data, utf8BOM); bom {
		data = data[len(utf8BOM):]
	}
	// A DOS end-of-file mark is a relic, not content.
	data = bytes.TrimRight(data, "\x1a")
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return "", false, 0, &Refusal{Code: RefuseBinary, Offset: i}
	}
	if !utf8.Valid(data) {
		return "", false, 0, &Refusal{Code: RefuseNotUTF8, Offset: firstInvalid(data)}
	}
	controls = controlCount(data)
	// A stray escape is kept and reported; a file made of them is binary.
	if controls*20 > len(data) {
		return "", false, 0, &Refusal{Code: RefuseBinary}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", false, 0, &Refusal{Code: RefuseEmpty}
	}
	return string(data), bom, controls, nil
}

func firstInvalid(data []byte) int {
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size <= 1 {
			return i
		}
		i += size
	}
	return len(data)
}

func countLines(text string) int {
	n := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

// sniffDelimiter decides whether text is a table: of the first 50
// records, at least two, four in five splitting into two or more fields
// and half into the same number. Comma, semicolon and tab are tried; pipes
// are not, so a Markdown table stays text. Prose, where most fields are
// several words after ", ", is not a table either.
func sniffDelimiter(text string) (rune, bool) {
	var best rune
	bestShare, bestWidth := 0.0, 0
	for _, comma := range []rune{',', ';', '\t'} {
		r := newReader(text, comma, true)
		widths := map[int]int{}
		records, multi, fields, spaced, words := 0, 0, 0, 0, 0
		for records < 50 {
			rec, err := r.Read()
			if err != nil {
				break
			}
			records++
			widths[len(rec)]++
			if len(rec) < 2 {
				continue
			}
			multi++
			for i, cell := range rec[1:] {
				fields++
				if strings.HasPrefix(cell, " ") {
					spaced++
				}
				if strings.Contains(strings.TrimSpace(cell), " ") || (i == 0 && strings.Contains(strings.TrimSpace(rec[0]), " ")) {
					words++
				}
			}
		}
		if records < 2 || multi*5 < records*4 || (comma == ',' && spaced*2 > fields && words*2 > fields) {
			continue
		}
		width, count := 0, 0
		for w, n := range widths {
			if n > count || (n == count && w > width) {
				width, count = w, n
			}
		}
		share := float64(count) / float64(records)
		if width >= 2 && (share > bestShare || (share == bestShare && width > bestWidth)) {
			best, bestShare, bestWidth = comma, share, width
		}
	}
	return best, bestShare >= 0.5
}

func newReader(text string, comma rune, lenient bool) *csv.Reader {
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = comma
	r.FieldsPerRecord = -1
	r.LazyQuotes = lenient
	r.ReuseRecord = true
	return r
}

// records calls fn with each record and the line it starts on, until fn
// returns false. The slice is reused: copy what you keep.
func records(text string, comma rune, lenient bool, fn func(rec []string, line int) bool) error {
	r := newReader(text, comma, lenient)
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		line, _ := r.FieldPos(0)
		if !fn(rec, line) {
			return nil
		}
	}
}

func delimiter(p model.FileProfile) rune {
	r, _ := utf8.DecodeRuneInString(p.Delimiter)
	if r == utf8.RuneError {
		return ','
	}
	return r
}

// Rows calls fn with each data row of a CSV from row start on, numbered
// from 1 after the header, with the line it starts on, until fn returns
// false. The cells slice is reused: copy what you keep.
func Rows(text string, p model.FileProfile, start int, fn func(n, line int, cells []string) bool) error {
	n := 0
	if p.HasHeader {
		n = -1
	}
	return records(text, delimiter(p), p.LenientQuotes, func(rec []string, line int) bool {
		n++
		if n < max(start, 1) {
			return true
		}
		return fn(n, line, rec)
	})
}

// Lines calls fn with each line of a text from line start on, without its
// line ending, until fn returns false.
func Lines(text string, start int, fn func(n int, line string) bool) {
	n := 0
	for rest := text; rest != ""; {
		line, tail, found := strings.Cut(rest, "\n")
		rest = tail
		n++
		if n >= max(start, 1) && !fn(n, strings.TrimSuffix(line, "\r")) {
			return
		}
		if !found {
			return
		}
	}
}

// Cut shortens s to at most limit bytes on a character boundary, marking
// the cut with an ellipsis. It reports whether it cut.
func Cut(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…", true
}

// FormulaLike reports a cell a spreadsheet would run as a formula: one
// starting with =, +, -, @, a tab or a carriage return that is not a plain
// number, also inside double quotes ("=1+1"), which a paste strips. Such
// cells are shown as text; an export neutralises them.
func FormulaLike(cell string) bool {
	v := strings.TrimSpace(cell)
	if v == "" {
		v = cell
	}
	if unquoted := strings.TrimSpace(strings.Trim(v, `"`)); unquoted != v && unquoted != "" {
		v = unquoted
	}
	if v == "" || !strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return false
	}
	_, dot := parseDecimal(v, '.')
	_, comma := parseDecimal(v, ',')
	return !dot && !comma
}
