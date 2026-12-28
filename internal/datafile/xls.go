package datafile

import (
	"encoding/binary"
	"math"
	"strings"
	"unicode/utf16"
)

// Excel 97-2003 workbooks (.xls, [MS-XLS], BIFF8): a stream of records in
// a compound file. The globals list the sheets, the shared strings and the
// number formats; each sheet's substream holds its cells. A formula is its
// saved result; its expression is never read. Charts, macros and embedded
// objects are never read. A workbook encrypted with a password of its own
// and one of an older Excel are refused.

const (
	biffFormula     = 0x0006
	biffEOF         = 0x000A
	biffDateMode    = 0x0022
	biffFilePass    = 0x002F
	biffContinue    = 0x003C
	biffBoundSheet  = 0x0085
	biffMulRK       = 0x00BD
	biffRString     = 0x00D6
	biffXF          = 0x00E0
	biffMergedCells = 0x00E5
	biffSST         = 0x00FC
	biffLabelSST    = 0x00FD
	biffNumber      = 0x0203
	biffLabel       = 0x0204
	biffBoolErr     = 0x0205
	biffString      = 0x0207
	biffRK          = 0x027E
	biffFormat      = 0x041E
	biffBOF         = 0x0809

	biff8          = 0x0600
	biffGlobals    = 0x0005
	biffWorksheet  = 0x0010
	maxCellFormats = 1 << 16
)

// biffErrors are the error values a cell holds.
var biffErrors = map[byte]string{
	0x00: "#NULL!", 0x07: "#DIV/0!", 0x0F: "#VALUE!", 0x17: "#REF!",
	0x1D: "#NAME?", 0x24: "#NUM!", 0x2A: "#N/A", 0x2B: "#GETTING_DATA",
}

func openXLS(data []byte) (*workbook, error) {
	// Anything else in a compound file, an encrypted .xlsx included, has
	// no such stream; Excel 95 and older name theirs "Book".
	stream, err := cfbStream(data, "Workbook")
	if err != nil {
		return nil, &Refusal{Code: RefuseSpreadsheet}
	}
	w := &workbook{format: WorkbookXLS, stream: stream, left: maxWorkbookRead}
	if err := w.readGlobals(); err != nil {
		return nil, w.refusal(err, "")
	}
	return w, nil
}

// record is the record at off and where the next one starts, its bytes
// counted against the read's budget.
func (w *workbook) record(off int) (typ uint16, body []byte, next int, err error) {
	if off < 0 || off > len(w.stream)-4 {
		return 0, nil, 0, broken("records end early")
	}
	typ = binary.LittleEndian.Uint16(w.stream[off:])
	next = off + 4 + int(binary.LittleEndian.Uint16(w.stream[off+2:]))
	if next > len(w.stream) {
		return 0, nil, 0, broken("record cut short")
	}
	if w.left -= int64(next - off); w.left < 0 {
		return 0, nil, 0, errBudget
	}
	return typ, w.stream[off+4 : next], next, nil
}

// continued is a record's body followed by those of its CONTINUE records.
func (w *workbook) continued(body []byte, next int) (*biffReader, error) {
	r := &biffReader{parts: [][]byte{body}}
	for next <= len(w.stream)-4 && binary.LittleEndian.Uint16(w.stream[next:]) == biffContinue {
		_, more, after, err := w.record(next)
		if err != nil {
			return nil, err
		}
		r.parts, next = append(r.parts, more), after
	}
	return r, nil
}

// bof requires the record at off to open a BIFF8 substream of that kind,
// and returns where its records start.
func (w *workbook) bof(off int, kind uint16) (int, error) {
	typ, body, next, err := w.record(off)
	if err != nil {
		return 0, err
	}
	if typ != biffBOF || len(body) < 4 || binary.LittleEndian.Uint16(body) != biff8 || binary.LittleEndian.Uint16(body[2:]) != kind {
		return 0, broken("not a BIFF8 substream")
	}
	return next, nil
}

