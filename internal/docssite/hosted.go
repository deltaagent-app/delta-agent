package docssite

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Hosted holds what only the site on its own domain needs: who runs it. The
// details come from the build's environment, because the published tree holds
// no personal data. An empty one leaves PlaceholderMark on the page, which
// scripts/site.sh refuses to deploy.
type Hosted struct {
	OperatorName    string
	OperatorAddress string
	ContactEmail    string
}

// PlaceholderMark starts every detail that still has to be filled in.
const PlaceholderMark = "[TO FILL IN:"

const privacyOutRel = "site-privacy/index.html"

// hostedPrivacyPage reads the hosted site's privacy page with the operator's
// details filled in.
func hostedPrivacyPage(m Manifest, root string, h Hosted) (*parsedPage, []string) {
	src, ok := repoRel(m.HostedPrivacy)
	if !ok {
		return nil, []string{fmt.Sprintf("hosted_privacy %q must be a repository-relative path", m.HostedPrivacy)}
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(src)))
	if err != nil {
		return nil, []string{fmt.Sprintf("hosted_privacy: %v", err)}
	}
	text := string(raw)
	for _, detail := range []struct{ token, value, label string }{
		{"{{operator_name}}", h.OperatorName, "name of the person or company"},
		{"{{operator_address}}", h.OperatorAddress, "postal address"},
		{"{{contact_email}}", h.ContactEmail, "contact email address"},
	} {
		value := strings.Join(strings.Fields(detail.value), " ")
		if value == "" {
			value = PlaceholderMark + " " + detail.label + "]"
		}
		if !strings.Contains(text, detail.token) {
			return nil, []string{fmt.Sprintf("%s lacks %s", src, detail.token)}
		}
		text = strings.ReplaceAll(text, detail.token, value)
	}
	doc, body := parseMarkdown([]byte(text))
	headings := collectHeadings(doc, body)
	return &parsedPage{
		spec: &Page{
			Slug:    "site-privacy",
			Title:   "Privacy and contact",
			Summary: "Who runs this website, and what it and its host process when you visit.",
		},
		section:  &Section{Title: "This website"},
		slug:     "site-privacy",
		source:   src,
		outRel:   privacyOutRel,
		ast:      doc,
		body:     body,
		headings: headings,
		target:   &linkTarget{slug: "site-privacy", outRel: privacyOutRel, source: src, anchors: headingAnchors(headings)},
	}, nil
}

var (
	// A link to one of the site's own index files. The host redirects
	// /page/index.html to /page/ in two steps; the archive needs the file
	// name, since it opens from disk.
	indexLink = regexp.MustCompile(`href="((?:[^":?#]*/)?)index\.html((?:#[^"]*)?)"`)
	indexURL  = regexp.MustCompile(`"url":"((?:[^"]*/)?)index\.html"`)

	inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)
)

func canonicalURL(siteURL, outRel string) string {
	return siteURL + "/" + strings.TrimSuffix(outRel, "index.html")
}

// finishHosted turns a rendered site into the one its host serves: clean
// links, a sitemap, robots.txt, and Cloudflare's _headers and _redirects.
func finishHosted(out string, m Manifest, pages []*parsedPage) error {
	scripts := map[string]bool{}
	var policy []string
	err := filepath.WalkDir(out, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(name) != ".html" {
			return err
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		for _, match := range inlineScript.FindAllSubmatch(data, -1) {
			sum := sha256.Sum256(match[1])
			hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
			if !scripts[hash] {
				scripts[hash] = true
				policy = append(policy, hash)
			}
		}
		clean := indexLink.ReplaceAllFunc(data, func(link []byte) []byte {
			parts := indexLink.FindSubmatch(link)
			dir := string(parts[1])
			if dir == "" {
				dir = "./"
			}
			return []byte(`href="` + dir + string(parts[2]) + `"`)
		})
		return writeFile(name, clean)
	})
	if err != nil {
		return fmt.Errorf("docs site: finish hosted pages: %w", err)
	}

	searchPath := filepath.Join(out, "assets", "search-index.js")
	search, err := os.ReadFile(searchPath)
	if err != nil {
		return fmt.Errorf("docs site: read search index: %w", err)
	}
	if err := writeFile(searchPath, indexURL.ReplaceAll(search, []byte(`"url":"$1"`))); err != nil {
		return err
	}

	var sitemap strings.Builder
	sitemap.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n")
	fmt.Fprintf(&sitemap, "  <url><loc>%s/</loc></url>\n", m.SiteURL)
	for _, p := range pages {
		fmt.Fprintf(&sitemap, "  <url><loc>%s</loc></url>\n", canonicalURL(m.SiteURL, p.outRel))
	}
	sitemap.WriteString("</urlset>\n")

	headers := `/*
  Content-Security-Policy: default-src 'none'; script-src 'self' ` + strings.Join(policy, " ") + `; style-src 'self' 'unsafe-inline'; img-src 'self' data:; media-src 'self' blob:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'
  X-Content-Type-Options: nosniff
  Referrer-Policy: no-referrer
  Permissions-Policy: camera=(), geolocation=(), microphone=()
`
	// The documentation has no page at /docs or /demo; both are addresses
	// people guess.
	demo := m.DemoURL + "/"
	if _, err := url.Parse(demo); err != nil {
		return fmt.Errorf("docs site: demo_url: %w", err)
	}
	redirects := "/docs /#documentation 302\n/docs/* /:splat 302\n/demo " + demo + " 302\n/demo/* " + demo + ":splat 302\n"
	for name, text := range map[string]string{
		"sitemap.xml": sitemap.String(),
		"robots.txt":  "User-agent: *\nAllow: /\n\nSitemap: " + m.SiteURL + "/sitemap.xml\n",
		"_headers":    headers,
		"_redirects":  redirects,
	} {
		if err := writeFile(filepath.Join(out, name), []byte(text)); err != nil {
			return err
		}
	}
	return nil
}
