package transcript

import (
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// contextTally follows how a session's main conversation uses its context:
// the prompt of each model call, and the compactions between them. It
// counts only what was recorded from since on, so a run that resumed a
// session counts its own calls; a record without a time always counts.
//
// A call whose context had been cached, yet sends more than half of its
// prompt uncached, is a cache rewrite. The first call counted and the first
// after a compaction start a new context, so they are never one.
//
// The zero value is ready to use and counts from the session's start.
type contextTally struct {
	since time.Time

	u model.RunContext
	// warm is set by a call and cleared by a compaction: the next call's
	// context was sent before.
	warm bool
	// lastPrompt is the newest call's prompt, counted or not: the size a
	// compaction without a size of its own started from.
	lastPrompt int64
	// open is the position in u.Compacted, counted from 1, of the newest
	// compaction while its size after is unknown, and 0 otherwise.
	open int
	// settled is set from a compaction until the next call, so the two
	// records Codex writes of one compaction count once.
	settled bool
}

// before reports whether a record written at at precedes the run.
func (c *contextTally) before(at time.Time) bool {
	return !c.since.IsZero() && !at.IsZero() && at.Before(c.since)
}

// call counts one model call of the main conversation: its whole prompt and
// the part of it read from the cache.
func (c *contextTally) call(at time.Time, prompt, cached int64) {
	if prompt <= 0 {
		return
	}
	c.lastPrompt = prompt
	c.settled = false
	if c.before(at) {
		return
	}
	cached = min(max(cached, 0), prompt)
	c.u.Calls++
	if c.u.Calls == 1 {
		c.u.StartTokens, c.u.StartCachedTokens = prompt, cached
	}
	c.u.PeakTokens = max(c.u.PeakTokens, prompt)
	if uncached := prompt - cached; c.warm && uncached*2 > prompt {
		c.u.CacheRewrites++
		c.u.CacheRewriteTokens += uncached
	}
	c.warm = true
	c.sized(prompt)
}

// grow raises the figures of a call already counted whose later record
// reports a larger prompt. Claude repeats a call's usage on each of its
// records; the prompt does not change between them in practice.
func (c *contextTally) grow(prompt int64) {
	if prompt > c.u.PeakTokens && c.u.Calls > 0 {
		c.u.PeakTokens = prompt
	}
}

// compact counts a compaction. before is the context it started from, zero
// for the newest call's prompt; after is the context it left, zero while
// unknown, in which case the next size reported (sized) fills it.
func (c *contextTally) compact(at time.Time, before, after int64, trigger string) {
	if c.before(at) {
		return
	}
	c.settled = true
	c.warm = false
	if before <= 0 {
		before = c.lastPrompt
	}
	c.u.Compactions++
	c.open = 0
	if len(c.u.Compacted) >= model.RunContextMaxCompactions {
		return
	}
	cp := model.RunCompaction{BeforeTokens: before, AfterTokens: max(after, 0), Trigger: trigger}
	if !at.IsZero() {
		utc := at.UTC()
		cp.At = &utc
	}
	c.u.Compacted = append(c.u.Compacted, cp)
	if cp.AfterTokens == 0 {
		c.open = len(c.u.Compacted)
	}
}

// compactOnce is compact for a log that marks one compaction with more than
// one record: a second mark before the next call is the same compaction.
func (c *contextTally) compactOnce(at time.Time, before, after int64, trigger string) {
	if c.settled {
		return
	}
	c.compact(at, before, after, trigger)
}

// sized gives the newest compaction whose size after is unknown the size
// the log reports next.
func (c *contextTally) sized(tokens int64) {
	if c.open == 0 || tokens <= 0 {
		return
	}
	c.u.Compacted[c.open-1].AfterTokens = tokens
	c.open = 0
}

// result returns the figures so far, nil before a call was counted. The
// list is a copy: the tally goes on filling its own.
func (c *contextTally) result() *model.RunContext {
	if c.u.Calls == 0 {
		return nil
	}
	out := c.u
	out.Compacted = slices.Clone(c.u.Compacted)
	return &out
}
