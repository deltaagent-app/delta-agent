// Package docssite builds Delta Agent's static documentation site from the
// markdown sources in the repository and docs/site.json.
package docssite

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/ast"
)

//go:embed templates/*.html static/*
var content embed.FS

// Manifest is docs/site.json: the pages the site publishes and where they come
// from. A page's slug is its folder; its source is a markdown file in the
// repository whose leading H1 the template replaces with the manifest title.
type Manifest struct {
	Title       string `json:"title"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
	RepoURL     string `json:"repo_url"`
	Branch      string `json:"branch"`
	// SiteURL is where the hosted site lives and DemoURL the hosted demo;
	// both are origins without a trailing slash.
	SiteURL string `json:"site_url"`
	DemoURL string `json:"demo_url"`
	// HostedPrivacy is the source of the hosted site's own privacy and contact
	// page, which only a hosted build publishes.
	HostedPrivacy string `json:"hosted_privacy"`
	// Eyebrow is the line above the home page's title, Requirements the one
	// under its install command.
	Eyebrow      string      `json:"eyebrow"`
	Requirements string      `json:"requirements"`
	Highlights   []Highlight `json:"highlights"`
	Assets       string      `json:"assets"`
	HomeSource   string      `json:"home_source"`
	Install      string      `json:"install"`
	DemoImage    string      `json:"demo_image"`
	DemoAlt      string      `json:"demo_alt"`
	DemoCaption  string      `json:"demo_caption"`
	// Video, when set, takes the place of the demo image on the home page.
	// Poster is what shows before it plays, or instead of it.
	Video        string    `json:"video"`
	VideoPoster  string    `json:"video_poster"`
	VideoLabel   string    `json:"video_label"`
	VideoCaption string    `json:"video_caption"`
	Sections     []Section `json:"sections"`
}

// Highlight is one thing the product does, on the home page, with the page
// (by its source) that documents it.
type Highlight struct {
	Title  string `json:"title"`
	Text   string `json:"text"`
	Source string `json:"source"`
}

// Section is one group of pages in the sidebar (Getting started, Concepts…).
type Section struct {
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Pages       []Page `json:"pages"`
}

// Page is one documentation page in the manifest.
type Page struct {
	Slug     string `json:"slug"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Source   string `json:"source"`
	Featured bool   `json:"featured"`
}

// Options configures a site build.
type Options struct {
	Root         string
	ManifestPath string
	OutDir       string
	Version      string
	// Hosted builds the site for its own domain (hosted.go) instead of the
	// offline archive.
	Hosted *Hosted
}

