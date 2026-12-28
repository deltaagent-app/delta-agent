package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func countRevisions(t *testing.T, st *Store, artifactID string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM artifact_revision WHERE artifact_id = ?`, artifactID).Scan(&n); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	return n
}

func TestUpdateArtifactKeepsRevisions(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, TaskID: "tsk_1", RunID: "run_1", Key: "plan",
		Type: model.ArtifactTypeDoc, Title: "Plan", Description: "First cut",
		HTML: "<p>one</p>", CreatedBy: model.ArtifactByAgent, CreatedAt: created,
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.VersionBy != model.ArtifactByAgent || a.VersionTaskID != "tsk_1" ||
		a.VersionRunID != "run_1" || !a.VersionAt.Equal(created) {
		t.Fatalf("first version author = %+v", a)
	}

	// A human edit of the body: v1 moves into the history with its author.
	edited := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	next := *a
	next.HTML, next.Version, next.UpdatedAt = "<p>two</p>", 2, edited
	next.VersionBy, next.VersionTaskID, next.VersionRunID = model.ArtifactByUser, "", ""
	next.VersionAt = edited
	v2, err := st.UpdateArtifact(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != 2 || v2.VersionBy != model.ArtifactByUser || v2.VersionTaskID != "" ||
		!v2.VersionAt.Equal(edited) {
		t.Fatalf("v2 = %+v", v2)
	}
	if n := countRevisions(t, st, a.ID); n != 1 {
		t.Fatalf("revisions after body edit = %d, want 1", n)
	}

	// A rename alone stays v2 and keeps its author, whatever the input says.
	rename := *v2
	rename.Title, rename.VersionBy, rename.VersionTaskID = "Plan (final)", model.ArtifactByAgent, "tsk_other"
	renamed, err := st.UpdateArtifact(ctx, rename)
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Version != 2 || renamed.Title != "Plan (final)" ||
		renamed.VersionBy != model.ArtifactByUser || renamed.VersionTaskID != "" {
		t.Fatalf("renamed = %+v", renamed)
	}
	if n := countRevisions(t, st, a.ID); n != 1 {
		t.Fatalf("revisions after rename = %d, want 1", n)
	}

	// A body change that forgets to raise the version still gets one.
	silent := *renamed
	silent.HTML = "<p>three</p>"
	v3, err := st.UpdateArtifact(ctx, silent)
	if err != nil {
		t.Fatal(err)
	}
	if v3.Version != 3 || countRevisions(t, st, a.ID) != 2 {
		t.Fatalf("silent body change = v%d with %d revisions", v3.Version, countRevisions(t, st, a.ID))
	}

	versions, err := st.ListArtifactVersions(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 {
		t.Fatalf("versions = %+v", versions)
	}
	if !versions[0].Current || versions[0].Version != 3 || versions[0].SizeBytes != len("<p>three</p>") {
		t.Fatalf("current entry = %+v", versions[0])
	}
	// v2's revision is its last state: renamed, made by the human.
	if v := versions[1]; v.Current || v.Version != 2 || v.Title != "Plan (final)" ||
		v.CreatedBy != model.ArtifactByUser || !v.CreatedAt.Equal(edited) || v.ReplacedAt.IsZero() {
		t.Fatalf("v2 entry = %+v", v)
	}
	if v := versions[2]; v.Version != 1 || v.Title != "Plan" || v.CreatedBy != model.ArtifactByAgent ||
		v.TaskID != "tsk_1" || v.RunID != "run_1" || !v.CreatedAt.Equal(created) || !v.ReplacedAt.Equal(edited) {
		t.Fatalf("v1 entry = %+v", v)
	}

	rev, err := st.GetArtifactRevision(ctx, a.ID, 1)
	if err != nil || rev.HTML != "<p>one</p>" || rev.Description != "First cut" || rev.ArtifactID != a.ID {
		t.Fatalf("v1 = %+v, %v", rev, err)
	}
	cur, err := st.GetArtifactRevision(ctx, a.ID, 3)
	if err != nil || !cur.Current || cur.HTML != "<p>three</p>" {
		t.Fatalf("current as revision = %+v, %v", cur, err)
	}
	if _, err := st.GetArtifactRevision(ctx, a.ID, 9); !errors.Is(err, ErrRevisionNotFound) {
		t.Fatalf("unknown version = %v", err)
	}
	if _, err := st.GetArtifactRevision(ctx, "art_missing", 1); !errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrRevisionNotFound) {
		t.Fatalf("missing artifact = %v", err)
	}
	if _, err := st.ListArtifactVersions(ctx, "art_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing artifact versions = %v", err)
	}

	// Deleting the artifact deletes its history.
	if err := st.DeleteArtifact(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if n := countRevisions(t, st, a.ID); n != 0 {
		t.Fatalf("revisions after delete = %d", n)
	}
}

func TestArtifactRevisionsPruneByCount(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	a, err := st.CreateArtifact(ctx, model.Artifact{Type: "html", Title: "Page", HTML: "<p>v1</p>"})
	if err != nil {
		t.Fatal(err)
	}
	total := MaxArtifactRevisions + 6
	for v := 2; v <= total; v++ {
		a.HTML, a.Version = fmt.Sprintf("<p>v%d</p>", v), v
		if a, err = st.UpdateArtifact(ctx, *a); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := st.ListArtifactVersions(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != MaxArtifactRevisions+1 {
		t.Fatalf("versions = %d, want %d", len(versions), MaxArtifactRevisions+1)
	}
	oldest := versions[len(versions)-1].Version
	if versions[0].Version != total || oldest != total-MaxArtifactRevisions {
		t.Fatalf("kept v%d..v%d", oldest, versions[0].Version)
	}
	if _, err := st.GetArtifactRevision(ctx, a.ID, 1); !errors.Is(err, ErrRevisionNotFound) {
		t.Fatalf("pruned v1 = %v", err)
	}
}

func TestArtifactRevisionsPruneByBytesAndKeepImages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if st.maxRevisionBytes != MaxArtifactRevisionBytes {
		t.Fatalf("opened store budget = %d, want %d", st.maxRevisionBytes, MaxArtifactRevisionBytes)
	}
	// The budget is scaled down 1024 times from MaxArtifactRevisionBytes:
	// filling the real 32 MiB wrote over 50 MiB of images, which took tens of
	// seconds under -race.
	st.maxRevisionBytes = 32 << 10
	const size = 7 << 10 // four fit in the budget, five do not
	image := func(fill byte) []byte { return bytes.Repeat([]byte{fill}, size) }
	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, Type: model.ArtifactTypeImage, Title: "Shot",
		MIME: "image/png", Data: image('a'),
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 6; i++ {
		a.Data, a.Version = image(byte('a'+i)), a.Version+1
		if a, err = st.UpdateArtifact(ctx, *a); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := st.ListArtifactVersions(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	// v7 is current; v3..v6 are 28 KiB of history, v1 and v2 were pruned.
	if len(versions) != 5 || versions[0].Version != 7 || versions[4].Version != 3 {
		t.Fatalf("versions = %+v", versionNumbers(versions))
	}
	if versions[1].MIME != "image/png" || versions[1].SizeBytes != size || versions[1].Type != model.ArtifactTypeImage {
		t.Fatalf("image revision = %+v", versions[1])
	}
	rev, err := st.GetArtifactRevision(ctx, a.ID, 3)
	if err != nil || len(rev.Data) != size || rev.Data[0] != 'c' || rev.HTML != "" {
		t.Fatalf("v3 bytes = %d, %v", len(rev.Data), err)
	}

	// The export carries every kept revision with its bytes.
	exp, err := st.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(exp.ArtifactRevisions) != 4 {
		t.Fatalf("exported revisions = %d", len(exp.ArtifactRevisions))
	}
	first := exp.ArtifactRevisions[0]
	if first.ArtifactID != a.ID || first.Version != 3 || len(first.ImageData) != size {
		t.Fatalf("first exported revision = v%d (%d bytes)", first.Version, len(first.ImageData))
	}

	// Deleting the project deletes the artifact and its history.
	if err := st.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	if n := countRevisions(t, st, a.ID); n != 0 {
		t.Fatalf("revisions after project delete = %d", n)
	}
}

func TestArtifactRevisionsReindexSearch(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, Type: "doc", Title: "Plan", HTML: "<p>marmalade</p>",
	})
	if err != nil {
		t.Fatal(err)
	}
	a.HTML, a.Version = "<p>porridge</p>", 2
	if _, err := st.UpdateArtifact(ctx, *a); err != nil {
		t.Fatal(err)
	}
	hits := func(q string) int {
		res, err := st.SearchLibrary(ctx, project.ID, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(res[LibraryArtifact])
	}
	// Only the current version is searchable; history is not indexed.
	if hits("marmalade") != 0 || hits("porridge") != 1 {
		t.Fatalf("search after update: marmalade %d, porridge %d", hits("marmalade"), hits("porridge"))
	}
}

func TestMigration0027BackfillsVersionAuthors(t *testing.T) {
	path := t.TempDir() + "/v26.db"
	raw := openSchema(t, path, 26)
	created, updated := int64(1_700_000_000_000), int64(1_700_000_500_000)
	for _, row := range []struct {
		id, by, task, run string
		version           int
	}{
		{"art_v1", "agent", "tsk_a", "run_a", 1},
		{"art_agent", "user", "", "", 3},
		{"art_human", "agent", "tsk_b", "run_b", 2},
	} {
		if _, err := raw.Exec(`INSERT INTO artifact (id, task_id, run_id, type, title,
			html, version, created_by, created_at, updated_at)
			VALUES (?, ?, ?, 'html', 'T', '<p>x</p>', ?, ?, ?, ?)`,
			row.id, nullString(row.task), nullString(row.run), row.version, row.by,
			created, updated); err != nil {
			t.Fatal(err)
		}
	}
	// art_agent's v3 was published by an agent task; v2 by another.
	for _, ev := range []struct {
		task, run string
		version   int
		at        int64
	}{{"tsk_old", "run_old", 2, created + 1}, {"tsk_new", "run_new", 3, created + 2}} {
		if _, err := raw.Exec(`INSERT INTO event (task_id, run_id, type, payload, created_at)
			VALUES (?, ?, 'artifact.updated', ?, ?)`, ev.task, ev.run,
			fmt.Sprintf(`{"artifact":"art_agent","version":%d}`, ev.version), ev.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open (apply 0027): %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	v1, err := st.GetArtifact(ctx, "art_v1")
	if err != nil || v1.VersionBy != "agent" || v1.VersionTaskID != "tsk_a" || v1.VersionRunID != "run_a" ||
		v1.VersionAt.UnixMilli() != created {
		t.Fatalf("art_v1 = %+v, %v", v1, err)
	}
	agent, err := st.GetArtifact(ctx, "art_agent")
	if err != nil || agent.VersionBy != "agent" || agent.VersionTaskID != "tsk_new" ||
		agent.VersionRunID != "run_new" || agent.VersionAt.UnixMilli() != created+2 {
		t.Fatalf("art_agent = %+v, %v", agent, err)
	}
	human, err := st.GetArtifact(ctx, "art_human")
	if err != nil || human.VersionBy != "" || human.VersionTaskID != "" || human.VersionAt.UnixMilli() != updated {
		t.Fatalf("art_human = %+v, %v", human, err)
	}
	// The next body change records the unknown author as unknown.
	human.HTML, human.Version = "<p>y</p>", 3
	if _, err := st.UpdateArtifact(ctx, *human); err != nil {
		t.Fatal(err)
	}
	versions, err := st.ListArtifactVersions(ctx, "art_human")
	if err != nil || len(versions) != 2 || versions[1].CreatedBy != "" || versions[0].CreatedBy != model.ArtifactByUser {
		t.Fatalf("art_human versions = %+v, %v", versions, err)
	}
	if !strings.Contains(fmt.Sprint(versionNumbers(versions)), "3 2") {
		t.Fatalf("art_human version numbers = %v", versionNumbers(versions))
	}
}

func versionNumbers(versions []model.ArtifactVersion) []int {
	out := make([]int, len(versions))
	for i, v := range versions {
		out[i] = v.Version
	}
	return out
}