func (w *workbook) readGlobals() error {
	le := binary.LittleEndian
	off, err := w.bof(0, biffGlobals)
	if err != nil {
		return err
	}
	decrypted := false
	custom := map[int]string{}
	var formats []int
	for {
		typ, body, next, err := w.record(off)
		if err != nil {
			return err
		}
		off = next
		switch {
		case typ == biffEOF:
			w.setStyles(custom, formats)
			return nil
		case typ == biffFilePass:
			if decrypted {
				return broken("encrypted twice")
			}
			if err := w.decrypt(body, off); err != nil {
				return err
			}
			decrypted = true
		case typ == biffDateMode && len(body) >= 2:
			w.date1904 = le.Uint16(body) == 1
		case typ == biffFormat && len(body) >= 2:
			r := &biffReader{parts: [][]byte{body[2:]}}
			if code, ok := r.text(); ok {
				custom[int(le.Uint16(body))] = code
			}
		case typ == biffXF && len(body) >= 4 && len(formats) < maxCellFormats:
			formats = append(formats, int(le.Uint16(body[2:])))
		case typ == biffBoundSheet && len(body) >= 8:
			// Chart and macro sheets (body[5]) hold no table.
			if body[5] != 0 || len(w.sheets) == MaxSheets {
				continue
			}
			r := &biffReader{parts: [][]byte{body[8:]}}
			name, ok := r.chars(int(body[6]), body[7]&1 != 0)
			if !ok {
				return broken("sheet name cut short")
			}
			w.sheets = append(w.sheets, sheetRef{name: name, hidden: body[4]&3 != 0, at: int(le.Uint32(body))})
		case typ == biffSST:
			r, err := w.continued(body, next)
			if err != nil {
				return err
			}
			if err := w.loadSST(r); err != nil {
				return err
			}
		}
	}
}

// loadSST reads the shared strings. The count the record states is only a
// limit: the table ends where its bytes do.
func (w *workbook) loadSST(r *biffReader) error {
	if _, ok := r.uint(4); !ok {
		return broken("shared strings cut short")
	}
	unique, ok := r.uint(4)
	if !ok {
		return broken("shared strings cut short")
	}
	w.shared = w.shared[:0]
	for range unique {
		if len(w.shared) == maxSharedStrings {
			return errBudget
		}
		s, ok := r.text()
		if !ok {
			return broken("shared strings cut short")
		}
		w.shared = append(w.shared, s)
	}
	return nil
}

// readXLSSheet reads the cells and merged ranges of the sheet whose
// substream starts at off. A formula with a text result is followed by
// that text; one that is not counts as a formula without a saved result.
func (w *workbook) readXLSSheet(off int) (*grid, error) {
	le := binary.LittleEndian
	off, err := w.bof(off, biffWorksheet)
	if err != nil {
		return nil, err
	}
	g := &grid{}
	depth := 0 // of substreams embedded in the sheet, such as charts
	waiting, row, col := false, 0, 0
	noText := func() {
		if waiting {
			g.uncached.add(row, col)
			waiting = false
		}
	}
	for {
		typ, body, next, err := w.record(off)
		if err != nil {
			return nil, err
		}
		off = next
		switch {
		case typ == biffBOF:
			depth++
		case typ == biffEOF && depth > 0:
			depth--
		case depth > 0:
		case typ == biffEOF:
			noText()
			return g, nil
		case typ == biffString && waiting:
			r, err := w.continued(body, next)
			if err != nil {
				return nil, err
			}
			s, ok := r.text()
			if !ok {
				return nil, broken("formula text cut short")
			}
			g.set(row, col, s)
			waiting = false
		case typ == biffMergedCells && len(body) >= 2:
			for i := range int(le.Uint16(body)) {
				if at := 2 + 8*i; at+8 <= len(body) {
					g.merge(int(le.Uint16(body[at:]))+1, int(le.Uint16(body[at+4:]))+1)
				}
			}
		case len(body) < 6:
		default:
			// Every cell record starts with its row, column and format.
			r, c, xf := int(le.Uint16(body))+1, int(le.Uint16(body[2:]))+1, int(le.Uint16(body[4:]))
			switch {
			case typ == biffNumber && len(body) >= 14:
				noText()
				g.set(r, c, w.cellNumber(math.Float64frombits(le.Uint64(body[6:])), xf))
			case typ == biffRK && len(body) >= 10:
				noText()
				g.set(r, c, w.cellNumber(rkNumber(le.Uint32(body[6:])), xf))
			case typ == biffMulRK:
				noText()
				// Format and value pairs, then the last column.
				for i := 0; 4+6*i+6 <= len(body)-2; i++ {
					p := body[4+6*i:]
					g.set(r, c+i, w.cellNumber(rkNumber(le.Uint32(p[2:])), int(le.Uint16(p))))
				}
			case typ == biffLabelSST && len(body) >= 10:
				noText()
				if i := le.Uint32(body[6:]); int64(i) < int64(len(w.shared)) {
					g.set(r, c, w.shared[i])
				}
			case typ == biffLabel || typ == biffRString:
				noText()
				rd := &biffReader{parts: [][]byte{body[6:]}}
				n, ok := rd.uint(2)
				flags, ok2 := rd.uint(1)
				if s, ok3 := rd.chars(int(n), flags&1 != 0); ok && ok2 && ok3 {
					g.set(r, c, s)
				}
			case typ == biffBoolErr && len(body) >= 8:
				noText()
				g.set(r, c, boolErrText(body[6], body[7] != 0, g, r, c))
			case typ == biffFormula && len(body) >= 14:
				noText()
				res := body[6:14]
				if res[6] != 0xFF || res[7] != 0xFF {
					g.set(r, c, w.cellNumber(math.Float64frombits(le.Uint64(res)), xf))
					continue
				}
				switch res[0] {
				case 0:
					waiting, row, col = true, r, c
				case 1, 2:
					g.set(r, c, boolErrText(res[2], res[0] == 2, g, r, c))
				}
			}
		}
	}
}

