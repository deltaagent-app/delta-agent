// Package docscheck checks the user documentation: the pages docs/site.json
// lists, and every link, anchor and image in them. The website's repository
// (docs/development.md, "The public website") builds the pages from that file
// and applies the same rules, so what passes here builds there.
package docscheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// manifest is docs/site.json. A page's address is <section>/<page>/, or
// <section>/ for a page named index. The website shows a page's title from
// here in place of the source's leading H1.
type manifest struct {
	Assets     string `json:"assets"`
	HomeSource string `json:"home_source"`
	Sections   []struct {
		Slug        string `json:"slug"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Pages       []struct {
			Slug     string `json:"slug"`
			Title    string `json:"title"`
			Summary  string `json:"summary"`
			Source   string `json:"source"`
			Featured bool   `json:"featured"`
		} `json:"pages"`
	} `json:"sections"`
}

type page struct {
	source  string
	doc     ast.Node
	anchors map[string]bool
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Check returns every problem in the documentation of the repository at root,
// joined, or nil.
func Check(root string) error {
	f, err := os.Open(filepath.Join(root, "docs", "site.json"))
	if err != nil {
		return err
	}
	defer f.Close()
	var m manifest
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return fmt.Errorf("docs/site.json: %w", err)
	}

	var problems []error
	addf := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	pages := map[string]*page{}
	var order []*page
	add := func(source string) {
		if source == "" || path.IsAbs(source) || path.Clean(source) != source || strings.HasPrefix(source, "../") {
			addf("docs/site.json: source %q must be a clean path in the repository", source)
			return
		}
		if pages[source] != nil {
			addf("docs/site.json: %s is listed twice", source)
			return
		}
		p, err := readPage(root, source)
		if err != nil {
			addf("%w", err)
			return
		}
		pages[source] = p
		order = append(order, p)
	}
	add(m.HomeSource)
	if len(m.Sections) == 0 {
		addf("docs/site.json: no sections")
	}
	slugs := map[string]bool{}
	for _, section := range m.Sections {
		if !slugPattern.MatchString(section.Slug) || section.Title == "" || len(section.Pages) == 0 || slugs[section.Slug] {
			addf("docs/site.json: section %q needs a slug of its own in lowercase words, a title and a page", section.Slug)
		}
		slugs[section.Slug] = true
		for _, p := range section.Pages {
			address := section.Slug + "/" + p.Slug
			if !slugPattern.MatchString(p.Slug) || p.Title == "" || slugs[address] {
				addf("docs/site.json: page %q needs a slug of its own in lowercase words and a title", address)
			}
			slugs[address] = true
			add(p.Source)
		}
	}

	for _, p := range order {
		_ = ast.Walk(p.doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			var problem string
			switch n := node.(type) {
			case *ast.Link:
				problem = checkLink(root, m.Assets, p, pages, string(n.Destination), false)
			case *ast.Image:
				problem = checkLink(root, m.Assets, p, pages, string(n.Destination), true)
			}
			if problem != "" {
				addf("%s: %s", p.source, problem)
			}
			return ast.WalkContinue, nil
		})
	}
	return errors.Join(problems...)
}

// checkLink says what is wrong with one link or image, or "".
func checkLink(root, assets string, from *page, pages map[string]*page, dest string, image bool) string {
	u, err := url.Parse(dest)
	if err != nil {
		return fmt.Sprintf("invalid link %q: %v", dest, err)
	}
	if u.Scheme != "" || strings.HasPrefix(dest, "//") {
		return ""
	}
	target := from.source
	switch {
	case strings.HasPrefix(u.Path, "/"):
		// A leading slash is the root of the repository.
		target = path.Clean(strings.TrimPrefix(u.Path, "/"))
	case u.Path != "":
		target = path.Join(path.Dir(from.source), u.Path)
	case u.Fragment == "":
		return fmt.Sprintf("link %q names no target", dest)
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		return fmt.Sprintf("link %q points outside the repository", dest)
	}
	if p := pages[target]; p != nil {
		if image {
			return fmt.Sprintf("image %q is a page", dest)
		}
		if u.Fragment != "" && !p.anchors[u.Fragment] {
			return fmt.Sprintf("link %q: %s has no heading #%s", dest, target, u.Fragment)
		}
		return ""
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(target)))
	if err != nil {
		return fmt.Sprintf("link %q: %s does not exist", dest, target)
	}
	if inAssets := strings.HasPrefix(target, assets+"/"); (image || inAssets) && (!inAssets || info.IsDir()) {
		return fmt.Sprintf("%q must be a file under %s", dest, assets)
	}
	return ""
}

var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID(), parser.WithAttribute()),
)

func readPage(root, source string) (*page, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(source)))
	if err != nil {
		return nil, err
	}
	ctx := parser.NewContext(parser.WithIDs(slugIDs{}))
	p := &page{
		source:  source,
		doc:     markdown.Parser().Parse(text.NewReader(withoutTitle(raw)), parser.WithContext(ctx)),
		anchors: map[string]bool{},
	}
	var twice []string
	_ = ast.Walk(p.doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if h, ok := node.(*ast.Heading); ok && entering {
			value, _ := h.AttributeString("id")
			id, _ := value.([]byte)
			if p.anchors[string(id)] {
				twice = append(twice, string(id))
			}
			p.anchors[string(id)] = true
		}
		return ast.WalkContinue, nil
	})
	if len(twice) > 0 {
		return nil, fmt.Errorf("%s: heading id used twice: %s", source, strings.Join(twice, ", "))
	}
	return p, nil
}

// withoutTitle drops a leading H1, which the website replaces, so its anchor
// does not exist there.
func withoutTitle(source []byte) []byte {
	trimmed := strings.TrimLeft(string(source), " \t\r\n")
	if !strings.HasPrefix(trimmed, "# ") {
		return source
	}
	_, rest, _ := strings.Cut(trimmed, "\n")
	return []byte(rest)
}

// slugIDs makes the anchors GitHub and the panel's Help (glossaryParse.ts)
// make: lowercase, only letters, digits, - and _, and -1, -2 for a repeat.
type slugIDs map[string]bool

func (ids slugIDs) Generate(value []byte, _ ast.NodeKind) []byte {
	base := slugify(string(value))
	if base == "" {
		base = "heading"
	}
	id := base
	for n := 1; ids[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	ids[id] = true
	return []byte(id)
}

func (ids slugIDs) Put(value []byte) { ids[string(value)] = true }

var dashRun = regexp.MustCompile(`-{2,}`)

func slugify(title string) string {
	kept := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) || r == '-' || r == '_' {
			return unicode.ToLower(r)
		}
		return -1
	}, title)
	return dashRun.ReplaceAllString(strings.Join(strings.Fields(kept), "-"), "-")
}
