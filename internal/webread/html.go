package webread

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Elements whose text is never page content, and those that usually hold
// the site's furniture rather than the page's.
var (
	neverText = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
		atom.Svg: true, atom.Math: true, atom.Iframe: true, atom.Object: true, atom.Canvas: true, atom.Audio: true,
		atom.Video: true, atom.Select: true, atom.Textarea: true, atom.Button: true, atom.Dialog: true}
	furniture = map[atom.Atom]bool{atom.Nav: true, atom.Footer: true, atom.Aside: true}
	voids     = map[atom.Atom]bool{atom.Area: true, atom.Base: true, atom.Br: true, atom.Col: true, atom.Embed: true,
		atom.Hr: true, atom.Img: true, atom.Input: true, atom.Link: true, atom.Meta: true, atom.Source: true,
		atom.Track: true, atom.Wbr: true}
	blocks = map[atom.Atom]bool{atom.Address: true, atom.Article: true, atom.Blockquote: true, atom.Dd: true,
		atom.Div: true, atom.Dl: true, atom.Dt: true, atom.Figcaption: true, atom.Figure: true, atom.Form: true,
		atom.Header: true, atom.Hr: true, atom.Main: true, atom.Ol: true, atom.P: true, atom.Section: true,
		atom.Table: true, atom.Tr: true, atom.Ul: true, atom.Details: true, atom.Summary: true, atom.Fieldset: true}
	headings = map[atom.Atom]string{atom.H1: "# ", atom.H2: "## ", atom.H3: "### ", atom.H4: "#### ", atom.H5: "##### ", atom.H6: "###### "}
)

// enoughText is what an extraction must hold before the page's own
// <main>, or the page without its furniture, is trusted to be the content.
const enoughText = 200

// htmlText reads a page's title and its visible text: headings, list items
// and table cells marked as such, links as their words only. It works on the
// token stream, so broken or deeply nested markup costs no more than its
// length.
func htmlText(page []byte) (title, text string) {
	title, text = extract(page, true)
	if len(text) < enoughText {
		if _, all := extract(page, false); len(all) > len(text) {
			text = all
		}
	}
	return title, text
}

func extract(page []byte, skipFurniture bool) (title, text string) {
	var (
		z         = html.NewTokenizer(bytes.NewReader(page))
		w         textWriter
		skip      atom.Atom // the element being skipped, and how deep in it
		skipTag   string
		depth     int
		inTitle   bool
		pre       int
		mainStart = -1
		mainEnd   = -1
	)
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		if kind == html.TextToken {
			switch {
			case inTitle:
				title += string(z.Text())
			case depth > 0:
			case pre > 0:
				w.raw(string(z.Text()))
			default:
				w.words(string(z.Text()))
			}
			continue
		}
		if kind != html.StartTagToken && kind != html.EndTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		name, attrs := z.TagName()
		tag := atom.Lookup(name)
		if depth > 0 {
			if tag == skip && (tag != 0 || string(name) == skipTag) {
				switch kind {
				case html.StartTagToken:
					depth++
				case html.EndTagToken:
					depth--
				}
			}
			continue
		}
		if kind == html.EndTagToken {
			switch {
			case tag == atom.Title:
				inTitle = false
			case tag == atom.Pre:
				pre = max(0, pre-1)
				w.line()
			case tag == atom.Main && mainStart >= 0:
				mainEnd = w.b.Len()
				w.line()
			case headings[tag] != "" || blocks[tag] || tag == atom.Li:
				w.line()
			}
			continue
		}
		hidden := attrs && isHidden(z)
		if kind == html.StartTagToken && !voids[tag] && (hidden || neverText[tag] || skipFurniture && furniture[tag]) {
			skip, skipTag, depth = tag, string(name), 1
			w.space()
			continue
		}
		switch {
		case tag == atom.Title:
			inTitle = title == "" && kind == html.StartTagToken
		case headings[tag] != "":
			w.blank()
			w.mark(headings[tag])
		case tag == atom.Li:
			w.line()
			w.mark("- ")
		case tag == atom.Td, tag == atom.Th:
			w.cell()
		case tag == atom.Br:
			w.line()
		case tag == atom.Pre:
			w.line()
			pre++
		case tag == atom.P:
			w.blank()
		case blocks[tag]:
			w.line()
		}
		if tag == atom.Main && mainStart < 0 {
			mainStart = w.b.Len()
		}
	}
	text = w.b.String()
	if mainStart >= 0 {
		if mainEnd < mainStart {
			mainEnd = len(text)
		}
		if inner := strings.TrimSpace(text[mainStart:mainEnd]); len(inner) >= enoughText {
			text = inner
		}
	}
	return strings.Join(strings.Fields(title), " "), strings.TrimSpace(text)
}

// isHidden reads the current tag's attributes for the common ways a page
// keeps text out of sight, where instructions to a model like to sit.
func isHidden(z *html.Tokenizer) bool {
	for {
		key, value, more := z.TagAttr()
		switch string(key) {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(string(value), "true") {
				return true
			}
		case "style":
			style := strings.ToLower(strings.Join(strings.Fields(string(value)), ""))
			for _, off := range []string{"display:none", "visibility:hidden", "font-size:0;", "font-size:0px", "opacity:0;"} {
				if strings.Contains(style+";", off) {
					return true
				}
			}
		}
		if !more {
			return false
		}
	}
}

// textWriter joins words with single spaces and blocks with line breaks.
type textWriter struct {
	b strings.Builder
	// gap is what goes before the next text: "", " ", "\n" or "\n\n".
	gap  string
	lead string
}

func (w *textWriter) widen(gap string) {
	if len(gap) > len(w.gap) || w.gap == " " && gap != "" {
		w.gap = gap
	}
}

func (w *textWriter) space() { w.widen(" ") }
func (w *textWriter) line()  { w.widen("\n") }
func (w *textWriter) blank() { w.widen("\n\n") }

// mark puts a heading's or list item's marker before its first word.
func (w *textWriter) mark(s string) { w.lead = s }

func (w *textWriter) cell() {
	if w.gap != "\n" && w.gap != "\n\n" && w.b.Len() > 0 {
		w.gap, w.lead = " ", "| "
	}
}

func (w *textWriter) put(s string) {
	if w.b.Len() > 0 {
		w.b.WriteString(w.gap)
	}
	w.b.WriteString(w.lead)
	w.b.WriteString(s)
	w.gap, w.lead = "", ""
}

func (w *textWriter) words(s string) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		if s != "" {
			w.space()
		}
		return
	}
	if isSpace(s[0]) {
		w.space()
	}
	w.put(strings.Join(fields, " "))
	if isSpace(s[len(s)-1]) {
		w.space()
	}
}

func (w *textWriter) raw(s string) {
	if strings.TrimSpace(s) != "" {
		w.put(strings.Trim(strings.ReplaceAll(s, "\r\n", "\n"), "\n"))
		if strings.HasSuffix(s, "\n") {
			w.line()
		}
	}
}

func isSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\t' || b == '\r' || b == '\f' }