// Build renders the site into Options.OutDir and returns an error listing
// every broken link or manifest problem it found.
func Build(opts Options) error {
	root := opts.Root
	if root == "" {
		root = "."
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("docs site: resolve root: %w", err)
	}
	manifestPath := opts.ManifestPath
	if manifestPath == "" {
		manifestPath = filepath.Join(rootAbs, "docs", "site.json")
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("docs site: read manifest: %w", err)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return fmt.Errorf("docs site: parse %s: %w", manifestPath, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return fmt.Errorf("docs site: %s has trailing content", manifestPath)
	}
	if m.Branch == "" {
		m.Branch = "main"
	}
	m.Title = strings.TrimSpace(m.Title)
	m.Tagline = strings.TrimSpace(m.Tagline)
	m.Description = strings.TrimSpace(m.Description)
	if m.Description == "" {
		m.Description = m.Tagline
	}
	m.RepoURL = strings.TrimRight(strings.TrimSpace(m.RepoURL), "/")
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "dev"
	}

	var problems []string
	addf := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf("docs site: "+format, args...))
	}
	if m.Title == "" {
		addf("manifest needs a title")
	}
	if m.Tagline == "" {
		addf("manifest needs a tagline")
	}
	if m.RepoURL != "" {
		u, err := url.Parse(m.RepoURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			addf("manifest repo_url %q is not an http(s) URL", m.RepoURL)
		}
	}
	m.SiteURL = strings.TrimRight(strings.TrimSpace(m.SiteURL), "/")
	m.DemoURL = strings.TrimRight(strings.TrimSpace(m.DemoURL), "/")
	for name, value := range map[string]string{"site_url": m.SiteURL, "demo_url": m.DemoURL} {
		if value == "" {
			continue
		}
		if u, err := url.Parse(value); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
			addf("manifest %s %q is not an https origin", name, value)
		}
	}
	if opts.Hosted != nil && (m.SiteURL == "" || m.DemoURL == "") {
		addf("a hosted build needs site_url and demo_url")
	}
	slugPattern := regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	sectionSlugs := map[string]bool{}
	pageSlugs := map[string]string{}
	outRels := map[string]string{}
	sourceOwners := map[string]string{}

	for si := range m.Sections {
		sec := &m.Sections[si]
		sec.Title = strings.TrimSpace(sec.Title)
		if !slugPattern.MatchString(sec.Slug) {
			addf("section slug %q must be lowercase letters, digits and single hyphens", sec.Slug)
		}
		if sectionSlugs[sec.Slug] {
			addf("duplicate section slug %q", sec.Slug)
		}
		sectionSlugs[sec.Slug] = true
		if sec.Title == "" {
			addf("section %q needs a title", sec.Slug)
		}
		if len(sec.Pages) == 0 {
			addf("section %q has no pages", sec.Slug)
		}
		for pi := range sec.Pages {
			p := &sec.Pages[pi]
			p.Title = strings.TrimSpace(p.Title)
			p.Summary = strings.TrimSpace(p.Summary)
			if !slugPattern.MatchString(p.Slug) {
				addf("%s/%s: page slug must be lowercase letters, digits and single hyphens", sec.Slug, p.Slug)
			}
			key := sec.Slug + "/" + p.Slug
			if prev, ok := pageSlugs[key]; ok {
				addf("%s: duplicate page slug (also %s)", key, prev)
			}
			pageSlugs[key] = p.Source
			if p.Title == "" {
				addf("%s: page needs a title", key)
			}
			src, ok := repoRel(p.Source)
			if !ok {
				addf("%s: source %q must be a repository-relative path", key, p.Source)
				continue
			}
			p.Source = src
			outRel := pageOutRel(sec.Slug, p.Slug)
			if prev, ok := outRels[outRel]; ok {
				addf("%s: duplicate output path %s (also %s)", key, outRel, prev)
			}
			outRels[outRel] = key
			if owner, ok := sourceOwners[src]; ok {
				addf("%s: source %s is also used by %s", key, src, owner)
			}
			sourceOwners[src] = key
			info, err := os.Stat(filepath.Join(rootAbs, filepath.FromSlash(src)))
			if err != nil {
				addf("%s: source %s does not exist", key, src)
			} else if info.IsDir() {
				addf("%s: source %s is a directory", key, src)
			}
		}
	}

	homeSource := ""
	if m.HomeSource == "" {
		addf("manifest needs home_source")
	} else if src, ok := repoRel(m.HomeSource); !ok {
		addf("home_source %q must be a repository-relative path", m.HomeSource)
	} else {
		homeSource = src
		if owner, ok := sourceOwners[homeSource]; ok {
			addf("home_source %s is also a page source (%s)", homeSource, owner)
		}
		info, err := os.Stat(filepath.Join(rootAbs, filepath.FromSlash(homeSource)))
		if err != nil {
			addf("home_source %s does not exist", homeSource)
		} else if info.IsDir() {
			addf("home_source %s is a directory", homeSource)
		}
	}

	assetsRoot := ""
	if m.Assets != "" {
		rel, ok := repoRel(m.Assets)
		if !ok {
			addf("assets %q must be a repository-relative path", m.Assets)
		} else {
			assetsRoot = rel
			m.Assets = rel
			info, err := os.Stat(filepath.Join(rootAbs, filepath.FromSlash(rel)))
			if err != nil {
				addf("assets directory %s does not exist", rel)
			} else if !info.IsDir() {
				addf("assets %s is not a directory", rel)
			}
		}
	}
	for _, asset := range []struct{ field, name string }{
		{"demo_image", m.DemoImage}, {"video", m.Video}, {"video_poster", m.VideoPoster},
	} {
		if asset.name == "" {
			continue
		}
		if assetsRoot == "" {
			addf("%s %q needs an assets directory", asset.field, asset.name)
		} else if rel, ok := repoRel(path.Join(assetsRoot, asset.name)); !ok {
			addf("%s %q must stay inside %s", asset.field, asset.name, assetsRoot)
		} else {
			info, err := os.Stat(filepath.Join(rootAbs, filepath.FromSlash(rel)))
			if err != nil {
				addf("%s %s does not exist", asset.field, rel)
			} else if info.IsDir() {
				addf("%s %s is a directory", asset.field, rel)
			}
		}
	}
	if m.Video != "" && (m.VideoPoster == "" || m.VideoLabel == "") {
		addf("video needs video_poster and video_label")
	}

	// Parse each page once. IDs are generated before links are checked so a
	// fragment can be validated against every target page.
	parsed := []*parsedPage{}
	targets := map[string]*linkTarget{}
	homeParsed := &parsedPage{}
	if homeSource != "" {
		doc, body, headings, anchorProblems := parsePage(m, rootAbs, homeSource, "index.html")
		if len(anchorProblems) > 0 {
			for _, p := range anchorProblems {
				addf("%s", p)
			}
		} else {
			homeParsed.source = homeSource
			homeParsed.ast = doc
			homeParsed.body = body
			homeParsed.headings = headings
			homeParsed.target = &linkTarget{
				outRel:  "index.html",
				source:  homeSource,
				anchors: headingAnchors(headings),
			}
			targets[homeSource] = homeParsed.target
		}
	}
	for si := range m.Sections {
		sec := &m.Sections[si]
		for pi := range sec.Pages {
			p := &sec.Pages[pi]
			if p.Source == "" {
				continue
			}
			outRel := pageOutRel(sec.Slug, p.Slug)
			doc, body, headings, anchorProblems := parsePage(m, rootAbs, p.Source, outRel)
			if len(anchorProblems) > 0 {
				for _, problem := range anchorProblems {
					addf("%s", problem)
				}
				continue
			}
			bp := &parsedPage{
				spec:     p,
				section:  sec,
				slug:     sec.Slug + "/" + p.Slug,
				source:   p.Source,
				outRel:   outRel,
				ast:      doc,
				body:     body,
				headings: headings,
				target: &linkTarget{
					slug:    sec.Slug + "/" + p.Slug,
					outRel:  outRel,
					source:  p.Source,
					anchors: headingAnchors(headings),
				},
			}
			parsed = append(parsed, bp)
			targets[p.Source] = bp.target
		}
	}

	highlights := make([]highlightView, 0, len(m.Highlights))
	for _, h := range m.Highlights {
		target := targets[h.Source]
		if h.Title == "" || h.Text == "" || target == nil {
			addf("highlight %q needs a title, a text and the source of a page on the site", h.Title)
			continue
		}
		highlights = append(highlights, highlightView{Title: h.Title, Text: h.Text, OutRel: target.outRel})
	}

	var privacy *parsedPage
	if opts.Hosted != nil && m.HostedPrivacy != "" {
		page, pageProblems := hostedPrivacyPage(m, rootAbs, *opts.Hosted)
		for _, problem := range pageProblems {
			addf("%s", problem)
		}
		privacy = page
	}

	usedAssets := map[string]bool{}
	rewrite := func(p *parsedPage, isHome bool) {
		r := linkRewriter{
			root:       rootAbs,
			sourceRel:  p.source,
			current:    p.target,
			targets:    targets,
			assetsRoot: assetsRoot,
			repoURL:    m.RepoURL,
			branch:     m.Branch,
			usedAssets: usedAssets,
			problems:   &problems,
		}
		r.rewrite(p.ast, p.body)
		rendered, err := renderMarkdown(p.ast, p.body)
		if err != nil {
			addf("%s: render: %v", p.source, err)
			return
		}
		p.html = template.HTML(rendered)
		p.plain = plainText(p.ast, p.body)
	}
	if homeParsed.ast != nil {
		rewrite(homeParsed, true)
	}
	for _, p := range parsed {
		rewrite(p, false)
	}
	if privacy != nil {
		rewrite(privacy, false)
	}

	// User assets and built-in assets share assets/. A collision would make
	// the output depend on copy order.
	builtinAssets := map[string]bool{"docs.css": true, "docs.js": true, "mark.svg": true, "search-index.js": true}
	userAssets := []string{}
	if assetsRoot != "" {
		absAssets := filepath.Join(rootAbs, filepath.FromSlash(assetsRoot))
		if info, err := os.Stat(absAssets); err == nil && info.IsDir() {
			err := filepath.WalkDir(absAssets, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(absAssets, p)
				if err != nil {
					return err
				}
				rel = filepath.ToSlash(rel)
				if builtinAssets[rel] {
					addf("asset %s under %s collides with the site's built-in asset", rel, assetsRoot)
					return nil
				}
				if strings.HasPrefix(rel, "../") || rel == ".." {
					return fmt.Errorf("docs site: asset %s escapes %s", p, assetsRoot)
				}
				userAssets = append(userAssets, rel)
				return nil
			})
			if err != nil {
				addf("walk assets: %v", err)
			}
		}
	}

	if len(problems) > 0 {
		errs := make([]error, len(problems))
		for i, problem := range problems {
			errs[i] = errors.New(problem)
		}
		return errors.Join(errs...)
	}

	outDir := opts.OutDir
	if outDir == "" {
		outDir = filepath.Join(rootAbs, "docs", "site-dist")
	}
	outAbs, err := filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("docs site: resolve output: %w", err)
	}
	if outAbs == string(filepath.Separator) || outAbs == rootAbs || strings.HasPrefix(rootAbs+string(filepath.Separator), outAbs+string(filepath.Separator)) {
		return fmt.Errorf("docs site: refusing to write output to %s (it contains the repository)", outAbs)
	}
	if err := prepareOut(outAbs); err != nil {
		return err
	}

	// Copy built-in assets.
	staticFS, err := fs.Sub(content, "static")
	if err != nil {
		return fmt.Errorf("docs site: embedded static files: %w", err)
	}
	err = fs.WalkDir(staticFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(staticFS, p)
		if err != nil {
			return err
		}
		return writeFile(filepath.Join(outAbs, "assets", filepath.FromSlash(p)), data)
	})
	if err != nil {
		return fmt.Errorf("docs site: copy static assets: %w", err)
	}
	// Copy user assets.
	absAssets := filepath.Join(rootAbs, filepath.FromSlash(assetsRoot))
	for _, rel := range userAssets {
		data, err := os.ReadFile(filepath.Join(absAssets, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("docs site: read asset %s: %w", rel, err)
		}
		if err := writeFile(filepath.Join(outAbs, "assets", filepath.FromSlash(rel)), data); err != nil {
			return err
		}
	}

	// Build navigation and the search index.
	nav := make([]navSection, 0, len(m.Sections))
	featured := []navPage{}
	type searchDoc struct {
		Title    string          `json:"title"`
		Section  string          `json:"section"`
		URL      string          `json:"url"`
		Summary  string          `json:"summary"`
		Text     string          `json:"text"`
		Headings []searchHeading `json:"headings,omitempty"`
	}
	index := make([]searchDoc, 0, len(parsed)+1)
	if homeParsed.ast != nil {
		index = append(index, searchDoc{
			Title:    m.Title,
			Section:  "Home",
			URL:      "index.html",
			Summary:  m.Tagline,
			Text:     homeParsed.plain,
			Headings: searchHeadings(tocHeadings(homeParsed.headings)),
		})
	}
	for si := range m.Sections {
		sec := &m.Sections[si]
		ns := navSection{Title: sec.Title, Description: sec.Description, Slug: sec.Slug}
		for pi := range sec.Pages {
			p := &sec.Pages[pi]
			outRel := pageOutRel(sec.Slug, p.Slug)
			np := navPage{Title: p.Title, Summary: p.Summary, OutRel: outRel, SectionTitle: sec.Title, Featured: p.Featured}
			ns.Pages = append(ns.Pages, np)
			if p.Featured {
				featured = append(featured, np)
			}
		}
		nav = append(nav, ns)
	}
	for _, p := range parsed {
		index = append(index, searchDoc{
			Title:    p.spec.Title,
			Section:  p.section.Title,
			URL:      p.outRel,
			Summary:  p.spec.Summary,
			Text:     p.plain,
			Headings: searchHeadings(tocHeadings(p.headings)),
		})
	}
	searchJSON, err := json.Marshal(index)
	if err != nil {
		return fmt.Errorf("docs site: encode search index: %w", err)
	}
	searchScript := append([]byte("window.DOCS_SEARCH = "), searchJSON...)
	searchScript = append(searchScript, []byte(";\n")...)
	if err := writeFile(filepath.Join(outAbs, "assets", "search-index.js"), searchScript); err != nil {
		return err
	}

	// Render templates.
	tmplFS, err := fs.Sub(content, "templates")
	if err != nil {
		return fmt.Errorf("docs site: embedded templates: %w", err)
	}
	tmpl, err := template.New("site").ParseFS(tmplFS, "*.html")
	if err != nil {
		return fmt.Errorf("docs site: parse templates: %w", err)
	}

	pageByOut := map[string]*parsedPage{}
	for _, p := range parsed {
		pageByOut[p.outRel] = p
	}
	ordered := make([]*parsedPage, 0, len(parsed))
	for si := range m.Sections {
		sec := &m.Sections[si]
		for pi := range sec.Pages {
			p := &sec.Pages[pi]
			if bp := pageByOut[pageOutRel(sec.Slug, p.Slug)]; bp != nil {
				ordered = append(ordered, bp)
			}
		}
	}
	prevNext := func(outRel string) (*navLink, *navLink) {
		for i, p := range ordered {
			if p.outRel != outRel {
				continue
			}
			var prev, next *navLink
			if i > 0 {
				prev = &navLink{Title: ordered[i-1].spec.Title, OutRel: ordered[i-1].outRel}
			}
			if i+1 < len(ordered) {
				next = &navLink{Title: ordered[i+1].spec.Title, OutRel: ordered[i+1].outRel}
			}
			return prev, next
		}
		return nil, nil
	}

	base := siteInfo{
		Title:       m.Title,
		Tagline:     m.Tagline,
		Description: m.Description,
		Version:     version,
		RepoURL:     m.RepoURL,
		IssuesURL:   issuesURL(m.RepoURL),
		Branch:      m.Branch,
		SiteURL:     m.SiteURL,
		DemoURL:     m.DemoURL,
	}
	if privacy != nil {
		base.PrivacyRel = privacy.outRel
	}
	// Search engines and link previews get the hosted site's addresses.
	canonical := func(outRel string) string {
		if m.SiteURL == "" {
			return ""
		}
		return canonicalURL(m.SiteURL, outRel)
	}
	assetURL := func(name string) string {
		if name == "" {
			return ""
		}
		return "assets/" + strings.TrimPrefix(path.Clean(name), "/")
	}
	shareImage := assetURL(m.DemoImage)
	pages := ordered
	if privacy != nil {
		pages = append(pages[:len(pages):len(pages)], privacy)
	}
	for _, p := range pages {
		rootPrefix := rootPrefixFor(p.outRel)
		prev, next := prevNext(p.outRel)
		title := p.spec.Title + " · " + m.Title
		desc := p.spec.Summary
		if desc == "" {
			desc = m.Description
		}
		data := pageData{
			Site:        base,
			Root:        rootPrefix,
			Title:       title,
			Description: desc,
			CurrentOut:  p.outRel,
			Canonical:   canonical(p.outRel),
			ShareImage:  shareImage,
			Nav:         withRootNav(nav),
			Page: &pageView{
				Title:        p.spec.Title,
				Summary:      p.spec.Summary,
				OutRel:       p.outRel,
				SectionTitle: p.section.Title,
				Body:         p.html,
			},
			TOC:  tocHeadings(p.headings),
			Prev: prev,
			Next: next,
		}
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, "page.html", data); err != nil {
			return fmt.Errorf("docs site: render %s: %w", p.outRel, err)
		}
		if err := writeFile(filepath.Join(outAbs, filepath.FromSlash(p.outRel)), buf.Bytes()); err != nil {
			return err
		}
	}

	// Home page.
	primary := navLink{}
	secondary := navLink{}
	if len(ordered) > 0 {
		primary = navLink{Title: ordered[0].spec.Title, OutRel: ordered[0].outRel}
		secondary = primary
		for _, p := range ordered {
			if p.slug == "getting-started/first-task" {
				secondary = navLink{Title: p.spec.Title, OutRel: p.outRel}
				break
			}
		}
	}
	homeData := homeData{
		Site:        base,
		Root:        "",
		Title:       m.Title + " — " + m.Tagline,
		Description: m.Description,
		CurrentOut:  "",
		Canonical:   canonical("index.html"),
		ShareImage:  shareImage,
		Nav:         nav,
		Featured:    featured,
		Primary:     primary,
		Secondary:   secondary,
		Home: &homeView{
			Body:         homeParsed.html,
			Install:      m.Install,
			Eyebrow:      m.Eyebrow,
			Requires:     m.Requirements,
			Highlights:   highlights,
			DemoAlt:      m.DemoAlt,
			DemoCaption:  m.DemoCaption,
			VideoURL:     assetURL(m.Video),
			PosterURL:    assetURL(m.VideoPoster),
			VideoLabel:   m.VideoLabel,
			VideoCaption: m.VideoCaption,
		},
	}
	homeData.Home.DemoURL = shareImage
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "home.html", homeData); err != nil {
		return fmt.Errorf("docs site: render index: %w", err)
	}
	if err := writeFile(filepath.Join(outAbs, "index.html"), buf.Bytes()); err != nil {
		return err
	}
	if opts.Hosted == nil {
		return nil
	}
	buf.Reset()
	notFound := pageData{
		Site:        base,
		Root:        "/",
		Title:       "Page not found · " + m.Title,
		Description: "This address has no page.",
		Nav:         nav,
	}
	if err := tmpl.ExecuteTemplate(&buf, "404.html", notFound); err != nil {
		return fmt.Errorf("docs site: render 404: %w", err)
	}
	if err := writeFile(filepath.Join(outAbs, "404.html"), buf.Bytes()); err != nil {
		return err
	}
	return finishHosted(outAbs, m, pages)
}

