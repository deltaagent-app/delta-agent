package transcript

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// maxUsageLineBytes is the largest JSONL record scanned for token usage.
// Usage scans are independent of the read limit so a single large tool output
// does not make the accounting unreadable.
const maxUsageLineBytes = 32 << 20

// Usage is the token and cost accounting reported by an agent transcript.
//
// All counters are cumulative for the agent session, not for a single turn;
// Last alone describes one call. Sources that do not expose a figure leave it
// at zero.
type Usage struct {
	Input         int64
	Output        int64
	Reasoning     int64
	CacheRead     int64
	CacheWrite    int64
	CostUSD       float64
	Model         string
	ContextWindow int64
	// Last is the newest call of the main conversation. It is not stored
	// with the run's totals.
	Last LastCall
	// Context is how the main conversation used its context from the
	// source's RunRef.Since on, nil before a call or when the source cannot
	// tell. Unlike the counters it is the run's own, not the session's.
	Context *model.RunContext
}

// LastCall is the newest model call of a session's main conversation: the
// context the agent's next turn sends again, and how long ago its prompt
// cache was last refreshed.
type LastCall struct {
	// Prompt is the call's whole input: fresh, cache-read and cache-written
	// tokens. Zero when the source does not report a call's own usage.
	Prompt int64
	// At is when the call was recorded; zero when its record had no time.
	At time.Time
	// CacheTTL is how long the provider keeps the session's prompt cached
	// after a call, as the session's cache writes show (Claude: five
	// minutes or an hour). Zero when unknown.
	CacheTTL time.Duration
}

// UsageReader is implemented by sources that can report usage. The
// orchestrator type-asserts a Source to this interface and persists whatever
// the agent reports; sources without usage simply do not implement it.
type UsageReader interface {
	Usage(ctx context.Context) (Usage, error)
}

// ExitUsageReader is implemented by sources whose agent appends its closing
// totals to the log as it exits (Claude Code's cost-state record). That
// happens after the platform has ended the run, so the orchestrator polls
// ExitUsage for a short while until the record has landed.
type ExitUsageReader interface {
	UsageReader
	// ExitUsage returns what Usage returns, and whether the closing record
	// has been written after the session's last API call.
	ExitUsage(ctx context.Context) (Usage, bool, error)
}

var (
	_ ExitUsageReader = (*claudeSource)(nil)
	_ UsageReader     = (*codexSource)(nil)
	_ UsageReader     = (*opencodeSource)(nil)
	_ UsageReader     = (*opencodeV2Source)(nil)
	_ UsageReader     = (*agySource)(nil)
)
