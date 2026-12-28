package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func seedMaskTask(t *testing.T, st *store.Store, taskID, projectID string, contents ...string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: "old " + taskID, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	runID := "run_" + taskID
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// AppendMessage stores content as given, like rows written before masking.
	for _, c := range contents {
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: c,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func messageSearchCount(t *testing.T, st *store.Store, query string) int {
	t.Helper()
	hits, err := st.Search(context.Background(), "", query, 50)
	if err != nil {
		t.Fatal(err)
	}
	return len(hits.Messages)
}

func scrubResult(t *testing.T, rep ScrubReport, table store.ScrubTable) ScrubTableResult {
	t.Helper()
	for _, r := range rep.Tables {
		if r.Table == table {
			return r
		}
	}
	t.Fatalf("report has no %s row: %+v", table, rep.Tables)
	return ScrubTableResult{}
}

func TestScrubStoredTextRewritesOldMessages(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	const secret, conn = "sk_live_stored_earlier", "ghp_stored_connection"
	if _, err := o.CreateSecret(ctx, a.ID, SecretInput{Name: sp("STRIPE_KEY"), Value: sp(secret)}); err != nil {
		t.Fatal(err)
	}
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("github"), Kind: sp("api"), Env: map[string]*string{"GH_TOKEN": sp(conn)},
	})

	seedMaskTask(t, st, "tsk_alpha", a.ID,
		"the key is "+secret+" zebrafish", "nothing secret here", "token "+conn)
	// Beta has no secret of its own: Alpha's value stays, the connection is masked.
	seedMaskTask(t, st, "tsk_beta", b.ID, "copied "+secret, "and "+conn)
	seedMaskTask(t, st, "tsk_unfiled", "", "unfiled "+conn)

	before, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	dry, err := o.ScrubStoredText(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if m := scrubResult(t, dry, store.ScrubMessages); m.Masked != 4 || m.Scanned != 6 || dry.Masked != 4 {
		t.Fatalf("dry run masked %d of %d messages (%d rows in all), want 4 of 6: %+v", m.Masked, m.Scanned, dry.Masked, dry)
	}
	if n := messageSearchCount(t, st, secret); n != 2 {
		t.Fatalf("dry run changed search: %d hits for the secret, want 2", n)
	}
	if evs, _ := st.ListEvents(ctx, "", 0); len(evs) != len(before) {
		t.Fatalf("dry run wrote %d timeline rows", len(evs)-len(before))
	}

	rep, err := o.ScrubStoredText(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Masked != 4 {
		t.Fatalf("masked %d rows, want 4: %+v", rep.Masked, rep)
	}

	want := map[string][]string{
		"run_tsk_alpha":   {"the key is [secret STRIPE_KEY] zebrafish", "nothing secret here", "token [connection github]"},
		"run_tsk_beta":    {"copied " + secret, "and [connection github]"},
		"run_tsk_unfiled": {"unfiled [connection github]"},
	}
	for runID, contents := range want {
		msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != len(contents) {
			t.Fatalf("%s has %d messages, want %d", runID, len(msgs), len(contents))
		}
		for i, m := range msgs {
			if m.Content != contents[i] {
				t.Errorf("%s message %d = %q, want %q", runID, i, m.Content, contents[i])
			}
		}
	}

	// Search follows the rewrite: Alpha's row no longer matches the value,
	// Beta's (not Alpha's secret) still does, and no row is indexed twice.
	if n := messageSearchCount(t, st, secret); n != 1 {
		t.Errorf("search finds the secret in %d messages, want 1 (Beta's)", n)
	}
	if n := messageSearchCount(t, st, conn); n != 0 {
		t.Errorf("search still finds the connection value in %d messages", n)
	}
	if n := messageSearchCount(t, st, "zebrafish"); n != 1 {
		t.Errorf("search finds the masked row %d times, want 1", n)
	}

	evs, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]any{}
	var pass *model.TimelineEvent
	for i, e := range evs {
		raw, _ := json.Marshal(e.Payload)
		if strings.Contains(string(raw), secret) || strings.Contains(string(raw), conn) {
			t.Fatalf("timeline row %s carries a value: %s", e.Type, raw)
		}
		switch e.Type {
		case "secrets.scrubbed":
			counts[e.TaskID] = e.Payload["messages"]
		case "secrets.scrub_pass":
			pass = &evs[i]
		}
	}
	if fmt.Sprint(counts) != "map[tsk_alpha:2 tsk_beta:1 tsk_unfiled:1]" {
		t.Errorf("per-task timeline counts = %v", counts)
	}
	if pass == nil || fmt.Sprint(pass.Payload["rows"]) != "4" || fmt.Sprint(pass.Payload["projects"]) != "3" {
		t.Errorf("pass timeline row = %+v", pass)
	}

	// A second pass finds nothing and records nothing.
	again, err := o.ScrubStoredText(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Masked != 0 {
		t.Errorf("second pass masked %d rows: %+v", again.Masked, again)
	}
	if evs2, _ := st.ListEvents(ctx, "", 0); len(evs2) != len(evs) {
		t.Errorf("second pass wrote %d timeline rows", len(evs2)-len(evs))
	}
}

// The issue's acceptance test for stored rows: a value written to every
// table the scrub covers leaves no copy in the database, a backup of it, the
// search index or the export.
func TestScrubStoredTextLeavesNoCopy(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Vault", t.TempDir())
	const value = "hunter2-value-in-every-table"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	gh := fakeCred("ghp_", 36) // a credential Delta Agent never stored

	seedMaskTask(t, st, "tsk_every", p.ID, "printed "+value, "env GH_TOKEN="+gh)
	art, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: p.ID, TaskID: "tsk_every", Type: model.ArtifactTypeHTML, Title: "Report " + value,
		HTML: "<!doctype html><p>" + value + "</p>", Version: 1, CreatedBy: model.ArtifactByAgent,
	})
	if err != nil {
		t.Fatal(err)
	}
	art.HTML, art.Version = "<!doctype html><p>v2 "+gh+"</p>", 2
	if _, err := st.UpdateArtifact(ctx, *art); err != nil {
		t.Fatal(err)
	}
	iss, _, err := st.CreateIssue(ctx, model.Issue{
		ProjectID: p.ID, Title: "Leak " + value, Description: "desc " + value,
		Status: model.IssueBacklog, Source: model.IssueSourceAgent,
	}, "VLT")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetIssueExternal(ctx, iss.ID, &model.IssueExternal{
		Provider: "github", ID: "7", Key: "#7", Snapshot: `{"title":"Leak ` + value + `","body":"desc ` + value + `"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIssueTrackerHeld(ctx, iss.ID, map[string]string{"description": model.IssueFieldHash(iss, "description")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateIssueComment(ctx, model.IssueComment{IssueID: iss.ID, Source: model.CommentSourcePlatform, Body: "comment " + value}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateMemory(ctx, model.Memory{
		ProjectID: p.ID, Content: "remember " + value, Category: "project", Importance: 3,
		Scope: model.MemoryScopeGlobal, Source: model.MemorySourceUser,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateLearning(ctx, model.Learning{
		ProjectID: p.ID, TaskID: "tsk_every", RunID: "run_tsk_every", Kind: model.LearningKindMemory,
		Title: "t", Content: "learned " + value, Fingerprint: "fp",
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := st.QueueCheckRuns(ctx, []model.CheckRun{{TaskID: "tsk_every", CheckID: "chk_1", Name: "verify", Command: "make", Status: model.CheckQueued}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishCheckRun(ctx, model.CheckRun{ID: queued[0].ID, Status: model.CheckFailed, Output: "env: " + value}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		ID: "whd_every", ProjectID: p.ID, Destination: "default", Event: "failed", TaskID: "tsk_every",
		TaskTitle: "title " + value, Format: "generic", MaxAttempts: 4,
		Payload: json.RawMessage(`{"task":{"error":"boom ` + value + `"}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{
		TaskID: "tsk_every", Type: "dialog.answer", Payload: map[string]any{"answer": value}, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	backupBytes := func() []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), "copy.db")
		if err := st.Backup(ctx, path); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if raw := backupBytes(); !bytes.Contains(raw, []byte(value)) || !bytes.Contains(raw, []byte(gh)) {
		t.Fatal("the seeded backup holds no value: the check below would prove nothing")
	}

	rep, err := o.ScrubStoredText(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range store.ScrubTables() {
		if r := scrubResult(t, rep, table); r.Masked == 0 {
			t.Errorf("%s: nothing masked (%d scanned)", table, r.Scanned)
		}
	}

	raw := backupBytes()
	// The search indexes hold the values' tokens, lowercased: "hunter2", and
	// the credential's body without its "ghp_" prefix.
	for _, v := range []string{value, gh, "hunter2", strings.ToLower(gh[len("ghp_"):])} {
		if bytes.Contains(raw, []byte(v)) {
			t.Errorf("a backup of the scrubbed database still holds %q", v[:min(len(v), 8)])
		}
	}
	exp, err := st.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expJSON, _ := json.Marshal(exp)
	if bytes.Contains(expJSON, []byte(value)) || bytes.Contains(expJSON, []byte(gh)) {
		t.Error("the export still holds a value")
	}
	if !bytes.Contains(expJSON, []byte("[secret DB_PASS]")) || !bytes.Contains(expJSON, []byte("[token github]")) {
		t.Error("the export lacks the labels that replaced the values")
	}
	if n := messageSearchCount(t, st, "hunter2"); n != 0 {
		t.Errorf("message search still finds the value in %d rows", n)
	}
	lib, err := st.SearchLibrary(ctx, "", "hunter2", 50)
	if err != nil {
		t.Fatal(err)
	}
	for kind, hits := range lib {
		if len(hits) > 0 {
			t.Errorf("library search still finds the value in %d %s row(s)", len(hits), kind)
		}
	}

	// The agent's hold on the description survives: its hash follows the
	// masked text.
	got, err := st.GetIssue(ctx, iss.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "desc [secret DB_PASS]" || got.TrackerHeld["description"] != model.IssueFieldHash(got, "description") {
		t.Errorf("issue after the scrub: %q, held %v", got.Description, got.TrackerHeld)
	}
	if len(got.ActiveHeldFields()) != 1 {
		t.Errorf("the scrub released the held description: %v", got.ActiveHeldFields())
	}

	again, err := o.ScrubStoredText(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Masked != 0 {
		t.Errorf("second pass masked %d rows: %+v", again.Masked, again.Tables)
	}
}

func TestScrubStoredTextOfflineUsesSameKey(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Alpha", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-offline")}); err != nil {
		t.Fatal(err)
	}
	seedMaskTask(t, st, "tsk_offline", p.ID, "pw hunter2-offline")
	seedMaskTask(t, st, "tsk_novalues", "", "plain text")

	rep, err := ScrubStoredTextOffline(ctx, *o.conf(), st, nil, false, OfflineKey{})
	if err != nil {
		t.Fatal(err)
	}
	if m := scrubResult(t, rep, store.ScrubMessages); m.Masked != 1 {
		t.Fatalf("offline pass masked %d messages, want 1: %+v", m.Masked, rep)
	}
	msgs, _, _ := st.ListMessages(ctx, "run_tsk_offline", 0, 0)
	if len(msgs) != 1 || msgs[0].Content != "pw [secret DB_PASS]" {
		t.Fatalf("offline pass stored %+v", msgs)
	}
}

// A searched table's changed rows are rewritten a bounded piece at a time:
// at most scrubSearchedRows rows and, past the first, scrubSearchedBytes of
// text. Other tables take the whole page.
func TestScrubChunkBoundsSearchedRewrites(t *testing.T) {
	defer func(rows, size int) { scrubSearchedRows, scrubSearchedBytes = rows, size }(scrubSearchedRows, scrubSearchedBytes)
	scrubSearchedRows, scrubSearchedBytes = 3, 100
	row := func(n int) store.ScrubRow { return store.ScrubRow{Fields: []string{strings.Repeat("x", n)}} }
	for _, tc := range []struct {
		table store.ScrubTable
		sizes []int
		want  int
	}{
		{store.ScrubEvents, []int{500, 500, 500, 500}, 4},
		{store.ScrubMessages, []int{10, 10, 10, 10, 10}, 3},
		{store.ScrubMessages, []int{40, 40, 40}, 2},
		{store.ScrubMessages, []int{500, 10}, 1},
		{store.ScrubMessages, []int{10}, 1},
		{store.ScrubMemories, []int{60, 60}, 1},
	} {
		rows := make([]store.ScrubRow, len(tc.sizes))
		for i, n := range tc.sizes {
			rows[i] = row(n)
		}
		if got := scrubChunk(tc.table, rows); got != tc.want {
			t.Errorf("scrubChunk(%s, %v) = %d, want %d", tc.table, tc.sizes, got, tc.want)
		}
	}
}

// A page of messages rewritten in pieces is masked and counted whole.
func TestScrubStoredTextRewritesMessagesInPieces(t *testing.T) {
	defer func(rows int) { scrubSearchedRows = rows }(scrubSearchedRows)
	scrubSearchedRows = 2
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Pieces", t.TempDir())
	const value = "pieces-value-0042"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("PIECE"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	var contents []string
	for i := range 7 {
		contents = append(contents, fmt.Sprintf("message %d printed %s", i, value))
	}
	seedMaskTask(t, st, "tsk_pieces", p.ID, contents...)
	rep, err := o.ScrubStoredText(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := scrubResult(t, rep, store.ScrubMessages); r.Masked != 7 || rep.Tasks["tsk_pieces"][store.ScrubMessages] != 7 {
		t.Errorf("messages masked = %d (task %v), want 7", r.Masked, rep.Tasks["tsk_pieces"])
	}
	if n := messageSearchCount(t, st, "0042"); n != 0 {
		t.Errorf("search still finds the value in %d messages", n)
	}
	if n := messageSearchCount(t, st, "PIECE"); n != 7 {
		t.Errorf("search finds the label in %d messages, want 7", n)
	}
}

// A pacing pause waits at least as long as the store call it follows (and at
// least the minimum), is off when the minimum is zero, and stops on cancel.
func TestPacePauseFollowsHeldTime(t *testing.T) {
	ctx := context.Background()
	start := time.Now()
	if err := pacePause(ctx, 0, time.Hour); err != nil || time.Since(start) > time.Second {
		t.Fatalf("disabled pacePause = %v after %v, want immediate nil", err, time.Since(start))
	}
	held := 25 * time.Millisecond
	start = time.Now()
	if err := pacePause(ctx, time.Millisecond, held); err != nil {
		t.Fatalf("pacePause: %v", err)
	}
	if d := time.Since(start); d < held {
		t.Errorf("pacePause waited %v, want at least the held %v", d, held)
	}
	min := 20 * time.Millisecond
	start = time.Now()
	if err := pacePause(ctx, min, time.Millisecond); err != nil {
		t.Fatalf("pacePause minimum: %v", err)
	}
	if d := time.Since(start); d < min {
		t.Errorf("pacePause waited %v, want at least the minimum %v", d, min)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pacePause(canceled, time.Second, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled pacePause = %v, want context.Canceled", err)
	}
}