type parsedPage struct {
	spec     *Page
	section  *Section
	slug     string
	source   string
	outRel   string
	ast      ast.Node
	body     []byte
	headings []heading
	target   *linkTarget
	html     template.HTML
	plain    string
}

type siteInfo struct {
	Title       string
	Tagline     string
	Description string
	Version     string
	RepoURL     string
	IssuesURL   string
	Branch      string
	SiteURL     string
	DemoURL     string
	// PrivacyRel is the hosted site's privacy page; empty in the archive.
	PrivacyRel string
}

type highlightView struct {
	Title  string
	Text   string
	OutRel string
}

type navPage struct {
	Title        string
	Summary      string
	OutRel       string
	SectionTitle string
	Featured     bool
}

type navSection struct {
	Title       string
	Description string
	Slug        string
	Pages       []navPage
}

type navLink struct {
	Title  string
	OutRel string
}

type pageView struct {
	Title        string
	Summary      string
	OutRel       string
	SectionTitle string
	Body         template.HTML
}

type tocHeading struct {
	Level int
	ID    string
	Title string
}

type searchHeading struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type homeView struct {
	Body         template.HTML
	Install      string
	Eyebrow      string
	Requires     string
	Highlights   []highlightView
	DemoURL      string
	DemoAlt      string
	DemoCaption  string
	VideoURL     string
	PosterURL    string
	VideoLabel   string
	VideoCaption string
}

