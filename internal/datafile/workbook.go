package datafile

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Workbooks: one sheet of an .xlsx, .xls or .ods file is read as the CSV
// a spreadsheet would export, raw values rather than as shown: numbers as
// plain decimals to 15 significant digits, dates as YYYY-MM-DD (with
// HH:MM:SS when the value has a time of day), times as HH:MM:SS, booleans
// as TRUE and FALSE, errors such as #DIV/0! as text, and every formula as
// the result the workbook saved. Nothing calculates. A merged range keeps
// its value in its first cell, the rows run from 1 to the last with a
// value and every row is as wide as the widest. That CSV is then read like
// an uploaded one, so its profile, problems and limits are the same.

// Workbook formats a sheet is read from.
const (
	WorkbookXLSX = "xlsx"
	WorkbookXLS  = "xls"
	WorkbookODS  = "ods"
)

const (
	// MaxSheets is how many sheets of a workbook are offered.
	MaxSheets = 100
	// maxWorkbookRead bounds what one read parses, so a small file cannot
	// make it work longer: the XML inflated over all of an archive's parts,
	// or the records of an .xls file, however often its sheets name them.
	maxWorkbookRead = 32 << 20
	// maxSharedStrings bounds a workbook's table of shared strings.
	maxSharedStrings = 1 << 20
	// maxMerges bounds the merged ranges one sheet reports on.
	maxMerges = 10_000
	// The largest sheet a spreadsheet makes; cells past it are ignored.
	maxSheetRows    = 1 << 20
	maxSheetColumns = 1 << 14
)

// SheetChoice is a workbook with more than one sheet holding values and
// no sheet named, or a name it does not have (Asked): the person picks one
// of Sheets and sends the file again with its name.
type SheetChoice struct {
	Workbook string
	Asked    string
	Sheets   []model.FileSheet
}

func (e *SheetChoice) Error() string {
	if e.Asked != "" {
		return fmt.Sprintf("the workbook has no sheet named %q", e.Asked)
	}
	return fmt.Sprintf("the workbook has %d sheets: choose one", len(e.Sheets))
}

// errBudget is a workbook that takes more than maxWorkbookRead to read.
var errBudget = errors.New("workbook too large to read")

// errBroken is a workbook that is not what it says it is.
var errBroken = errors.New("damaged workbook")

// ReadSheet is Read for an upload that may be a workbook, with the name of
// the sheet to read. A workbook with one sheet holding values needs no
// name; with several, an empty or unknown name returns *SheetChoice. For
// anything else sheet is ignored.
func ReadSheet(name string, data []byte, sheet string) (*File, error) {
	if len(data) > MaxBytes {
		return nil, &Refusal{Code: RefuseTooLarge}
	}
	if bytes.HasPrefix(data, cfbMagic) {
		w, err := openXLS(data)
		if err != nil {
			return nil, err
		}
		return w.read(sheet)
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		w, err := openWorkbook(data)
		if err != nil {
			return nil, err
		}
		if w != nil {
			return w.read(sheet)
		}
	}
	return readText(name, data)
}

// workbook is an opened .xlsx or .ods archive, or .xls stream.
type workbook struct {
	format string
	files  map[string]*zip.File
	left   int64
	sheets []sheetRef

	// .xlsx and .xls
	date1904 bool
	shared   []string
	styles   []dateKind

	// .xls only: the Workbook stream of records
	stream []byte

	// .xlsx only
	sharedPath      string
	stylesPath      string
	sharedAndStyles bool

	// .ods only
	hiddenStyles map[string]bool
}

// sheetRef is a sheet in workbook order: its part (.xlsx), where its
// records start (.xls) or its position among the tables (.ods).
type sheetRef struct {
	name   string
	hidden bool
	part   string
	at     int
}

