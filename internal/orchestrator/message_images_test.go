package orchestrator

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func noImageCleanupPause(t *testing.T) {
	t.Helper()
	old := messageImagePause
	messageImagePause = 0
	t.Cleanup(func() { messageImagePause = old })
}

func seedImageMessages(t *testing.T, st *store.Store, taskID string, contents ...string) string {
	t.Helper()
	noImageCleanupPause(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "images " + taskID, Prompt: "p", RepoPath: t.TempDir(),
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
	for _, c := range contents {
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleTool, Kind: model.KindToolResult, Content: c,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return runID
}

func TestCleanupMessageImagesRewritesContentAndSearch(t *testing.T) {
	noImageCleanupPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	// 345 KiB decoded: the placeholder says 345 KB.
	raw := bytes.Repeat([]byte{0x5a}, 345*1024)
	encoded := base64.StdEncoding.EncodeToString(raw)
	imageMessage := `[{"type":"text","text":"screenshot of the dashboard"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + encoded + `"}}]`
	plain := `[{"type":"text","text":"no pictures here"}]`
	runID := seedImageMessages(t, st, "tsk_images", imageMessage, plain)

	before := filepath.Join(t.TempDir(), "before.db")
	if err := st.Backup(ctx, before); err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(before)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(beforeBytes, []byte(encoded[:64])) {
		t.Fatal("the before backup lacks the image data: the check below would prove nothing")
	}

	rep, err := o.CleanupMessageImages(ctx)
	if err != nil {
		t.Fatalf("CleanupMessageImages: %v", err)
	}
	if rep.Scanned != 2 || rep.Rewritten != 1 || rep.Reclaimed <= 0 {
		t.Fatalf("report = %+v, want 2 scanned, 1 rewritten and bytes reclaimed", rep)
	}

	msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"text","text":"screenshot of the dashboard"},` +
		`{"type":"text","text":"[image: PNG, 345 KB]"}]`
	if len(msgs) != 2 || msgs[0].Content != want || msgs[1].Content != plain {
		t.Fatalf("messages = %q / %q, want %q / %q", msgs[0].Content, msgs[1].Content, want, plain)
	}
	if strings.Contains(msgs[0].Content, encoded[:64]) || strings.Contains(msgs[0].Content, "base64") {
		t.Fatal("rewritten message still holds base64 image data")
	}

	// Search indexes the placeholder, not the old base64.
	if n := messageSearchCount(t, st, "345"); n != 1 {
		t.Errorf("search finds the size in %d messages, want 1", n)
	}
	if n := messageSearchCount(t, st, "screenshot"); n != 1 {
		t.Errorf("search finds surrounding text in %d messages, want 1", n)
	}

	// The old bytes are gone from the database, its index and a fresh backup.
	after := filepath.Join(t.TempDir(), "after.db")
	if err := st.Backup(ctx, after); err != nil {
		t.Fatal(err)
	}
	afterBytes, err := os.ReadFile(after)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(afterBytes, []byte(encoded[:64])) {
		t.Error("a backup after the cleanup still holds the base64 image")
	}

	// The backfill is done: a second call scans nothing and rewrites nothing.
	rep, err = o.CleanupMessageImages(ctx)
	if err != nil || rep.Scanned != 0 || rep.Rewritten != 0 {
		t.Fatalf("second cleanup = %+v, %v; want a no-op", rep, err)
	}
}

func TestCleanupMessageImagesResumesAfterCancellation(t *testing.T) {
	noImageCleanupPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("pixel", 100)))
	imageMessage := `[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + encoded + `"}}]`
	runID := seedImageMessages(t, st, "tsk_cancel", imageMessage)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := o.CleanupMessageImages(cancelled); err == nil {
		t.Fatal("CleanupMessageImages succeeded with a canceled context")
	}
	msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
	if err != nil || msgs[0].Content != imageMessage {
		t.Fatalf("canceled cleanup changed the message: %q, %v", msgs[0].Content, err)
	}
	done, err := st.BackfillDone(ctx, messageImageBackfillName)
	if err != nil || done {
		t.Fatalf("canceled cleanup marked the backfill done = %v, %v", done, err)
	}

	rep, err := o.CleanupMessageImages(ctx)
	if err != nil || rep.Rewritten != 1 {
		t.Fatalf("resumed cleanup = %+v, %v", rep, err)
	}
	msgs, _, err = st.ListMessages(ctx, runID, 0, 0)
	if err != nil || msgs[0].Content != `[{"type":"text","text":"[image: PNG, 500 B]"}]` {
		t.Fatalf("resumed cleanup content = %q, %v", msgs[0].Content, err)
	}
}

func TestMessageImageCleanupLoopRunsAndStopsOnClose(t *testing.T) {
	noImageCleanupPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("pixel", 100)))
	imageMessage := `[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + encoded + `"}}]`
	runID := seedImageMessages(t, st, "tsk_loop_images", imageMessage)

	o.StartMessageImageCleanup(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msgs[0].Content, "base64") {
			if msgs[0].Content != `[{"type":"text","text":"[image: PNG, 500 B]"}]` {
				t.Fatalf("cleanup content = %q", msgs[0].Content)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cleanup loop did not rewrite the message: %q", msgs[0].Content)
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		o.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(scrubCloseWait):
		t.Fatal("Close did not return")
	}
	// Started again after Close, it stays stopped.
	o.StartMessageImageCleanup(ctx)
	o.mu.Lock()
	cancel := o.imageCleanupCancel
	o.mu.Unlock()
	if cancel == nil {
		t.Fatal("the loop was never started")
	}
}

