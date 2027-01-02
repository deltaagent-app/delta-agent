package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// nextArtifactEvent waits for the next artifact.* notification.
func nextArtifactEvent(t *testing.T, ch <-chan events.Event) events.Event {
	t.Helper()
	timeout := time.After(testWaitBound(t))
	for {
		select {
		case ev := <-ch:
			if strings.HasPrefix(string(ev.Type), "artifact.") {
				return ev
			}
		case <-timeout:
			t.Fatal("no artifact event")
		}
	}
}

func TestArtifactRevisionsOnEveryUpdatePath(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	createAgentTask(t, st, "tsk_pub", project.ID, repo)
	createAgentTask(t, st, "tsk_fix", project.ID, repo)
	ch, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	// v1: an agent publishes by key.
	block := func(header, body string) string {
		return "Done.\n\n````delta-agent:artifact\n" + header + "\n---\n" + body + "\n````\n"
	}
	o.captureArtifacts(ctx, "tsk_pub", replyRef{runID: "run_tsk_pub"}, block("key: plan\ntype: doc\ntitle: Plan", "<p>one</p>"))
	list, err := o.TaskArtifacts(ctx, "tsk_pub")
	if err != nil || len(list) != 1 {
		t.Fatalf("published = %+v, %v", list, err)
	}
	id := list[0].ID
	if ev := nextArtifactEvent(t, ch); ev.Type != events.ArtifactCreated || ev.ArtifactID != id {
		t.Fatalf("create event = %+v", ev)
	}

	// v2: a human edits the HTML through the API path.
	if _, err := o.UpdateArtifact(ctx, id, ArtifactInput{HTML: strp("<p>two</p>")}); err != nil {
		t.Fatal(err)
	}
	if ev := nextArtifactEvent(t, ch); ev.Type != events.ArtifactUpdated || ev.ArtifactID != id {
		t.Fatalf("update event = %+v", ev)
	}

	// v3: another task's agent publishes by id.
	o.captureArtifacts(ctx, "tsk_fix", replyRef{runID: "run_tsk_fix"}, block("id: "+id, "<p>three</p>"))

	versions, err := o.ListArtifactVersions(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 {
		t.Fatalf("versions = %+v", versions)
	}
	want := []struct {
		version   int
		by, task  string
		run       string
		isCurrent bool
	}{
		{3, model.ArtifactByAgent, "tsk_fix", "run_tsk_fix", true},
		{2, model.ArtifactByUser, "", "", false},
		{1, model.ArtifactByAgent, "tsk_pub", "run_tsk_pub", false},
	}
	for i, w := range want {
		v := versions[i]
		if v.Version != w.version || v.CreatedBy != w.by || v.TaskID != w.task || v.RunID != w.run || v.Current != w.isCurrent {
			t.Fatalf("version %d = %+v, want %+v", i, v, w)
		}
	}
	for v, body := range map[int]string{1: "<p>one</p>", 2: "<p>two</p>", 3: "<p>three</p>"} {
		rev, err := o.GetArtifactRevision(ctx, id, v)
		if err != nil || rev.HTML != body {
			t.Fatalf("v%d = %+v, %v", v, rev, err)
		}
	}
	if _, err := o.GetArtifactRevision(ctx, id, 7); !errors.Is(err, ErrNotFound) ||
		!strings.Contains(err.Error(), "no version 7") {
		t.Fatalf("unknown version = %v", err)
	}
	if _, err := o.GetArtifactRevision(ctx, id, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("version 0 = %v", err)
	}
	if _, err := o.ListArtifactVersions(ctx, "art_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing artifact = %v", err)
	}

	// Republishing the same body is still a no-op: no version, no revision.
	o.captureArtifacts(ctx, "tsk_fix", replyRef{runID: "run_tsk_fix"}, block("id: "+id, "<p>three</p>"))
	if versions, _ := o.ListArtifactVersions(ctx, id); len(versions) != 3 {
		t.Fatalf("no-op republish added a version: %+v", versions)
	}
}

