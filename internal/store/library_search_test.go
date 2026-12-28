package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func libraryIDs(hits []LibraryHit) []string {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.ID)
	}
	return ids
}

func TestArtifactSearchTextDropsMarkup(t *testing.T) {
	doc := `<!doctype html><html><head><style>table { color: red }</style>
<script>const secret = "zebra";</script></head>
<body><h1>Quarterly &amp; plan</h1><!-- hidden note --><p>Ship the <b>gateway</b>.</p>
<svg><text>chart label</text></svg></body></html>`
	got := artifactSearchText(doc)
	if got != "Quarterly & plan Ship the gateway ." {
		t.Fatalf("artifactSearchText = %q", got)
	}
}

func TestSearchLibraryKindsScopeAndSync(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	for _, p := range []model.Project{
		{ID: "prj_a", Name: "A", Path: "/a"},
		{ID: "prj_b", Name: "B", Path: "/b"},
	} {
		if _, err := s.CreateProject(ctx, p); err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
	}

	art, err := s.CreateArtifact(ctx, model.Artifact{
		ID: "art_1", ProjectID: "prj_a", Type: "doc", Title: "Gateway rollout",
		HTML: `<style>.table{color:red}</style><p>The pelican migration starts Monday.</p>`,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	if _, err := s.CreateArtifact(ctx, model.Artifact{
		ID: "art_2", ProjectID: "prj_b", Type: "doc", Title: "Other project",
		HTML: `<p>pelican elsewhere</p>`,
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	skill, err := s.CreateSkill(ctx, model.Skill{
		ID: "skl_1", ProjectID: "prj_a", Name: "Pelican release",
		Description: "How to cut a release", Instructions: "Run make verify first.",
	})
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	if _, err := s.CreateMemory(ctx, model.Memory{
		ID: "mem_1", ProjectID: "prj_a", Content: "The pelican cache lives in /var/cache.",
		Category: "project", Importance: 3, Scope: "global", Source: "user",
	}); err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}

	got, err := s.SearchLibrary(ctx, "prj_a", "pelican", 10)
	if err != nil {
		t.Fatalf("SearchLibrary: %v", err)
	}
	if ids := libraryIDs(got[LibraryArtifact]); len(ids) != 1 || ids[0] != "art_1" {
		t.Fatalf("artifacts = %v, want [art_1] (scoped to prj_a)", ids)
	}
	if hit := got[LibraryArtifact][0]; hit.Title != "Gateway rollout" || hit.Type != "doc" ||
		!strings.Contains(hit.Snippet, "pelican") || strings.Contains(hit.Snippet, "color") {
		t.Fatalf("artifact hit = %+v", hit)
	}
	if ids := libraryIDs(got[LibrarySkill]); len(ids) != 1 || ids[0] != "skl_1" {
		t.Fatalf("skills = %v", ids)
	}
	if hits := got[LibraryMemory]; len(hits) != 1 || hits[0].ID != "mem_1" ||
		!strings.HasPrefix(hits[0].Title, "The pelican cache") || hits[0].Category != "project" {
		t.Fatalf("memories = %+v", hits)
	}

	// Markup and CSS are not indexed.
	got, err = s.SearchLibrary(ctx, "prj_a", "color", 10)
	if err != nil {
		t.Fatalf("SearchLibrary: %v", err)
	}
	if len(got[LibraryArtifact]) != 0 {
		t.Fatalf("CSS matched an artifact: %+v", got[LibraryArtifact])
	}

	// Every project when no scope is given.
	got, _ = s.SearchLibrary(ctx, "", "pelican", 10)
	if n := len(got[LibraryArtifact]); n != 2 {
		t.Fatalf("unscoped artifacts = %d, want 2", n)
	}

	// Updates replace the row; archived rows drop out; deletes remove them.
	art.HTML = "<p>albatross</p>"
	if _, err := s.UpdateArtifact(ctx, *art); err != nil {
		t.Fatalf("UpdateArtifact: %v", err)
	}
	skill.Archived = true
	if _, err := s.UpdateSkill(ctx, *skill); err != nil {
		t.Fatalf("UpdateSkill: %v", err)
	}
	if err := s.DeleteMemory(ctx, "mem_1"); err != nil {
		t.Fatalf("DeleteMemory: %v", err)
	}
	got, _ = s.SearchLibrary(ctx, "prj_a", "pelican", 10)
	for kind, hits := range got {
		if len(hits) != 0 {
			t.Fatalf("%s still matches after update/archive/delete: %+v", kind, hits)
		}
	}
	got, _ = s.SearchLibrary(ctx, "prj_a", "albat", 10)
	if ids := libraryIDs(got[LibraryArtifact]); len(ids) != 1 || ids[0] != "art_1" {
		t.Fatalf("prefix match after update = %v", ids)
	}
	if err := s.DeleteArtifact(ctx, "art_1"); err != nil {
		t.Fatalf("DeleteArtifact: %v", err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM library_fts WHERE kind = 'artifact' AND id = 'art_1'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("deleted artifact left %d search rows", rows)
	}
}

func TestOpenIndexesArtifactsMissingFromLibrary(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "delta-agent.db")
	writeTestStore(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.CreateArtifact(ctx, model.Artifact{
		ID: "art_old", Type: "html", Title: "Old page", HTML: "<p>heron</p>",
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	// Simulate an artifact written before the index existed.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM library_fts WHERE kind = 'artifact'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	got, err := s.SearchLibrary(ctx, "", "heron", 10)
	if err != nil {
		t.Fatalf("SearchLibrary: %v", err)
	}
	if ids := libraryIDs(got[LibraryArtifact]); len(ids) != 1 || ids[0] != "art_old" {
		t.Fatalf("backfilled artifacts = %v", ids)
	}
}