func TestCleanupMessageImagesIgnoresPlainText(t *testing.T) {
	noImageCleanupPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	// Plain text that merely mentions an image block must stay as it is.
	plain := `the log line was [{"type":"image","source":{"type":"base64","media_type":"image/png","data":"not json"`
	runID := seedImageMessages(t, st, "tsk_plain", plain)
	rep, err := o.CleanupMessageImages(ctx)
	if err != nil || rep.Rewritten != 0 || rep.Scanned != 1 {
		t.Fatalf("cleanup plain = %+v, %v", rep, err)
	}
	msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
	if err != nil || msgs[0].Content != plain {
		t.Fatalf("plain message changed = %q, %v", msgs[0].Content, err)
	}
}

// cancelOnLogHandler cancels a context when a record with message arrives.
type cancelOnLogHandler struct {
	slog.Handler
	message string
	cancel  context.CancelFunc
}

func (h *cancelOnLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.message {
		// Cancel on the progress line after a page's cursor is saved, not on
		// one logged while the page's chunks are still being rewritten.
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "after" {
				h.cancel()
				return false
			}
			return true
		})
	}
	return h.Handler.Handle(ctx, r)
}

// A pass cut short after a page saves its cursor and logs its progress; the
// next run picks up after that page instead of scanning the messages before
// it, and logs its start and done.
func TestCleanupMessageImagesResumesFromSavedCursorAndLogs(t *testing.T) {
	oldPage := messageImagePageSize
	messageImagePageSize = 1
	t.Cleanup(func() { messageImagePageSize = oldPage })
	oldEvery := messageImageProgressEvery
	messageImageProgressEvery = 0
	t.Cleanup(func() { messageImageProgressEvery = oldEvery })

	o, st := newTestOrchestrator(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("pixel", 100)))
	imageMessage := `[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + encoded + `"}}]`
	runID := seedImageMessages(t, st, "tsk_cursor", imageMessage, imageMessage)

	var logs bytes.Buffer
	o.log = slog.New(&cancelOnLogHandler{
		Handler: slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}),
		message: "message image cleanup progress",
		cancel:  cancel,
	})
	rep, err := o.CleanupMessageImages(ctx)
	if err == nil {
		t.Fatal("CleanupMessageImages succeeded after cancellation on progress")
	}
	if rep.Scanned != 1 || rep.Rewritten != 1 {
		t.Fatalf("interrupted cleanup = %+v, want 1 scanned and 1 rewritten", rep)
	}
	if got := logs.String(); !strings.Contains(got, "message image cleanup started") ||
		!strings.Contains(got, "message image cleanup progress") {
		t.Fatalf("logs = %q, want start and progress", got)
	}
	if done, err := st.BackfillDone(context.Background(), messageImageBackfillName); err != nil || done {
		t.Fatalf("interrupted cleanup marked done = %v, %v; want false", done, err)
	}
	cursor, err := st.BackfillCursor(context.Background(), messageImageBackfillName)
	if err != nil || cursor <= 0 {
		t.Fatalf("saved cursor = %d, %v; want the first row's rowid", cursor, err)
	}
	msgs, _, err := st.ListMessages(context.Background(), runID, 0, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("messages = %d, %v", len(msgs), err)
	}
	if strings.Contains(msgs[0].Content, "base64") || !strings.Contains(msgs[1].Content, "base64") {
		t.Fatalf("interrupted cleanup contents = %q / %q; want only the first rewritten", msgs[0].Content, msgs[1].Content)
	}

	logs.Reset()
	o.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	rep, err = o.CleanupMessageImages(context.Background())
	if err != nil {
		t.Fatalf("resumed cleanup: %v", err)
	}
	if rep.Scanned != 1 || rep.Rewritten != 1 {
		t.Fatalf("resumed cleanup = %+v, want 1 scanned (the second row) and 1 rewritten", rep)
	}
	if got := logs.String(); !strings.Contains(got, "message image cleanup started") ||
		!strings.Contains(got, "message image cleanup done") {
		t.Fatalf("resumed logs = %q, want start and done", got)
	}
	if done, err := st.BackfillDone(context.Background(), messageImageBackfillName); err != nil || !done {
		t.Fatalf("resumed cleanup done = %v, %v; want true", done, err)
	}
	if cursor, err := st.BackfillCursor(context.Background(), messageImageBackfillName); err != nil || cursor != 0 {
		t.Fatalf("cursor after done = %d, %v; want cleared", cursor, err)
	}
}
