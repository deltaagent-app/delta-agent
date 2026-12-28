package store

import (
	"context"
	"html"
	"regexp"
	"strings"
	"time"
)

// Library kinds stored in library_fts.kind.
const (
	LibraryArtifact = "artifact"
	LibrarySkill    = "skill"
	LibraryMemory   = "memory"
)

// maxArtifactSearchText caps the visible text indexed for one artifact. A
// long report is still found by its opening pages; the cap keeps one huge
// document from dominating the index.
const maxArtifactSearchText = 256 << 10

// LibraryHit is one matching artifact, skill or memory.
type LibraryHit struct {
	Kind    string
	ID      string
	Title   string
	Snippet string
	// Type is the artifact type (html, doc, slides, …); empty for skills and
	// memories. Category is the memory category; empty otherwise.
	Type      string
	Category  string
	UpdatedAt time.Time
}

var (
	htmlDropBlocks = regexp.MustCompile(`(?is)<(script|style|template|svg|noscript)\b[^>]*>.*?</(script|style|template|svg|noscript)\s*>|<!--.*?-->`)
	htmlTags       = regexp.MustCompile(`(?s)<[^>]*>`)
	htmlSpace      = regexp.MustCompile(`\s+`)
)

// artifactSearchText reduces an artifact's HTML to the text a reader sees:
// scripts, styles, SVG and comments are dropped, tags become spaces and
// entities are decoded. Markup and inline CSS would otherwise match words such
// as "table" or "color" in every artifact.
func artifactSearchText(doc string) string {
	if doc == "" {
		return ""
	}
	text := htmlDropBlocks.ReplaceAllString(doc, " ")
	text = htmlTags.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	text = strings.TrimSpace(htmlSpace.ReplaceAllString(text, " "))
	if len(text) > maxArtifactSearchText {
		text = text[:maxArtifactSearchText]
	}
	return text
}

// htmlBlockTags are the elements that start a new line of visible text.
var htmlBlockTags = regexp.MustCompile(`(?i)<(?:/?(?:address|article|aside|blockquote|br|caption|dd|details|dialog|div|dl|dt|fieldset|figcaption|figure|footer|form|h[1-6]|header|hr|legend|li|main|nav|ol|option|p|pre|section|summary|table|tbody|td|tfoot|th|thead|title|tr|ul))\b[^>]*>`)