func TestRestoreArtifactMakesNewVersion(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	a, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Plan"), Description: strp("First"), Type: strp("doc"),
		HTML: strp("<p>marmalade</p>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{
		Title: strp("Plan B"), HTML: strp("<p>porridge</p>"),
	}); err != nil {
		t.Fatal(err)
	}
	ch, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	restored, err := o.RestoreArtifact(ctx, a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Version != 3 || restored.HTML != "<p>marmalade</p>" || restored.Title != "Plan" ||
		restored.RestoredFrom != 1 || restored.VersionBy != model.ArtifactByUser {
		t.Fatalf("restored = %+v", restored)
	}
	if ev := nextArtifactEvent(t, ch); ev.Type != events.ArtifactUpdated || ev.ArtifactID != a.ID {
		t.Fatalf("restore event = %+v", ev)
	}

	// History is intact: v1 and v2 are both still there.
	versions, err := o.ListArtifactVersions(ctx, a.ID)
	if err != nil || len(versions) != 3 {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	if versions[0].RestoredFrom != 1 || versions[1].Title != "Plan B" || versions[2].Version != 1 {
		t.Fatalf("versions = %+v", versions)
	}
	if v2, err := o.GetArtifactRevision(ctx, a.ID, 2); err != nil || v2.HTML != "<p>porridge</p>" {
		t.Fatalf("v2 = %+v, %v", v2, err)
	}

	// The library search follows the restored text.
	hits, err := st.SearchLibrary(ctx, project.ID, "marmalade", 10)
	if err != nil || len(hits[store.LibraryArtifact]) != 1 {
		t.Fatalf("search marmalade = %+v, %v", hits, err)
	}
	if hits, _ := st.SearchLibrary(ctx, project.ID, "porridge", 10); len(hits[store.LibraryArtifact]) != 0 {
		t.Fatalf("search still finds the replaced text: %+v", hits)
	}

	// The restore is on the audit timeline, with no task.
	evs, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range evs {
		if ev.Type == ArtifactRestoredEvent && ev.TaskID == "" &&
			ev.Payload["artifact"] == a.ID && fmt.Sprint(ev.Payload["restored"]) == "1" &&
			fmt.Sprint(ev.Payload["version"]) == "3" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no artifact.restored event in %+v", evs)
	}

	// Restoring the current version, or a copy of it, is a conflict.
	if _, err := o.RestoreArtifact(ctx, a.ID, 3); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore current = %v", err)
	}
	if _, err := o.RestoreArtifact(ctx, a.ID, 1); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "matches the current version") {
		t.Fatalf("restore identical = %v", err)
	}
	if _, err := o.RestoreArtifact(ctx, a.ID, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore unknown = %v", err)
	}
	if _, err := o.RestoreArtifact(ctx, "art_missing", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore missing = %v", err)
	}
	// v2 is restorable again: history only grows.
	again, err := o.RestoreArtifact(ctx, a.ID, 2)
	if err != nil || again.Version != 4 || again.HTML != "<p>porridge</p>" {
		t.Fatalf("restore v2 = %+v, %v", again, err)
	}
}

