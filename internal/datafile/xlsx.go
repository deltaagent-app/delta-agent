package datafile

import (
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Office Open XML workbooks (.xlsx, .xlsm; strict or transitional): the
// workbook part lists the sheets, its relationships name their parts, the
// shared strings hold the text cells point at and the styles say which
// numbers are dates. Elements are matched by local name, so both
// namespaces read alike. Macros, external links and charts are never read.

func (w *workbook) openXLSX() error {
	const main = "xl/workbook.xml"
	rels, err := w.rels("xl/_rels/workbook.xml.rels", path.Dir(main))
	if err != nil {
		return err
	}
	w.sharedPath, w.stylesPath = "xl/sharedStrings.xml", "xl/styles.xml"
	for _, r := range rels {
		switch {
		case strings.HasSuffix(r.typ, "/sharedStrings"):
			w.sharedPath = r.target
		case strings.HasSuffix(r.typ, "/styles"):
			w.stylesPath = r.target
		}
	}
	d, done, err := w.part(main)
	if err != nil {
		return err
	}
	defer done()
	for {
		tok, err := w.next(d)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		e, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch e.Name.Local {
		case "workbookPr":
			v, _ := attr(e, "", "date1904")
			w.date1904 = v == "1" || strings.EqualFold(v, "true")
		case "sheet":
			name, _ := attr(e, "", "name")
			state, _ := attr(e, "", "state")
			id, _ := attr(e, "", "id")
			r, ok := rels[id]
			// Chart, dialog and macro sheets hold no table.
			if !ok || !strings.HasSuffix(r.typ, "/worksheet") || len(w.sheets) == MaxSheets {
				continue
			}
			w.sheets = append(w.sheets, sheetRef{name: name, hidden: state == "hidden" || state == "veryHidden", part: r.target})
		}
	}
}

type relationship struct{ typ, target string }

// rels reads a relationships part: internal targets by id, resolved
// against dir.
func (w *workbook) rels(name, dir string) (map[string]relationship, error) {
	out := map[string]relationship{}
	d, done, err := w.part(name)
	if err != nil {
		return out, nil
	}
	defer done()
	for {
		tok, err := w.next(d)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "Relationship" {
			continue
		}
		if mode, _ := attr(e, "", "TargetMode"); mode == "External" {
			continue
		}
		id, _ := attr(e, "", "Id")
		typ, _ := attr(e, "", "Type")
		target, _ := attr(e, "", "Target")
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = path.Join(dir, target)
		}
		out[id] = relationship{typ: typ, target: target}
	}
}

// loadSharedAndStyles reads the parts every sheet refers to, once.
func (w *workbook) loadSharedAndStyles() error {
	if w.sharedAndStyles {
		return nil
	}
	w.sharedAndStyles = true
	if err := w.loadShared(); err != nil {
		return err
	}
	return w.loadStyles()
}

// loadShared reads the shared strings: each <si> is its <t> runs, without
// the phonetic guides (<rPh>) that annotate East Asian text.
func (w *workbook) loadShared() error {
	if w.files[strings.ToLower(w.sharedPath)] == nil {
		return nil
	}
	d, done, err := w.part(w.sharedPath)
	if err != nil {
		return err
	}
	defer done()
	var b strings.Builder
	inItem, inText, phonetic := false, false, 0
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
			switch t.Name.Local {
			case "si":
				if len(w.shared) == maxSharedStrings {
					return errBudget
				}
				inItem = true
				b.Reset()
			case "rPh":
				phonetic++
			case "t":
				inText = inItem && phonetic == 0
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				w.shared = append(w.shared, unescapeOOXML(b.String()))
				inItem = false
			case "rPh":
				phonetic--
			case "t":
				inText = false
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		}
	}
}

// loadStyles reads which cell formats (<cellXfs>) show a number as a date,
// a time or a duration.
func (w *workbook) loadStyles() error {
	if w.files[strings.ToLower(w.stylesPath)] == nil {
		return nil
	}
	d, done, err := w.part(w.stylesPath)
	if err != nil {
		return err
	}
	defer done()
	custom := map[int]string{}
	var formats []int
	inFormats, inXfs := false, false
	for {
		tok, err := w.next(d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmts":
				inFormats = true
			case "cellXfs":
				inXfs = true
			case "numFmt":
				// Differential formats (<dxfs>) carry numFmts of their own.
				if inFormats {
					id, _ := attr(t, "", "numFmtId")
					code, _ := attr(t, "", "formatCode")
					if n, err := strconv.Atoi(id); err == nil {
						custom[n] = code
					}
				}
			case "xf":
				if inXfs && len(formats) < 1<<16 {
					id, _ := attr(t, "", "numFmtId")
					n, _ := strconv.Atoi(id)
					formats = append(formats, n)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "numFmts":
				inFormats = false
			case "cellXfs":
				inXfs = false
			}
		}
	}
	w.setStyles(custom, formats)
	return nil
}

// setStyles keeps what each cell format makes of a number, by the number
// format it names: one of the workbook's codes or one of Excel's own.
func (w *workbook) setStyles(custom map[int]string, formats []int) {
	w.styles = make([]dateKind, len(formats))
	for i, id := range formats {
		if code, ok := custom[id]; ok {
			w.styles[i] = formatKind(code)
		} else {
			w.styles[i] = builtinKind(id)
		}
	}
}