// ArtifactVisibleText is the text a reader sees in an artifact, one block
// per line, for the text diff between two versions. It drops what
// artifactSearchText drops (scripts, styles, SVG, comments), breaks lines at
// block elements, removes inline tags, decodes entities and collapses the
// spaces inside each line. Blank lines are left out.
func ArtifactVisibleText(doc string) string {
	if doc == "" {
		return ""
	}
	text := htmlDropBlocks.ReplaceAllString(doc, "\n")
	text = htmlBlockTags.ReplaceAllString(text, "\n")
	text = htmlTags.ReplaceAllString(text, "")
	text = html.UnescapeString(text)
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, line := range lines {
		line = strings.TrimSpace(htmlSpace.ReplaceAllString(line, " "))
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// indexArtifact replaces one artifact's search row. Image artifacts are found
// by their title and description.
func indexArtifact(ctx context.Context, ex sqlExecer, id, title, description, doc string) error {
	if _, err := ex.ExecContext(ctx,
		`DELETE FROM library_fts WHERE kind = 'artifact' AND id = ?`, id); err != nil {
		return wrapID("index artifact", id, err)
	}
	body := strings.TrimSpace(description + "\n" + artifactSearchText(doc))
	if _, err := ex.ExecContext(ctx,
		`INSERT INTO library_fts(kind, id, title, body) VALUES ('artifact', ?, ?, ?)`,
		id, title, body); err != nil {
		return wrapID("index artifact", id, err)
	}
	return nil
}

// indexMissingArtifacts adds a search row for every artifact without one. It
// runs when the store opens, which backfills artifacts written before the
// library index existed (or restored from an older backup).
func (s *Store) indexMissingArtifacts(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, description, html FROM artifact
		WHERE id NOT IN (SELECT id FROM library_fts WHERE kind = 'artifact')`)
	if err != nil {
		return wrap("index missing artifacts", err)
	}
	type pending struct{ id, title, description, doc string }
	var todo []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.title, &p.description, &p.doc); err != nil {
			_ = rows.Close()
			return wrap("index missing artifacts", err)
		}
		todo = append(todo, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return wrap("index missing artifacts", err)
	}
	// Close before writing: the store has exactly one connection.
	if err := rows.Close(); err != nil {
		return wrap("index missing artifacts", err)
	}
	for _, p := range todo {
		if err := indexArtifact(ctx, s.db, p.id, p.title, p.description, p.doc); err != nil {
			return err
		}
	}
	return nil
}

// SearchLibrary matches artifacts, skills and memories with FTS5, scoped to
// one project when projectID is non-empty. Archived skills and memories are
// left out. It returns at most limit hits per kind, best match first.
func (s *Store) SearchLibrary(ctx context.Context, projectID, query string, limit int) (map[string][]LibraryHit, error) {
	out := map[string][]LibraryHit{
		LibraryArtifact: {}, LibrarySkill: {}, LibraryMemory: {},
	}
	match := ftsQuery(query)
	if match == "" {
		return out, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	queries := []struct {
		kind  string
		sql   string
		scope string
	}{
		{LibraryArtifact, `
			SELECT a.id, a.title, a.type, '', a.updated_at,
			       snippet(library_fts, 3, '', '', '…', 20)
			FROM library_fts JOIN artifact a ON a.id = library_fts.id
			WHERE library_fts MATCH ? AND library_fts.kind = 'artifact'`, `a.project_id`},
		{LibrarySkill, `
			SELECT k.id, k.name, '', '', k.updated_at,
			       snippet(library_fts, 3, '', '', '…', 20)
			FROM library_fts JOIN skill k ON k.id = library_fts.id
			WHERE library_fts MATCH ? AND library_fts.kind = 'skill' AND k.archived = 0`, `k.project_id`},
		{LibraryMemory, `
			SELECT m.id, substr(m.content, 1, 160), '', m.category, m.updated_at,
			       snippet(library_fts, 3, '', '', '…', 20)
			FROM library_fts JOIN memory m ON m.id = library_fts.id
			WHERE library_fts MATCH ? AND library_fts.kind = 'memory' AND m.archived = 0`, `m.project_id`},
	}
	for _, q := range queries {
		stmt := q.sql
		args := []any{match}
		if projectID != "" {
			stmt += ` AND ` + q.scope + ` = ?`
			args = append(args, projectID)
		}
		stmt += ` ORDER BY bm25(library_fts, 0, 0, 4, 1) LIMIT ?`
		args = append(args, limit)
		hits, err := s.scanLibraryHits(ctx, q.kind, stmt, args)
		if err != nil {
			return out, err
		}
		out[q.kind] = hits
	}
	return out, nil
}

func (s *Store) scanLibraryHits(ctx context.Context, kind, stmt string, args []any) ([]LibraryHit, error) {
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, wrap("search "+kind+"s", err)
	}
	defer rows.Close()
	hits := []LibraryHit{}
	for rows.Next() {
		h := LibraryHit{Kind: kind}
		var updated int64
		if err := rows.Scan(&h.ID, &h.Title, &h.Type, &h.Category, &updated, &h.Snippet); err != nil {
			return nil, wrap("search "+kind+"s", err)
		}
		h.UpdatedAt = fromMillis(updated)
		h.Title = strings.TrimSpace(htmlSpace.ReplaceAllString(h.Title, " "))
		h.Snippet = strings.TrimSpace(htmlSpace.ReplaceAllString(h.Snippet, " "))
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("search "+kind+"s", err)
	}
	return hits, nil
}
