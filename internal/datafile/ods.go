package datafile

import (
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
)

// OpenDocument spreadsheets (.ods, .ots): every sheet is a <table:table>
// in content.xml, rows and cells repeat by count, a cell carries its typed
// value in attributes and its text in paragraphs, and a hidden sheet's
// table style says display="false". Comments and drawings are skipped.

const (
	odsOffice  = "urn:oasis:names:tc:opendocument:xmlns:office:1.0"
	odsTable   = "urn:oasis:names:tc:opendocument:xmlns:table:1.0"
	odsText    = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
	odsStyle   = "urn:oasis:names:tc:opendocument:xmlns:style:1.0"
	odsDraw    = "urn:oasis:names:tc:opendocument:xmlns:drawing:1.0"
	odsCalcext = "urn:org:documentfoundation:names:experimental:calc:xmlns:calcext:1.0"
)

// openODS finds nothing ahead: the sheets are named as content.xml is read.
func (w *workbook) openODS() error {
	if w.files["content.xml"] == nil {
		return errBroken
	}
	return nil
}

// odsCell is a cell being read.
type odsCell struct {
	covered    bool
	repeat     int
	spanned    bool
	formula    bool
	valueType  string
	calcType   string
	value      string
	text       strings.Builder
	paragraphs int
}

// eachODS reads content.xml, naming the sheets as it meets them, and calls
// fn with sheet want's cells, or every sheet's when want is -1.
func (w *workbook) eachODS(want int, fn func(i int, g *grid)) error {
	d, done, err := w.part("content.xml")
	if err != nil {
		return err
	}
	defer done()
	hidden := map[string]bool{}
	tableStyle := ""
	index, depth := -1, 0
	var g *grid
	row, col, rowRepeat := 0, 0, 1
	var rowCells []gridCell
	rowSize := 0
	var c odsCell
	inCell, para, skip := false, 0, 0
	for {
		tok, err := w.next(d)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if skip > 0 {
				skip++
				continue
			}
			space, local := t.Name.Space, t.Name.Local
			switch {
			case space == odsStyle && local == "style":
				tableStyle = ""
				if family, _ := attr(t, odsStyle, "family"); family == "table" {
					tableStyle, _ = attr(t, odsStyle, "name")
				}
			case space == odsStyle && local == "table-properties":
				if v, _ := attr(t, odsTable, "display"); v == "false" && tableStyle != "" {
					hidden[tableStyle] = true
				}
			case inCell && (space == odsDraw || local == "annotation" || local == "table" || local == "shapes"):
				skip = 1
			case space == odsTable && local == "table":
				if depth++; depth > 1 {
					continue
				}
				index++
				g = nil
				if index >= MaxSheets {
					continue
				}
				if index >= len(w.sheets) {
					name, _ := attr(t, odsTable, "name")
					style, _ := attr(t, odsTable, "style-name")
					w.sheets = append(w.sheets, sheetRef{name: name, hidden: hidden[style]})
				}
				if want < 0 || want == index {
					g = &grid{}
				}
				row = 0
			case space == odsTable && local == "table-row" && depth == 1:
				rowRepeat = count(t, odsTable, "number-rows-repeated", maxSheetRows)
				rowCells, rowSize, col = rowCells[:0], 0, 0
			case space == odsTable && (local == "table-cell" || local == "covered-table-cell") && depth == 1:
				c = odsCell{covered: local == "covered-table-cell", repeat: count(t, odsTable, "number-columns-repeated", maxSheetColumns)}
				c.spanned = count(t, odsTable, "number-columns-spanned", 2) > 1 || count(t, odsTable, "number-rows-spanned", 2) > 1
				_, c.formula = attr(t, odsTable, "formula")
				c.valueType, _ = attr(t, odsOffice, "value-type")
				c.calcType, _ = attr(t, odsCalcext, "value-type")
				switch c.valueType {
				case "float", "percentage", "currency":
					c.value, _ = attr(t, odsOffice, "value")
				case "date":
					c.value, _ = attr(t, odsOffice, "date-value")
				case "time":
					c.value, _ = attr(t, odsOffice, "time-value")
				case "boolean":
					c.value, _ = attr(t, odsOffice, "boolean-value")
				case "string":
					c.value, _ = attr(t, odsOffice, "string-value")
				}
				inCell, para = true, 0
			case inCell && space == odsText && (local == "p" || local == "h"):
				if para == 0 {
					if c.paragraphs > 0 {
						c.write("\n")
					}
					c.paragraphs++
				}
				para++
			case inCell && para > 0 && space == odsText:
				switch local {
				case "s":
					c.write(strings.Repeat(" ", count(t, odsText, "c", 1024)))
				case "tab":
					c.write("\t")
				case "line-break":
					c.write("\n")
				}
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			space, local := t.Name.Space, t.Name.Local
			switch {
			case space == odsTable && local == "table":
				if depth--; depth > 0 {
					continue
				}
				if g != nil {
					fn(index, g)
					if want == index {
						return nil
					}
				}
				g = nil
			case space == odsTable && (local == "table-cell" || local == "covered-table-cell") && depth == 1 && inCell:
				inCell = false
				if g != nil && !c.covered {
					if v := c.result(g, row+1, col+1, c.repeat*rowRepeat); v != "" {
						for k := 0; k < c.repeat && !g.over; k++ {
							if rowSize += len(v) + 1; rowSize > MaxBytes {
								g.over, g.cells = true, nil
								break
							}
							rowCells = append(rowCells, gridCell{col: col + 1 + k, value: v})
						}
						if c.spanned {
							g.merged.add(row+1, col+1)
						}
					}
				}
				col += c.repeat
			case space == odsTable && local == "table-row" && depth == 1:
				if g != nil {
					for r := 1; r <= rowRepeat && row+r <= maxSheetRows && !g.over && len(rowCells) > 0; r++ {
						for _, rc := range rowCells {
							g.set(row+r, rc.col, rc.value)
						}
					}
				}
				row += rowRepeat
			case inCell && space == odsText && (local == "p" || local == "h"):
				para--
			}
		case xml.CharData:
			if inCell && para > 0 {
				c.write(string(t))
			}
		}
	}
}

// write adds text to the cell up to what a CSV could hold.
func (c *odsCell) write(s string) {
	if c.text.Len() <= MaxBytes {
		c.text.WriteString(s)
	}
}

// result is the cell's value as CSV text: the typed value, not the text a
// format made of it. A formula shows its saved result.
// cells is how many cells the element stands for where it repeats.
func (c *odsCell) result(g *grid, row, col, cells int) string {
	switch {
	case c.calcType == "error":
		v := c.text.String()
		if v != "" {
			g.errors.addN(row, col, cells)
		}
		return v
	case c.formula && c.valueType == "":
		g.uncached.addN(row, col, cells)
		return ""
	}
	switch c.valueType {
	case "float", "percentage", "currency":
		return numberText(c.value, notDate, false)
	case "date":
		return isoDateText(c.value)
	case "time":
		return durationText(c.value)
	case "boolean":
		v, err := strconv.ParseBool(strings.TrimSpace(c.value))
		switch {
		case err != nil:
			return c.value
		case v:
			return "TRUE"
		default:
			return "FALSE"
		}
	case "string":
		if c.value != "" {
			return c.value
		}
	}
	return c.text.String()
}
