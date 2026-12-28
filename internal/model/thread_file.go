package model

import "time"

// AgentFile is a private CSV or plain-text file, or a workbook's sheet read
// as CSV, attached to one Agent thread. It is analysed once, on upload; its content stays with the thread
// and reaches the model only as data in that thread's turns.
type AgentFile struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Kind      string      `json:"kind"`
	Size      int64       `json:"size"`
	CreatedAt time.Time   `json:"created_at"`
	Profile   FileProfile `json:"profile"`
}

// AgentFileView is a file with a window of its rows or lines, for Inspect.
type AgentFileView struct {
	AgentFile
	Preview FilePreview `json:"preview"`
}

const (
	FileKindCSV  = "csv"
	FileKindText = "text"
)

// FileProfile is what the server computed from a file. Row numbers count
// data rows from 1, the first row after the header; line numbers count the
// file's lines from 1.
type FileProfile struct {
	// Delimiter is the sniffed separator of a CSV: ",", ";" or "\t".
	Delimiter string `json:"delimiter,omitempty"`
	BOM       bool   `json:"bom,omitempty"`
	// HasHeader is false when the first row looked like data; columns are
	// then named "column 1", "column 2" and so on.
	HasHeader bool `json:"has_header,omitempty"`
	// LenientQuotes reads a CSV whose quotes are out of place without
	// stopping; the bad_quotes problem says where.
	LenientQuotes bool `json:"lenient_quotes,omitempty"`
	// Rows are the data rows analysed, at most the row limit; RowsInFile
	// counts every data row.
	Rows       int `json:"rows,omitempty"`
	RowsInFile int `json:"rows_in_file,omitempty"`
	// ColumnsInFile is the header's width before the column limit.
	ColumnsInFile int          `json:"columns_in_file,omitempty"`
	Columns       []FileColumn `json:"columns,omitempty"`
	// Lines of a text file.
	Lines int `json:"lines,omitempty"`
	// Workbook ("xlsx", "xls" or "ods") and Sheet name the sheet a CSV was read
	// from, when the upload was a spreadsheet workbook.
	Workbook string        `json:"workbook,omitempty"`
	Sheet    string        `json:"sheet,omitempty"`
	Problems []FileProblem `json:"problems"`
}

// FileSheet is one sheet of an uploaded workbook, offered to pick from:
// Rows and Columns run to the last with a value. TooLarge says its CSV is
// over the byte limit, so it cannot be attached.
type FileSheet struct {
	Name     string `json:"name"`
	Hidden   bool   `json:"hidden,omitempty"`
	Rows     int    `json:"rows"`
	Columns  int    `json:"columns"`
	TooLarge bool   `json:"too_large,omitempty"`
}

// FileColumn profiles one CSV column over every analysed row. Number
// figures are exact decimals with "." as the decimal mark, whatever the
// file used; DecimalComma says the file wrote "," instead.
type FileColumn struct {
	Name string `json:"name"`
	// Type is number, date, boolean, text or empty (no values at all).
	Type         string `json:"type"`
	Count        int    `json:"count"`
	Missing      int    `json:"missing"`
	Sum          string `json:"sum,omitempty"`
	Mean         string `json:"mean,omitempty"`
	Min          string `json:"min,omitempty"`
	Max          string `json:"max,omitempty"`
	DecimalComma bool   `json:"decimal_comma,omitempty"`
	// Distinct counts different values up to a cap; DistinctCapped says
	// there are more.
	Distinct       int         `json:"distinct,omitempty"`
	DistinctCapped bool        `json:"distinct_capped,omitempty"`
	Top            []FileCount `json:"top,omitempty"`
}

// FileCount is one of a text or boolean column's most frequent values.
type FileCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// FileProblem is something the person should know before relying on the
// file. Row and Line point at the first occurrence, or Cell (A1) in a
// workbook's sheet; Count says how many; Columns names the columns it
// concerns.
type FileProblem struct {
	Code     string   `json:"code"`
	Row      int      `json:"row,omitempty"`
	Line     int      `json:"line,omitempty"`
	Cell     string   `json:"cell,omitempty"`
	Count    int      `json:"count,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Expected int      `json:"expected,omitempty"`
	Got      int      `json:"got,omitempty"`
	Columns  []string `json:"columns,omitempty"`
}

// FilePreview is a window of a file as text, never evaluated: header and
// numbered rows of a CSV, or numbered lines of a text file. Long cells are
// cut and marked.
type FilePreview struct {
	Start  int              `json:"start"`
	Header []string         `json:"header,omitempty"`
	Rows   []FilePreviewRow `json:"rows"`
	// More is true when rows or lines follow this window.
	More bool `json:"more"`
}

// FilePreviewRow is one data row (Cells) or one line of text (Text).
type FilePreviewRow struct {
	N     int      `json:"n"`
	Line  int      `json:"line"`
	Cells []string `json:"cells,omitempty"`
	Text  *string  `json:"text,omitempty"`
}