// openWorkbook returns nil, nil for bytes that are no readable archive,
// so that sniffing words the refusal; an archive that holds no workbook
// is refused as one.
func openWorkbook(data []byte) (*workbook, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, nil
	}
	w := &workbook{files: map[string]*zip.File{}, left: maxWorkbookRead}
	for _, f := range zr.File {
		key := strings.ToLower(strings.TrimPrefix(f.Name, "/"))
		if _, ok := w.files[key]; !ok {
			w.files[key] = f
		}
	}
	switch {
	case w.files["xl/workbook.xml"] != nil:
		w.format = WorkbookXLSX
		err = w.openXLSX()
	case w.files["xl/workbook.bin"] != nil:
		return nil, &Refusal{Code: RefuseSpreadsheet}
	case w.isODS():
		w.format = WorkbookODS
		err = w.openODS()
	default:
		return nil, &Refusal{Code: RefuseArchive}
	}
	if err != nil {
		return nil, w.refusal(err, "")
	}
	return w, nil
}

// refusal words a failure to read: a workbook too large to read, or one
// that cannot be read at all (damaged, encrypted, or not the format its
// parts claim).
func (w *workbook) refusal(err error, sheet string) error {
	var r *Refusal
	switch {
	case errors.As(err, &r):
		return r
	case errors.Is(err, errBudget):
		return &Refusal{Code: RefuseSheetTooLarge, Sheet: sheet}
	default:
		return &Refusal{Code: RefuseSpreadsheet}
	}
}

func (w *workbook) isODS() bool {
	f := w.files["mimetype"]
	if f == nil {
		return false
	}
	rc, err := f.Open()
	if err != nil {
		return false
	}
	defer rc.Close()
	head, _ := io.ReadAll(io.LimitReader(rc, 128))
	return bytes.HasPrefix(bytes.TrimSpace(head), []byte("application/vnd.oasis.opendocument.spreadsheet"))
}

