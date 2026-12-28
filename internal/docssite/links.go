package docssite

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark/ast"
)

type linkTarget struct {
	slug    string
	outRel  string
	source  string
	anchors map[string]bool
}

type linkRewriter struct {
	root       string
	sourceRel  string
	current    *linkTarget
	targets    map[string]*linkTarget
	assetsRoot string
	repoURL    string
	branch     string
	usedAssets map[string]bool
	problems   *[]string
}

func (r *linkRewriter) addf(format string, args ...any) {
	*r.problems = append(*r.problems, fmt.Sprintf("docs site: %s: %s", r.sourceRel, fmt.Sprintf(format, args...)))
}

// rewrite walks links and images in one parsed document. A manifest source
// becomes its site URL (relative so the archive works from file://), an asset
// under the assets directory becomes an output asset URL, and any other
// existing repository file becomes a link to the repository. Anchors on site
// pages are checked against the target's heading IDs.
func (r *linkRewriter) rewrite(doc ast.Node, source []byte) {
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link:
			r.rewriteDest(n, source, &n.Destination, false)
		case *ast.Image:
			r.rewriteDest(n, source, &n.Destination, true)
		}
		return ast.WalkContinue, nil
	})
}

func (r *linkRewriter) rewriteDest(node ast.Node, source []byte, destPtr *[]byte, image bool) {
	dest := string(*destPtr)
	if dest == "" {
		r.addf("empty link destination")
		return
	}
	u, err := url.Parse(dest)
	if err != nil {
		r.addf("invalid link %q: %v", dest, err)
		return
	}
	// External links (http, https, mailto, ...) and protocol-relative URLs are
	// left as written.
	if u.Scheme != "" || strings.HasPrefix(dest, "//") {
		return
	}

	// A same-page anchor needs no path resolution.
	if u.Path == "" && u.RawPath == "" {
		if u.Fragment == "" {
			r.addf("link %q names no target", dest)
			return
		}
		if !r.current.anchors[u.Fragment] {
			r.addf("link %q: no heading #%s on this page", dest, u.Fragment)
			return
		}
		return
	}

	rel, ok := r.resolve(u.Path)
	if !ok {
		return
	}
	fragment := u.Fragment

	if target, ok := r.targets[rel]; ok {
		if image {
			r.addf("image %q points at a documentation page, not an asset", dest)
			return
		}
		if fragment != "" && !target.anchors[fragment] {
			r.addf("link %q: no heading #%s in %s", dest, fragment, showTarget(target, rel))
			return
		}
		out := r.relativeURL(target.outRel)
		if target == r.current && fragment != "" {
			out = ""
		}
		if fragment != "" {
			out += "#" + fragment
		} else if out == "" {
			out = path.Base(r.current.outRel)
		}
		if u.RawQuery != "" {
			out += "?" + u.RawQuery
		}
		*destPtr = []byte(out)
		return
	}

	if r.isAsset(rel) {
		if info, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(rel))); err != nil || info.IsDir() {
			r.addf("link %q: asset %s does not exist", dest, rel)
			return
		}
		r.usedAssets[rel] = true
		assetRel := strings.TrimPrefix(rel, r.assetsRoot)
		assetRel = strings.TrimPrefix(assetRel, "/")
		out := r.relativeURL(path.Join("assets", assetRel))
		if fragment != "" {
			out += "#" + fragment
		}
		*destPtr = []byte(out)
		return
	}

	// Any other repository path: link to the repository when manifest gives
	// one. Validate the path exists so a typo is caught at build time.
	info, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(rel)))
	if err != nil {
		r.addf("broken link %q: %s does not exist", dest, rel)
		return
	}
	if r.repoURL == "" {
		r.addf("link %q: %s is not a documentation page and manifest has no repo_url", dest, rel)
		return
	}
	if image {
		r.addf("image %q must live under %s", dest, r.assetsRoot)
		return
	}
	kind := "blob"
	trailing := ""
	if info.IsDir() {
		kind = "tree"
		trailing = "/"
	}
	escaped := make([]string, 0)
	for _, part := range strings.Split(rel, "/") {
		escaped = append(escaped, url.PathEscape(part))
	}
	out := strings.TrimRight(r.repoURL, "/") + repoPathPrefix(r.repoURL) + kind + "/" + r.branch + "/" + strings.Join(escaped, "/") + trailing
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if fragment != "" {
		out += "#" + fragment
	}
	*destPtr = []byte(out)
}

// repoPathPrefix is what stands between a repository's address and "blob",
// "tree" or "issues": GitLab has "/-/" there, GitHub only a slash. Any other
// host is taken to be a GitLab server.
func repoPathPrefix(repoURL string) string {
	if u, err := url.Parse(repoURL); err == nil && strings.EqualFold(u.Hostname(), "github.com") {
		return "/"
	}
	return "/-/"
}

// issuesURL is the repository's issue list, or "" without a repository.
func issuesURL(repoURL string) string {
	if repoURL == "" {
		return ""
	}
	return strings.TrimRight(repoURL, "/") + repoPathPrefix(repoURL) + "issues"
}

func (r *linkRewriter) resolve(raw string) (string, bool) {
	// Raw path from url.Parse is decoded. Leading slash means repository root
	// for hand-written links in the docs; otherwise resolve against the
	// source document's folder.
	var rel string
	if strings.HasPrefix(raw, "/") {
		rel = path.Clean(strings.TrimPrefix(raw, "/"))
	} else {
		rel = path.Clean(path.Join(path.Dir(r.sourceRel), raw))
	}
	if rel == "." || rel == "" {
		rel = path.Dir(r.sourceRel)
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		r.addf("link %q points outside the repository", raw)
		return "", false
	}
	return rel, true
}

func (r *linkRewriter) isAsset(rel string) bool {
	root := strings.Trim(r.assetsRoot, "/")
	if root == "" {
		return false
	}
	return rel == root || strings.HasPrefix(rel, root+"/")
}

// relativeURL returns the href from the current page's output directory to
// another output path (both slash-separated, relative to the site root).
func (r *linkRewriter) relativeURL(targetOut string) string {
	return relativePath(path.Dir(r.current.outRel), targetOut)
}

// relativePath is path.Rel for slash-separated site paths (net/url's path
// package has no Rel).
func relativePath(fromDir, target string) string {
	from := splitPath(fromDir)
	to := splitPath(target)
	common := 0
	for common < len(from) && common < len(to) && from[common] == to[common] {
		common++
	}
	parts := make([]string, 0, len(from)-common+len(to)-common)
	for i := common; i < len(from); i++ {
		parts = append(parts, "..")
	}
	parts = append(parts, to[common:]...)
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

func splitPath(p string) []string {
	p = path.Clean(p)
	if p == "." || p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func showTarget(target *linkTarget, rel string) string {
	if target.slug != "" {
		return target.slug
	}
	return rel
}
