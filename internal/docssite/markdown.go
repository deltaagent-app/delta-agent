package docssite

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

// markdown is the one renderer the site builds with. GFM gives tables, task
// lists, strikethrough and autolinks; the heading options keep GitHub-style
// anchors (a custom ID generator preserves underscores and derives IDs the way
// the app's glossary does).
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(
		parser.WithAutoHeadingID(),
		parser.WithAttribute(),
	),
	goldmark.WithRendererOptions(html.WithUnsafe()),
)

type heading struct {
	level int
	id    string
	title string
}

// parseMarkdown strips a leading H1 (the page template renders the title) and
// parses the rest into an AST. Each page parses with a fresh ID set, so
// duplicate headings get -1, -2 in page order.
func parseMarkdown(source []byte) (ast.Node, []byte) {
	body := stripLeadingH1(source)
	ctx := parser.NewContext(parser.WithIDs(newSlugIDs()))
	doc := markdown.Parser().Parse(text.NewReader(body), parser.WithContext(ctx))
	return doc, body
}

func stripLeadingH1(source []byte) []byte {
	rest := source
	offset := 0
	for {
		end := bytes.IndexByte(rest[offset:], '\n')
		var line []byte
		if end < 0 {
			line = rest[offset:]
		} else {
			line = rest[offset : offset+end]
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			if end < 0 {
				return source
			}
			offset += end + 1
			continue
		}
		if strings.HasPrefix(trimmed, "# ") && !strings.HasPrefix(trimmed, "## ") {
			if end < 0 {
				return nil
			}
			return rest[offset+end+1:]
		}
		return source
	}
}

func renderMarkdown(doc ast.Node, source []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := markdown.Renderer().Render(&buf, source, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func collectHeadings(doc ast.Node, source []byte) []heading {
	var out []heading
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := node.(*ast.Heading)
		if !ok {
			return ast.WalkContinue, nil
		}
		id := ""
		if value, ok := h.AttributeString("id"); ok {
			switch v := value.(type) {
			case []byte:
				id = string(v)
			case string:
				id = v
			}
		}
		out = append(out, heading{level: h.Level, id: id, title: inlineText(h, source)})
		return ast.WalkContinue, nil
	})
	return out
}

// inlineText flattens a heading's inline children to readable text for the
// table of contents and search index.
func inlineText(node ast.Node, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(node, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := child.(type) {
		case *ast.Text:
			b.Write(n.Segment.Value(source))
			if n.SoftLineBreak() || n.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(n.Value)
		case *ast.AutoLink:
			b.Write(n.Label(source))
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// slugIDs generates GitHub-style anchors. Unlike goldmark's built-in
// generator it keeps underscores (accounts-without-token_sha256) and matches
// web/src/lib/glossaryParse.ts (lowercase, letters/digits/spaces/-/_ only,
// spaces to hyphens, collapsed runs).
type slugIDs struct {
	used map[string]bool
}

func newSlugIDs() *slugIDs {
	return &slugIDs{used: map[string]bool{}}
}

var (
	spaceRun = regexp.MustCompile(`\s+`)
	dashRun  = regexp.MustCompile(`-{2,}`)
)

func slugify(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	s := spaceRun.ReplaceAllString(strings.TrimSpace(b.String()), "-")
	s = dashRun.ReplaceAllString(s, "-")
	return s
}

func (ids *slugIDs) Generate(value []byte, kind ast.NodeKind) []byte {
	base := slugify(string(value))
	if base == "" {
		if kind == ast.KindHeading {
			base = "heading"
		} else {
			base = "id"
		}
	}
	id := base
	for n := 1; ids.used[id]; n++ {
		id = base + "-" + itoa(n)
	}
	ids.used[id] = true
	return []byte(id)
}

func (ids *slugIDs) Put(value []byte) {
	ids.used[string(value)] = true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