type pageData struct {
	Site        siteInfo
	Root        string
	Title       string
	Description string
	CurrentOut  string
	Canonical   string
	ShareImage  string
	Nav         []navSection
	Page        *pageView
	TOC         []tocHeading
	Prev        *navLink
	Next        *navLink
}

type homeData struct {
	Site        siteInfo
	Root        string
	Title       string
	Description string
	CurrentOut  string
	Canonical   string
	ShareImage  string
	Nav         []navSection
	Featured    []navPage
	Primary     navLink
	Secondary   navLink
	Home        *homeView
}

func parsePage(m Manifest, root, sourceRel, outRel string) (ast.Node, []byte, []heading, []string) {
	source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sourceRel)))
	if err != nil {
		return nil, nil, nil, []string{fmt.Sprintf("%s: %v", sourceRel, err)}
	}
	doc, body := parseMarkdown(source)
	headings := collectHeadings(doc, body)
	seen := map[string]bool{}
	var problems []string
	for _, h := range headings {
		if h.id == "" {
			problems = append(problems, fmt.Sprintf("%s: heading %q has no id", sourceRel, h.title))
			continue
		}
		if seen[h.id] {
			problems = append(problems, fmt.Sprintf("%s: duplicate heading id #%s", sourceRel, h.id))
		}
		seen[h.id] = true
	}
	return doc, body, headings, problems
}

