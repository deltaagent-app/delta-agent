package transcript

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

var ctxT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func ctxAt(minutes int) time.Time { return ctxT0.Add(time.Duration(minutes) * time.Minute) }

// claudeCompactRecord is the compact_boundary record Claude Code writes
// where it compacted the conversation; post 0 leaves postTokens out, as
// older versions do.
func claudeCompactRecord(at time.Time, trigger string, pre, post int64) string {
	meta := fmt.Sprintf(`"trigger":%q,"preTokens":%d`, trigger, pre)
	if post > 0 {
		meta += fmt.Sprintf(`,"postTokens":%d`, post)
	}
	return fmt.Sprintf(`{"parentUuid":null,"type":"system","subtype":"compact_boundary","content":"Conversation compacted","compactMetadata":{%s},"uuid":"cb-%d","timestamp":%q}`+"\n",
		meta, at.Unix(), at.UTC().Format(time.RFC3339Nano))
}

// claudeContextLog is a main log with five calls and one compaction, and a
// subagent log whose call is larger than any of them.
func claudeContextLog(t *testing.T, post int64) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, []byte(
		// The run's first call writes its whole prompt: the start, never a
		// rewrite.
		claudeUsageRecordAt(ctxAt(0), "a", "msg_a", "claude-opus-4-5", 10, 50, 0, 0, 20000)+
			// One call, two records: counted once.
			claudeUsageRecordAt(ctxAt(1), "b1", "msg_b", "claude-opus-4-5", 5, 10, 0, 20000, 3000)+
			claudeUsageRecordAt(ctxAt(1), "b2", "msg_b", "claude-opus-4-5", 5, 90, 0, 20000, 3000)+
			// The cache expired: most of the prompt is written again.
			claudeUsageRecordAt(ctxAt(70), "c", "msg_c", "claude-opus-4-5", 5, 40, 0, 1000, 30000)+
			claudeCompactRecord(ctxAt(71), "auto", 31500, post)+
			// The first call after the compaction writes the new context.
			claudeUsageRecordAt(ctxAt(72), "d", "msg_d", "claude-opus-4-5", 5, 40, 0, 0, 4500)+
			claudeUsageRecordAt(ctxAt(73), "e", "msg_e", "claude-opus-4-5", 5, 40, 0, 4500, 500),
	))
	sub := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sub, "agent-1.jsonl"), []byte(
		claudeUsageRecordAt(ctxAt(2), "s", "msg_s", "claude-haiku-4-5", 50000, 10, 0, 0, 0),
	))
	return path
}

func assertContext(t *testing.T, got *model.RunContext, want model.RunContext) {
	t.Helper()
	if got == nil {
		t.Fatalf("Context = nil, want %+v", want)
	}
	if !got.Equal(want) {
		t.Fatalf("Context = %s, want %s", describeContext(*got), describeContext(want))
	}
}

func describeContext(c model.RunContext) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{calls %d start %d (%d cached) peak %d compactions %d rewrites %d (%d tokens)",
		c.Calls, c.StartTokens, c.StartCachedTokens, c.PeakTokens, c.Compactions, c.CacheRewrites, c.CacheRewriteTokens)
	for _, cp := range c.Compacted {
		at := "-"
		if cp.At != nil {
			at = cp.At.Format(time.RFC3339)
		}
		fmt.Fprintf(&b, " [%s %d->%d %s]", at, cp.BeforeTokens, cp.AfterTokens, cp.Trigger)
	}
	return b.String() + "}"
}

func compactedAt(minutes int, before, after int64, trigger string) model.RunCompaction {
	at := ctxAt(minutes)
	return model.RunCompaction{At: &at, BeforeTokens: before, AfterTokens: after, Trigger: trigger}
}

func TestClaudeContextCountsStartPeakCompactionsAndRewrites(t *testing.T) {
	path := claudeContextLog(t, 4000)
	u, err := tokenSource(path).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	assertContext(t, u.Context, model.RunContext{
		Calls:       5,
		StartTokens: 20010, StartCachedTokens: 0,
		// The subagent's 50k prompt is its own context, not the run's.
		PeakTokens:  31005,
		Compactions: 1,
		Compacted:   []model.RunCompaction{compactedAt(71, 31500, 4000, "auto")},
		// Only the call after the cache expired; neither the first call nor
		// the first after the compaction.
		CacheRewrites: 1, CacheRewriteTokens: 30005,
	})
}