// part opens one of the archive's parts as XML, its inflated bytes counted
// against the read's budget. The decoder reads only UTF-8 and expands no
// entity beyond XML's own.
func (w *workbook) part(name string) (*xml.Decoder, func(), error) {
	f := w.files[strings.ToLower(strings.TrimPrefix(name, "/"))]
	if f == nil {
		return nil, nil, fmt.Errorf("%w: no part %s", errBroken, name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, err
	}
	d := xml.NewDecoder(&budgeted{r: rc, w: w})
	return d, func() { _ = rc.Close() }, nil
}

type budgeted struct {
	r io.Reader
	w *workbook
}

func (b *budgeted) Read(p []byte) (int, error) {
	if b.w.left <= 0 {
		return 0, errBudget
	}
	if int64(len(p)) > b.w.left {
		p = p[:b.w.left]
	}
	n, err := b.r.Read(p)
	b.w.left -= int64(n)
	return n, err
}

// next is the decoder's next token. Running out of budget wins over the
// syntax error it may cause.
func (w *workbook) next(d *xml.Decoder) (xml.Token, error) {
	tok, err := d.Token()
	if err != nil && w.left <= 0 {
		return nil, errBudget
	}
	return tok, err
}

// read picks the sheet and reads it as CSV. An .ods file names its sheets
// only as it is read, so a name is looked up after listing them.
func (w *workbook) read(asked string) (*File, error) {
	if asked != "" && w.format != WorkbookODS {
		if i := w.find(asked); i >= 0 {
			return w.readSheet(i)
		}
	}
	sheets, only, err := w.list()
	if err != nil {
		return nil, w.refusal(err, "")
	}
	switch {
	case asked != "":
		if i := w.find(asked); i >= 0 {
			return w.readSheet(i)
		}
		return nil, &SheetChoice{Workbook: w.format, Asked: asked, Sheets: sheets}
	case only >= 0:
		return w.readSheet(only)
	case only == -1:
		return nil, &Refusal{Code: RefuseEmpty}
	default:
		return nil, &SheetChoice{Workbook: w.format, Sheets: sheets}
	}
}

func (w *workbook) find(name string) int {
	for i, s := range w.sheets {
		if s.name == name {
			return i
		}
	}
	return -1
}

func (w *workbook) readSheet(i int) (*File, error) {
	g, err := w.grid(i)
	if err != nil {
		return nil, w.refusal(err, w.sheets[i].name)
	}
	return w.file(w.sheets[i], g)
}

// list reads every sheet to say how large it is. only is the one sheet
// holding values, -1 when none does and -2 when several do.
func (w *workbook) list() ([]model.FileSheet, int, error) {
	var out []model.FileSheet
	only := -1
	err := w.each(-1, func(i int, g *grid) {
		s := model.FileSheet{Name: w.sheets[i].name, Hidden: w.sheets[i].hidden, Rows: g.height, Columns: g.width}
		if _, err := g.csv(); err != nil {
			s.TooLarge = true
		}
		out = append(out, s)
		if s.Rows > 0 || s.TooLarge {
			if only == -1 {
				only = i
			} else {
				only = -2
			}
		}
	})
	return out, only, err
}

// grid reads one sheet afresh, with a budget of its own.
func (w *workbook) grid(i int) (*grid, error) {
	w.left = maxWorkbookRead
	var out *grid
	err := w.each(i, func(_ int, g *grid) { out = g })
	if err == nil && out == nil {
		err = errBroken
	}
	return out, err
}

// each reads sheet want, or every sheet when want is -1, and calls fn with
// its cells.
func (w *workbook) each(want int, fn func(i int, g *grid)) error {
	switch w.format {
	case WorkbookODS:
		return w.eachODS(want, fn)
	case WorkbookXLSX:
		if err := w.loadSharedAndStyles(); err != nil {
			return err
		}
	}
	for i, s := range w.sheets {
		if want >= 0 && i != want {
			continue
		}
		var g *grid
		var err error
		if w.format == WorkbookXLS {
			g, err = w.readXLSSheet(s.at)
		} else {
			g, err = w.readXLSXSheet(s.part)
		}
		if err != nil {
			return err
		}
		fn(i, g)
	}
	return nil
}

// file renders a sheet as CSV and profiles it as an uploaded CSV would be,
// with what only a workbook has to say on top.
func (w *workbook) file(s sheetRef, g *grid) (*File, error) {
	if g.height == 0 && !g.over {
		return nil, &Refusal{Code: RefuseEmpty, Sheet: s.name}
	}
	text, err := g.csv()
	if err != nil {
		return nil, &Refusal{Code: RefuseSheetTooLarge, Sheet: s.name}
	}
	p := profileCSV(text, ',')
	p.Workbook, p.Sheet = w.format, s.name
	for _, t := range []struct {
		code string
		t    tally
	}{{ProblemMergedCells, g.mergedTally()}, {ProblemErrorCells, g.errors}, {ProblemFormulaNoValue, g.uncached}} {
		if t.t.count > 0 {
			p.Problems = append(p.Problems, model.FileProblem{Code: t.code, Count: t.t.count, Cell: cellRef(t.t.row, t.t.col)})
		}
	}
	if n := controlCount(text); n > 0 {
		p.Problems = append(p.Problems, model.FileProblem{Code: ProblemControlChars, Count: n})
	}
	return &File{Kind: model.FileKindCSV, Text: text, Profile: p}, nil
}

// grid holds a sheet's cells with values, no more than its CSV may hold.
type grid struct {
	cells         []gridCell
	width, height int
	size          int
	over          bool
	merges        []gridRange
	errors        tally
	uncached      tally
	merged        tally
}

type gridCell struct {
	row, col int
	value    string
}

type gridRange struct{ row, col int }

// tally counts cells of a kind and keeps the first in reading order.
type tally struct{ count, row, col int }

func (t *tally) add(row, col int) { t.addN(row, col, 1) }

func (t *tally) addN(row, col, n int) {
	if t.count == 0 || row < t.row || (row == t.row && col < t.col) {
		t.row, t.col = row, col
	}
	t.count += n
}

// set records a value. Its bytes and a separator count towards the CSV's
// size, so a sheet too large to attach stops growing at the limit.
func (g *grid) set(row, col int, value string) {
	if value == "" || g.over || row < 1 || col < 1 || row > maxSheetRows || col > maxSheetColumns {
		return
	}
	g.size += len(value) + 1
	if g.size > MaxBytes {
		g.over = true
		g.cells = nil
		return
	}
	g.cells = append(g.cells, gridCell{row: row, col: col, value: value})
	g.width, g.height = max(g.width, col), max(g.height, row)
}

func (g *grid) merge(row, col int) {
	if len(g.merges) < maxMerges {
		g.merges = append(g.merges, gridRange{row, col})
	}
}

func (g *grid) sort() {
	slices.SortStableFunc(g.cells, func(a, b gridCell) int {
		if a.row != b.row {
			return a.row - b.row
		}
		return a.col - b.col
	})
}

// mergedTally counts the merged ranges whose first cell holds a value: the
// others are formatting.
func (g *grid) mergedTally() tally {
	g.sort()
	t := g.merged
	for _, m := range g.merges {
		_, found := slices.BinarySearchFunc(g.cells, m, func(c gridCell, m gridRange) int {
			if c.row != m.row {
				return c.row - m.row
			}
			return c.col - m.col
		})
		if found {
			t.add(m.row, m.col)
		}
	}
	return t
}

// csv writes the sheet as RFC 4180 text: rows 1 to the last with a value,
// each as wide as the widest, a merged range's value in its first cell.
func (g *grid) csv() (string, error) {
	if g.over || int64(g.height)*int64(g.width) > MaxBytes {
		return "", errBudget
	}
	g.sort()
	var b strings.Builder
	w := csv.NewWriter(&b)
	record := make([]string, g.width)
	i := 0
	for row := 1; row <= g.height; row++ {
		clear(record)
		for ; i < len(g.cells) && g.cells[i].row == row; i++ {
			if c := g.cells[i]; record[c.col-1] == "" {
				record[c.col-1] = c.value
			}
		}
		if err := w.Write(record); err != nil {
			return "", err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return "", err
	}
	if b.Len() > MaxBytes {
		return "", errBudget
	}
	return b.String(), nil
}

// cellRef is a cell's A1 reference.
func cellRef(row, col int) string {
	var letters []byte
	for c := col; c > 0; c = (c - 1) / 26 {
		letters = append(letters, byte('A'+(c-1)%26))
	}
	slices.Reverse(letters)
	return string(letters) + strconv.Itoa(row)
}

// parseRef reads an A1 reference; a $ before either part is allowed.
func parseRef(ref string) (row, col int, ok bool) {
	i := 0
	if i < len(ref) && ref[i] == '$' {
		i++
	}
	for ; i < len(ref); i++ {
		c := ref[i] | 0x20
		if c < 'a' || c > 'z' {
			break
		}
		col = col*26 + int(c-'a'+1)
		if col > maxSheetColumns {
			return 0, 0, false
		}
	}
	if i < len(ref) && ref[i] == '$' {
		i++
	}
	if col == 0 || i == len(ref) || len(ref)-i > 7 {
		return 0, 0, false
	}
	row, err := strconv.Atoi(ref[i:])
	if err != nil || row < 1 || row > maxSheetRows {
		return 0, 0, false
	}
	return row, col, true
}

// plainNumber writes f as a plain decimal to 15 significant digits, as a
// spreadsheet shows it: 0.1+0.2 is 0.3, never 0.30000000000000004.
func plainNumber(f float64) string {
	if f == 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		if f == 0 {
			return "0"
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	s := strconv.FormatFloat(f, 'e', 14, 64)
	neg := s[0] == '-'
	s = strings.TrimPrefix(s, "-")
	mantissa, exponent, _ := strings.Cut(s, "e")
	e, _ := strconv.Atoi(exponent)
	digits := strings.TrimRight(strings.Replace(mantissa, ".", "", 1), "0")
	point := e + 1
	var out string
	switch {
	case point <= 0:
		out = "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		out = digits + strings.Repeat("0", point-len(digits))
	default:
		out = digits[:point] + "." + digits[point:]
	}
	if neg {
		out = "-" + out
	}
	return out
}

// numberText is a stored number as text, a date or time when its format
// says so; what does not parse stays as written.
func numberText(raw string, kind dateKind, date1904 bool) string {
	v := strings.TrimSpace(raw)
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return v
	}
	return numberValue(f, kind, date1904)
}

// numberValue is numberText for a number already read.
func numberValue(f float64, kind dateKind, date1904 bool) string {
	if kind != notDate {
		if s, ok := serialText(f, kind, date1904); ok {
			return s
		}
	}
	return plainNumber(f)
}

// dateKind is what a number format makes of a number.
type dateKind uint8

const (
	notDate dateKind = iota
	asDate
	asTime
	asDuration
)

// serialText turns a spreadsheet date serial (days since the epoch, the
// time of day as the fraction) into ISO text.
func serialText(serial float64, kind dateKind, date1904 bool) (string, bool) {
	if serial < 0 || serial >= 2958466 {
		return "", false
	}
	if kind == asDuration || (kind == asTime && serial < 1) {
		return clockText(int64(math.Round(serial * 86400))), true
	}
	days := math.Floor(serial)
	secs := math.Round((serial - days) * 86400)
	var epoch time.Time
	switch {
	case date1904:
		epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case days == 0 || days == 60:
		// 0 January 1900 and the 29 February 1900 that Lotus invented.
		return "", false
	case days < 60:
		epoch = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	default:
		epoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	}
	return dateText(epoch.AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second)), true
}

// dateText is YYYY-MM-DD, with HH:MM:SS when there is a time of day.
func dateText(t time.Time) string {
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04:05")
}

// clockText is a time or duration in seconds as H:MM:SS, hours not
// wrapped at a day.
func clockText(secs int64) string {
	sign := ""
	if secs < 0 {
		sign, secs = "-", -secs
	}
	return fmt.Sprintf("%s%02d:%02d:%02d", sign, secs/3600, secs/60%60, secs%60)
}

// isoDateText normalises an ISO 8601 date or date-time to dateText.
func isoDateText(raw string) string {
	v := strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04:05.999999999", time.RFC3339Nano} {
		if t, err := time.Parse(layout, v); err == nil {
			return dateText(t.Round(time.Second))
		}
	}
	return v
}

