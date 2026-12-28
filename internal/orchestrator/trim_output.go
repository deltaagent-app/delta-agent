package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The tool output trim ([storage] trim_tool_output_days). Command output and
// files an agent read make up most of the stored conversation text, and
// nothing reads them back once a task has finished: a hand-back, a move, a
// follow-up and a revived run read the agents' own replies, or the agent's
// own session. So, that many days after a task finished, each of its tool
// results over 4 KB keeps its first and last kilobyte around a line that
// says how much went, and a note (content_msg) the conversation shows. The
// task, its timeline, its costs and the rest of its conversation stay.
//
// The pass runs in the retention loop: at boot, daily, and at once when the
// setting turns on or changes. It rewrites a task's results in pieces with
// their search rows, pausing between pieces so the store's one connection
// serves everything else in between, marks each task it has been through,
// and ends by merging the message search index, which takes the replaced
// text out of it. It calls neither herdr nor git.

var msgOutputTrimmed = i18n.Define("server.message.outputTrimmed",
	"Delta Agent trimmed {size} from the middle of this output {days, plural, one {# day} other {# days}} after the task finished.",
	"Note on a tool result in a task's conversation; the first and last kilobyte of the output are kept. {size} is a size such as 340 KB.")

const (
	// trimKeepBytes is how much of a tool result's start, and of its end,
	// the trim keeps.
	trimKeepBytes = 1 << 10
	// trimOverBytes is the size a tool result must exceed to be cut. On
	// the database the trim was measured on, results over 4 KB held 461 of
	// the 472 MB a cut could save; the 10,000 between 2.6 and 4 KB would
	// save 11 MB.
	trimOverBytes = 4 << 10
	// trimTaskBatch is how many tasks one read lists.
	trimTaskBatch = 50
)

// The bounds of one rewrite and the minimum pause after it and after each
// merge step; each pause is at least as long as the rewrite or merge step
// held the store's connection. One rewrite takes at most trimChunkRows
// results and trimChunkBytes of their text, or one longer result alone:
// measured, a piece of 32 results or 1 MiB took at most 140 ms.
// trimMergePages bounds one step of the index merge (under 50 ms for 500
// pages). Vars so tests can change them.
var (
	trimChunkRows        = 32
	trimChunkBytes int64 = 1 << 20
	trimPause            = 20 * time.Millisecond
	trimMergePages       = 500
)

// trimTotals counts one pass.
type trimTotals struct {
	tasks int
	rows  int
	saved int64
}