// Without postTokens, the size after a compaction is the next call's prompt.
func TestClaudeContextSizesACompactionByTheNextCall(t *testing.T) {
	path := claudeContextLog(t, 0)
	u, _, err := ClaudeLogUsage(context.Background(), path, time.Time{}, time.Time{}, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	if u.Context == nil || len(u.Context.Compacted) != 1 || u.Context.Compacted[0].AfterTokens != 4505 {
		t.Fatalf("Compacted = %+v, want one sized 4505 after", u.Context)
	}
}

// A run that resumed the session counts from its own start: its first call
// is its start, and the attempt before it is not its peak.
func TestClaudeContextOfAResumedRun(t *testing.T) {
	path := claudeContextLog(t, 4000)
	u, _, err := ClaudeLogUsage(context.Background(), path, ctxAt(70), time.Time{}, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	assertContext(t, u.Context, model.RunContext{
		Calls:       3,
		StartTokens: 31005, StartCachedTokens: 1000,
		PeakTokens:  31005,
		Compactions: 1,
		Compacted:   []model.RunCompaction{compactedAt(71, 31500, 4000, "auto")},
	})
	// The totals are still the session's.
	if u.CacheWrite != 20000+3000+30000+4500+500 {
		t.Fatalf("CacheWrite = %d, want the session's", u.CacheWrite)
	}

	// A source opened for the resumed run counts the same.
	src := &claudeSource{path: path, usage: newClaudeUsageTally(unpricedClaude, "", ctxAt(70), time.Time{})}
	live, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if live.Context == nil || !live.Context.Equal(*u.Context) {
		t.Fatalf("live Context = %+v, want %+v", live.Context, u.Context)
	}

	// A run that ended before the compaction does not see it.
	early, _, err := ClaudeLogUsage(context.Background(), path, time.Time{}, ctxAt(70), unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	if early.Context == nil || early.Context.Calls != 3 || early.Context.Compactions != 0 || early.Context.CacheRewrites != 1 {
		t.Fatalf("Context up to minute 70 = %+v", early.Context)
	}
}

func TestClaudeContextNilBeforeACall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, []byte(`{"type":"user","uuid":"u-1","message":{"role":"user","content":"hi"}}`+"\n"))
	u, err := tokenSource(path).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.Context != nil {
		t.Fatalf("Context = %+v, want nil", u.Context)
	}
}

// The figures returned are a copy: a later scan does not change them.
func TestClaudeContextResultIsACopy(t *testing.T) {
	path := claudeContextLog(t, 0)
	src := tokenSource(path)
	first, err := src.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, claudeUsageRecordAt(ctxAt(80), "f", "msg_f", "claude-opus-4-5", 5, 40, 0, 5000, 100))
	if _, err := src.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if first.Context.Calls != 5 || first.Context.Compacted[0].AfterTokens != 4505 {
		t.Fatalf("earlier figures changed: %+v", first.Context)
	}
}

func codexTokenCount(at time.Time, total, lastIn, lastCached, lastTotal int64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"output_tokens":%d,"total_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":0,"total_tokens":%d},"model_context_window":400000}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), total, total/10, total+total/10, lastIn, lastCached, lastTotal)
}

// A Codex compaction is a compacted record, a token count of the history it
// left and a context_compacted event: one compaction.
func TestCodexContextCountsCompactionsOnceAndRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeFile(t, path, []byte(
		`{"timestamp":"2026-12-01T09:00:00Z","type":"turn_context","payload":{"model":"model-a"}}`+"\n"+
			codexTokenCount(ctxAt(0), 10000, 10000, 0, 10100)+
			codexTokenCount(ctxAt(1), 22000, 12000, 10000, 12100)+
			// The cache missed most of the prompt.
			codexTokenCount(ctxAt(90), 72000, 50000, 2000, 50100)+
			fmt.Sprintf(`{"timestamp":%q,"type":"compacted","payload":{"message":"","replacement_history":[]}}`+"\n", ctxAt(91).Format(time.RFC3339))+
			codexTokenCount(ctxAt(91), 72000, 0, 0, 3000)+
			fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"context_compacted"}}`+"\n", ctxAt(91).Format(time.RFC3339))+
			codexTokenCount(ctxAt(92), 76000, 4000, 0, 4100),
	))
	u, err := CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, nil)
	if err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertContext(t, u.Context, model.RunContext{
		Calls:       4,
		StartTokens: 10000, StartCachedTokens: 0,
		PeakTokens:  50000,
		Compactions: 1,
		Compacted:   []model.RunCompaction{compactedAt(91, 50000, 3000, "")},
		// The first call after the compaction is a new context.
		CacheRewrites: 1, CacheRewriteTokens: 48000,
	})

	// A source opened with Since counts from then on.
	src := &codexSource{path: path, since: ctxAt(90)}
	live, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	assertContext(t, live.Context, model.RunContext{
		Calls:       2,
		StartTokens: 50000, StartCachedTokens: 2000,
		PeakTokens:  50000,
		Compactions: 1,
		Compacted:   []model.RunCompaction{compactedAt(91, 50000, 3000, "")},
	})
}

func TestRunContextListsTheFirstCompactions(t *testing.T) {
	var c contextTally
	for i := range model.RunContextMaxCompactions + 5 {
		c.call(time.Time{}, int64(1000+i), 0)
		c.compact(time.Time{}, 0, 0, "auto")
	}
	got := c.result()
	if got.Compactions != model.RunContextMaxCompactions+5 || len(got.Compacted) != model.RunContextMaxCompactions {
		t.Fatalf("Compactions = %d, listed %d", got.Compactions, len(got.Compacted))
	}
	if got.Compacted[0].BeforeTokens != 1000 || got.Compacted[0].AfterTokens != 1001 {
		t.Fatalf("first compaction = %+v, want 1000 -> 1001", got.Compacted[0])
	}
}