// builtinKind is what Excel's numbered formats without a code show.
func builtinKind(id int) dateKind {
	switch {
	case id >= 14 && id <= 17, id == 22, id >= 27 && id <= 31, id >= 34 && id <= 36, id >= 50 && id <= 58:
		return asDate
	case id >= 18 && id <= 21, id == 32, id == 33, id == 45, id == 47:
		return asTime
	case id == 46:
		return asDuration
	}
	return notDate
}

// formatKind reads a number format code: a date when its first section
// has a day, month or year, a time when it has only hours, minutes or
// seconds, a duration when they are elapsed ([h]). Quoted text, escaped
// characters, colours, conditions and locales are not part of the format.
func formatKind(code string) dateKind {
	var b strings.Builder
	elapsed := false
	quoted := false
scan:
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case quoted:
			quoted = c != '"'
		case c == '"':
			quoted = true
		case c == '\\' || c == '_' || c == '*':
			i++
		case c == ';':
			break scan
		case c == '[':
			end := strings.IndexByte(code[i:], ']')
			if end < 0 {
				break scan
			}
			inner := strings.ToLower(code[i+1 : i+end])
			if inner != "" && strings.Trim(inner, "hms") == "" {
				elapsed = true
				b.WriteString(inner)
			}
			i += end
		default:
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
		}
	}
	s := b.String()
	hasDate := strings.ContainsAny(s, "dy")
	hasTime := strings.ContainsAny(s, "hs") || strings.Contains(s, "am/pm") || strings.Contains(s, "a/p")
	switch {
	case elapsed && !hasDate:
		return asDuration
	case hasDate:
		return asDate
	case hasTime:
		return asTime
	case strings.ContainsRune(s, 'm'):
		// m alone is a month: mmm yyyy has y, mmmm on its own does not.
		return asDate
	}
	return notDate
}

// styleKind is the date kind of cell format s.
func (w *workbook) styleKind(s string) dateKind {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n >= len(w.styles) {
		return notDate
	}
	return w.styles[n]
}

// xlsxCell is a cell being read.
type xlsxCell struct {
	row, col int
	typ      string
	style    string
	formula  bool
	value    bool
	inline   bool
	text     strings.Builder
}

// readXLSXSheet reads a worksheet part's cells and merged ranges. Rows and
// cells without a reference follow the one before.
func (w *workbook) readXLSXSheet(part string) (*grid, error) {
	d, done, err := w.part(part)
	if err != nil {
		return nil, err
	}
	defer done()
	g := &grid{}
	var c xlsxCell
	row, col := 0, 0
	inData, inCell, capture, phonetic := false, false, false, 0
	for {
		tok, err := w.next(d)
		if errors.Is(err, io.EOF) {
			return g, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sheetData":
				inData = true
			case "row":
				if !inData {
					continue
				}
				row++
				if v, ok := attr(t, "", "r"); ok {
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						row = n
					}
				}
				col = 0
			case "c":
				if !inData {
					continue
				}
				col++
				if v, ok := attr(t, "", "r"); ok {
					if r, cc, ok := parseRef(v); ok {
						row, col = r, cc
					}
				}
				c.row, c.col, c.formula, c.value, c.inline = row, col, false, false, false
				c.typ, _ = attr(t, "", "t")
				c.style, _ = attr(t, "", "s")
				c.text.Reset()
				inCell = true
			case "f":
				c.formula = inCell
			case "v":
				if inCell {
					c.value, capture = true, true
					c.text.Reset()
				}
			case "is":
				c.inline, c.value = inCell, inCell
			case "t":
				capture = inCell && c.inline && phonetic == 0
			case "rPh":
				phonetic++
			case "mergeCell":
				ref, _ := attr(t, "", "ref")
				first, _, _ := strings.Cut(ref, ":")
				if r, cc, ok := parseRef(first); ok {
					g.merge(r, cc)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "sheetData":
				inData = false
			case "v", "t":
				capture = false
			case "rPh":
				phonetic--
			case "c":
				if inCell {
					g.set(c.row, c.col, w.cellText(&c, g))
				}
				inCell = false
			}
		case xml.CharData:
			if capture {
				c.text.Write(t)
			}
		}
	}
}

// cellText is a cell's value as CSV text. A formula shows the result the
// workbook saved; one without a saved result is empty and counted.
func (w *workbook) cellText(c *xlsxCell, g *grid) string {
	raw := c.text.String()
	if c.formula && !c.value {
		g.uncached.add(c.row, c.col)
		return ""
	}
	switch c.typ {
	case "s":
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 || n >= len(w.shared) {
			return ""
		}
		return w.shared[n]
	case "inlineStr", "str":
		return unescapeOOXML(raw)
	case "b":
		switch strings.TrimSpace(raw) {
		case "1", "true":
			return "TRUE"
		case "0", "false":
			return "FALSE"
		}
		return raw
	case "e":
		if v := strings.TrimSpace(raw); v != "" {
			g.errors.add(c.row, c.col)
			return v
		}
		return ""
	case "d":
		return isoDateText(raw)
	}
	return numberText(raw, w.styleKind(c.style), w.date1904)
}

// unescapeOOXML decodes the _xHHHH_ escapes Office writes for characters
// XML cannot hold (a carriage return is _x000D_). NUL is dropped.
func unescapeOOXML(s string) string {
	if !strings.Contains(s, "_x") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if i+7 <= len(s) && s[i] == '_' && s[i+1] == 'x' && s[i+6] == '_' {
			if n, err := strconv.ParseUint(s[i+2:i+6], 16, 32); err == nil {
				switch r := rune(n); {
				case r == 0:
				case utf8.ValidRune(r):
					b.WriteRune(r)
				default:
					b.WriteRune(utf8.RuneError)
				}
				i += 7
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