// durationText reads an ISO 8601 duration such as PT09H15M00S (an .ods
// time) as H:MM:SS.
func durationText(raw string) string {
	v := strings.TrimSpace(raw)
	rest, neg := strings.CutPrefix(v, "-")
	rest, ok := strings.CutPrefix(rest, "P")
	if !ok {
		return v
	}
	var secs float64
	inTime := false
	for rest != "" {
		if rest[0] == 'T' {
			inTime, rest = true, rest[1:]
			continue
		}
		end := strings.IndexAny(rest, "YMWDHS")
		if end <= 0 {
			return v
		}
		n, err := strconv.ParseFloat(rest[:end], 64)
		if err != nil || n < 0 || n > 1e9 {
			return v
		}
		switch unit := rest[end]; {
		case unit == 'D' && !inTime:
			secs += n * 86400
		case unit == 'W' && !inTime:
			secs += n * 7 * 86400
		case unit == 'H' && inTime:
			secs += n * 3600
		case unit == 'M' && inTime:
			secs += n * 60
		case unit == 'S' && inTime:
			secs += n
		default:
			return v
		}
		rest = rest[end+1:]
	}
	s := int64(math.Round(secs))
	if neg {
		s = -s
	}
	return clockText(s)
}

// controlCount counts the control characters a file keeps as text.
func controlCount[T string | []byte](s T) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f' && c != '\v') || c == 0x7F {
			n++
		}
	}
	return n
}

// attr is an attribute's value by local name, and by namespace when space
// is not empty.
func attr(e xml.StartElement, space, local string) (string, bool) {
	for _, a := range e.Attr {
		if a.Name.Local == local && (space == "" || a.Name.Space == space) {
			return a.Value, true
		}
	}
	return "", false
}

// count reads a repeat or span attribute: at least 1, at most limit.
func count(e xml.StartElement, space, local string, limit int) int {
	v, ok := attr(e, space, local)
	if !ok {
		return 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 {
		return 1
	}
	return min(n, limit)
}