func TestDiffArtifact(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	doc := func(items ...string) string {
		var b strings.Builder
		b.WriteString("<!doctype html>\n<html>\n<head><style>p { color: red }</style></head>\n<body>\n<h1>Plan</h1>\n")
		for _, item := range items {
			b.WriteString("<p>" + item + "</p>\n")
		}
		b.WriteString("</body>\n</html>")
		return b.String()
	}
	a, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{
		Title: strp("Plan"), HTML: strp(doc("alpha", "beta", "gamma")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{
		Title: strp("Plan v2"), HTML: strp(doc("alpha", "BETA &amp; more", "gamma")),
	}); err != nil {
		t.Fatal(err)
	}

	// Identical.
	same, err := o.DiffArtifact(ctx, a.ID, 2, 2, "")
	if err != nil || !same.Identical || same.Mode != ArtifactDiffSource || len(same.Hunks) != 0 || len(same.Changes) != 0 {
		t.Fatalf("identical = %+v, %v", same, err)
	}

	// A small change against the current version (to omitted).
	diff, err := o.DiffArtifact(ctx, a.ID, 1, 0, "source")
	if err != nil {
		t.Fatal(err)
	}
	if diff.Identical || diff.TooLarge || diff.Added != 1 || diff.Removed != 1 || len(diff.Hunks) != 1 ||
		diff.From.Version != 1 || diff.To.Version != 2 || !diff.To.Current {
		t.Fatalf("source diff = %+v", diff)
	}
	if len(diff.Changes) != 1 || diff.Changes[0] != (ArtifactFieldChange{Field: "title", From: "Plan", To: "Plan v2"}) {
		t.Fatalf("changes = %+v", diff.Changes)
	}
	var del, add string
	for _, line := range diff.Hunks[0].Lines {
		switch line.Kind {
		case "del":
			del = line.Text
		case "add":
			add = line.Text
		}
	}
	// The source diff is the raw markup, entities and all.
	if del != "<p>beta</p>" || add != "<p>BETA &amp; more</p>" {
		t.Fatalf("source lines = %q / %q", del, add)
	}

	// The text diff compares what a reader sees.
	text, err := o.DiffArtifact(ctx, a.ID, 1, 2, "text")
	if err != nil {
		t.Fatal(err)
	}
	if text.Mode != ArtifactDiffText || text.Added != 1 || text.Removed != 1 {
		t.Fatalf("text diff = %+v", text)
	}
	var lines []string
	for _, line := range text.Hunks[0].Lines {
		lines = append(lines, line.Kind+":"+line.Text)
	}
	if got := strings.Join(lines, "|"); got != "context:Plan|context:alpha|del:beta|add:BETA & more|context:gamma" {
		t.Fatalf("text lines = %s", got)
	}

	// Over the limit: thousands of different lines on both sides.
	var big1, big2 []string
	for i := range 2100 {
		big1 = append(big1, fmt.Sprintf("<p>left %d</p>", i))
		big2 = append(big2, fmt.Sprintf("<p>right %d</p>", i))
	}
	if _, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{HTML: strp(strings.Join(big1, "\n"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{HTML: strp(strings.Join(big2, "\n"))}); err != nil {
		t.Fatal(err)
	}
	large, err := o.DiffArtifact(ctx, a.ID, 3, 4, "")
	if err != nil {
		t.Fatal(err)
	}
	if !large.TooLarge || large.Reason == "" || len(large.Hunks) != 0 {
		t.Fatalf("large diff = too_large %v, reason %q, %d hunks", large.TooLarge, large.Reason, len(large.Hunks))
	}

	for _, bad := range []struct {
		from, to int
		mode     string
	}{{0, 0, ""}, {1, 0, "html"}, {1, -1, ""}} {
		if _, err := o.DiffArtifact(ctx, a.ID, bad.from, bad.to, bad.mode); !errors.Is(err, ErrInvalid) {
			t.Fatalf("diff %+v = %v", bad, err)
		}
	}
	if _, err := o.DiffArtifact(ctx, a.ID, 99, 0, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("diff unknown version = %v", err)
	}
}

func TestImageArtifactHistory(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	createAgentTask(t, st, "tsk_shot", project.ID, repo)
	path := filepath.Join(repo, artifactspkg.WorkDir, "home.png")
	block := "````delta-agent:artifact\nkey: home\ntitle: Home\nfile: .delta-agent-artifacts/home.png\n````\n"

	writeTestBytes(t, path, testPNG)
	o.captureArtifacts(ctx, "tsk_shot", replyRef{runID: "run_tsk_shot"}, block)
	list, err := o.TaskArtifacts(ctx, "tsk_shot")
	if err != nil || len(list) != 1 {
		t.Fatalf("published = %+v, %v", list, err)
	}
	id := list[0].ID
	writeTestBytes(t, path, testGIF)
	o.captureArtifacts(ctx, "tsk_shot", replyRef{runID: "run_tsk_shot"}, block)

	rev, err := o.GetArtifactRevision(ctx, id, 1)
	if err != nil || !bytes.Equal(rev.Data, testPNG) || rev.MIME != "image/png" || rev.Type != model.ArtifactTypeImage {
		t.Fatalf("v1 = %+v, %v", rev, err)
	}
	diff, err := o.DiffArtifact(ctx, id, 1, 0, "")
	if err != nil || !diff.Binary || diff.Identical || len(diff.Hunks) != 0 {
		t.Fatalf("image diff = %+v, %v", diff, err)
	}
	restored, err := o.RestoreArtifact(ctx, id, 1)
	if err != nil || restored.Version != 3 || !bytes.Equal(restored.Data, testPNG) || restored.MIME != "image/png" {
		t.Fatalf("restored image = %+v, %v", restored, err)
	}
	if same, err := o.DiffArtifact(ctx, id, 1, 3, ""); err != nil || !same.Identical || !same.Binary {
		t.Fatalf("restored image diff = %+v, %v", same, err)
	}
}