// runOutputTrim performs one trim pass. Errors are logged, never fatal: the
// next pass carries on where this one stopped, as a task is marked only
// once its results are all cut.
func (o *Orchestrator) runOutputTrim(ctx context.Context) {
	days := o.conf().Storage.TrimToolOutputDays
	if days <= 0 || o.st == nil {
		return
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	var (
		total trimTotals
		after *store.TrimTask
	)
	defer func() {
		if total.rows > 0 {
			o.log.Info("trim: tool output trimmed", "tasks", total.tasks, "results", total.rows,
				"bytes", total.saved, "cutoff", cutoff)
			_ = o.mergeMessageSearch(ctx, "trim", trimPause)
		}
	}()
	for {
		tasks, err := o.st.TrimTasks(ctx, cutoff, after, trimTaskBatch)
		if err != nil {
			if ctx.Err() == nil {
				o.log.Warn("trim: list finished tasks", "err", err)
			}
			return
		}
		for i := range tasks {
			after = &tasks[i]
			got, err := o.trimTask(ctx, tasks[i], cutoff, days)
			if got.Rows > 0 {
				total.tasks++
				total.rows += got.Rows
				total.saved += got.Saved
			}
			switch {
			case errors.Is(err, store.ErrTaskChanged):
				// Revived meanwhile: trimmed again once it is old again.
				o.log.Debug("trim: task left, it is no longer finished", "task", tasks[i].ID)
			case err != nil:
				if ctx.Err() == nil {
					o.log.Warn("trim: tool output of task", "task", tasks[i].ID, "err", err)
				}
				return
			}
		}
		if len(tasks) < trimTaskBatch {
			return
		}
	}
}

// trimTask cuts the long tool results of one task and marks it trimmed. It
// records what it cut on the task's timeline, also when it stops part way,
// shutdown included: the rewrites it counts are committed.
func (o *Orchestrator) trimTask(ctx context.Context, task store.TrimTask, cutoff time.Time, days int) (store.TrimResult, error) {
	var total store.TrimResult
	defer func() {
		if total.Rows > 0 {
			o.timeline(context.WithoutCancel(ctx), task.ID, "", "task.output_trimmed", map[string]any{
				"results": total.Rows, "bytes": total.Saved, "days": days,
			})
		}
	}()
	outputs, err := o.st.TrimOutputs(ctx, task.ID, trimOverBytes)
	if err != nil {
		return total, err
	}
	cut := trimCut(days)
	for len(outputs) > 0 {
		n := trimChunk(outputs)
		ids := make([]int64, n)
		for i := range ids {
			ids[i] = outputs[i].RowID
		}
		writeStart := time.Now()
		got, err := o.st.TrimRewrite(ctx, task.ID, cutoff, trimOverBytes, ids, cut)
		writeTook := time.Since(writeStart)
		total.Rows += got.Rows
		total.Saved += got.Saved
		if err != nil {
			return total, err
		}
		outputs = outputs[n:]
		if err := pacePause(ctx, trimPause, writeTook); err != nil {
			return total, err
		}
	}
	if _, err := o.st.MarkOutputTrimmed(ctx, task.ID, task.FinishedAt, time.Now().UTC()); err != nil {
		return total, err
	}
	return total, nil
}

// trimChunk returns how many of outputs, from the first, one rewrite takes:
// at most trimChunkRows of them and trimChunkBytes of their text, and at
// least one.
func trimChunk(outputs []store.TrimOutput) int {
	var size int64
	for i, out := range outputs {
		if i == trimChunkRows {
			return i
		}
		size += out.Bytes
		if size > trimChunkBytes && i > 0 {
			return i
		}
	}
	return len(outputs)
}

// trimCut words the trim of a tool result for a pass that trims after days
// days: its first and last trimKeepBytes, each cut back to whole characters,
// around a line that says how much went, and the note that marks it. Image
// blocks become their placeholders first: one cut in half is no longer one
// the image cleanup (message_images.go) recognises, and a row that is mostly
// image is left whole for that cleanup.
func trimCut(days int) store.TrimCut {
	return func(content string) (string, *i18n.Msg, bool) {
		content, _ = transcript.ReplaceImageBlocks(content)
		if len(content) <= trimOverBytes {
			return "", nil, false
		}
		head := trimKeepBytes
		for head > 0 && !utf8.RuneStart(content[head]) {
			head--
		}
		tail := len(content) - trimKeepBytes
		for tail < len(content) && !utf8.RuneStart(content[tail]) {
			tail++
		}
		size := trimSize(int64(tail - head))
		cut := content[:head] + "\n\n[… " + size + " trimmed …]\n\n" + content[tail:]
		return cut, msgOutputTrimmed.Msg(i18n.Args{"size": size, "days": days}), true
	}
}

// trimSize words a number of bytes as KB or MB.
func trimSize(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d KB", max(1, (n+1<<9)>>10))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// mergeMessageSearch merges the message search index's segments in bounded
// steps until none is left to merge, pausing between steps for at least as
// long as the step held the store's connection. FTS5's ordinary delete, which
// the trim and image cleanup use, leaves the replaced text's terms in the
// index; the merge drops them and frees their pages for new messages. It
// returns nil once no segment is left to merge, ctx.Err() on cancellation, or
// the store's error; a later pass starts it again. prefix names the caller in
// log lines.
func (o *Orchestrator) mergeMessageSearch(ctx context.Context, prefix string, minPause time.Duration) error {
	started := time.Now()
	steps := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		stepStart := time.Now()
		worked, err := o.st.MergeMessageSearch(ctx, trimMergePages, steps == 0)
		stepTook := time.Since(stepStart)
		if err != nil {
			if ctx.Err() == nil {
				o.log.Warn(prefix+": merge the message search index", "steps", steps, "err", err)
			}
			return err
		}
		steps++
		if !worked {
			break
		}
		if err := pacePause(ctx, minPause, stepTook); err != nil {
			return err
		}
	}
	o.log.Info(prefix+": message search index merged", "steps", steps, "took", time.Since(started).Round(time.Millisecond))
	return nil
}