func headingAnchors(headings []heading) map[string]bool {
	out := make(map[string]bool, len(headings))
	for _, h := range headings {
		if h.id != "" {
			out[h.id] = true
		}
	}
	return out
}

func searchHeadings(headings []tocHeading) []searchHeading {
	var out []searchHeading
	for _, h := range headings {
		out = append(out, searchHeading{ID: h.ID, Title: h.Title})
	}
	return out
}

func tocHeadings(headings []heading) []tocHeading {
	var out []tocHeading
	for _, h := range headings {
		if h.level < 2 || h.level > 3 || h.id == "" {
			continue
		}
		out = append(out, tocHeading{Level: h.level, ID: h.id, Title: h.title})
	}
	return out
}

// plainText flattens a document's readable text for search. Blocks get a space
// boundary so words from adjacent blocks do not run together.
func plainText(doc ast.Node, source []byte) string {
	var b strings.Builder
	sep := func() {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
	}
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if node.Type() == ast.TypeBlock {
				sep()
			}
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Text:
			b.Write(n.Segment.Value(source))
			if n.SoftLineBreak() || n.HardLineBreak() {
				sep()
			}
		case *ast.String:
			b.Write(n.Value)
		case *ast.AutoLink:
			b.Write(n.Label(source))
		case *ast.FencedCodeBlock:
			for i := 0; i < n.Lines().Len(); i++ {
				seg := n.Lines().At(i)
				b.Write(seg.Value(source))
				sep()
			}
		case *ast.CodeBlock:
			for i := 0; i < n.Lines().Len(); i++ {
				seg := n.Lines().At(i)
				b.Write(seg.Value(source))
				sep()
			}
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

func repoRel(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return "", false
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

// pageOutRel is a page's output path relative to the site root. A page named
// index is the section's landing page, at <section>/index.html.
func pageOutRel(sectionSlug, pageSlug string) string {
	if pageSlug == "index" {
		return path.Join(sectionSlug, "index.html")
	}
	return path.Join(sectionSlug, pageSlug, "index.html")
}

func withRootNav(nav []navSection) []navSection {
	return nav
}

func rootPrefixFor(outRel string) string {
	dir := path.Dir(outRel)
	if dir == "." {
		return ""
	}
	return strings.Repeat("../", strings.Count(dir, "/")+1)
}

func prepareOut(outAbs string) error {
	if err := os.RemoveAll(outAbs); err != nil {
		return fmt.Errorf("docs site: clear output: %w", err)
	}
	if err := os.MkdirAll(outAbs, 0o755); err != nil {
		return fmt.Errorf("docs site: create output: %w", err)
	}
	return nil
}

func writeFile(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return fmt.Errorf("docs site: write %s: %w", name, err)
	}
	if err := os.WriteFile(name, data, 0o644); err != nil {
		return fmt.Errorf("docs site: write %s: %w", name, err)
	}
	return nil
}