func boolErrText(v byte, isError bool, g *grid, row, col int) string {
	switch {
	case isError:
		g.errors.add(row, col)
		if s, ok := biffErrors[v]; ok {
			return s
		}
		return "#UNKNOWN!"
	case v != 0:
		return "TRUE"
	}
	return "FALSE"
}

// cellNumber is a number as CSV text under cell format xf.
func (w *workbook) cellNumber(f float64, xf int) string {
	kind := notDate
	if xf < len(w.styles) {
		kind = w.styles[xf]
	}
	return numberValue(f, kind, w.date1904)
}

// rkNumber decodes a number packed in 32 bits: the top 30 bits of a
// double or a 30-bit integer, either possibly a hundredfold.
func rkNumber(v uint32) float64 {
	var f float64
	if v&2 != 0 {
		f = float64(int32(v) >> 2)
	} else {
		f = math.Float64frombits(uint64(v&^3) << 32)
	}
	if v&1 != 0 {
		f /= 100
	}
	return f
}

// biffReader reads across a record and its CONTINUE records.
type biffReader struct{ parts [][]byte }

// more drops the parts read to their end.
func (r *biffReader) more() bool {
	for len(r.parts) > 0 && len(r.parts[0]) == 0 {
		r.parts = r.parts[1:]
	}
	return len(r.parts) > 0
}

// uint reads a little-endian number of size bytes.
func (r *biffReader) uint(size int) (uint32, bool) {
	var v uint32
	for i := range size {
		if !r.more() {
			return 0, false
		}
		v |= uint32(r.parts[0][0]) << (8 * i)
		r.parts[0] = r.parts[0][1:]
	}
	return v, true
}

func (r *biffReader) skip(n int) bool {
	for n > 0 {
		if !r.more() {
			return false
		}
		step := min(n, len(r.parts[0]))
		r.parts[0], n = r.parts[0][step:], n-step
	}
	return true
}

// chars reads n characters, two bytes each when wide and otherwise their
// low byte. Text that runs on into a CONTINUE record says anew, in that
// record's first byte, which of the two follows.
func (r *biffReader) chars(n int, wide bool) (string, bool) {
	var units []uint16
	for len(units) < n {
		if len(r.parts) == 0 {
			return "", false
		}
		if len(r.parts[0]) == 0 {
			if !r.more() {
				return "", false
			}
			wide = r.parts[0][0]&1 != 0
			r.parts[0] = r.parts[0][1:]
			continue
		}
		p := r.parts[0]
		switch {
		case !wide:
			units, r.parts[0] = append(units, uint16(p[0])), p[1:]
		case len(p) >= 2:
			units, r.parts[0] = append(units, binary.LittleEndian.Uint16(p)), p[2:]
		default:
			return "", false
		}
	}
	return strings.ReplaceAll(string(utf16.Decode(units)), "\x00", ""), true
}

// text reads a string with its two-byte length, without the formatting
// runs and phonetic guides that may follow the characters.
func (r *biffReader) text() (string, bool) {
	n, ok := r.uint(2)
	if !ok {
		return "", false
	}
	flags, ok := r.uint(1)
	if !ok {
		return "", false
	}
	var runs, ext uint32
	if flags&8 != 0 {
		if runs, ok = r.uint(2); !ok {
			return "", false
		}
	}
	if flags&4 != 0 {
		if ext, ok = r.uint(4); !ok || ext > math.MaxInt32 {
			return "", false
		}
	}
	s, ok := r.chars(int(n), flags&1 != 0)
	if !ok || !r.skip(4*int(runs)) || !r.skip(int(ext)) {
		return "", false
	}
	return s, true
}
