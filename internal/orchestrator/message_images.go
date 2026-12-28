package orchestrator

import (
	"context"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Stored tool results written before the transcript adapters replaced image
// blocks with placeholders can still hold hundreds of megabytes of base64
// pixels. CleanupMessageImages rewrites those rows once, a page at a time,
// with their message_fts rows: the row rewrite keeps secure_delete so the old
// bytes leave the table's cells and pages, while the old search row is
// dropped with FTS5's ordinary delete and the pass merges the search index at
// the end to drop its terms in bounded steps (MergeMessageSearch). Each read
// and rewrite is followed by a pause at least as long as it held the store's
// one connection, so the API and transcript tailers keep getting it in
// between, and the scan cursor is saved after each page so a restart resumes
// where it stopped. A backup taken before the pass keeps the images.

const messageImageBackfillName = "message-images-v1"

// messageImagePageSize is how many messages one page reads. A var so tests
// can page through a few rows.
var messageImagePageSize = 100

// messageImagePause is the minimum pause after each page read, rewritten
// chunk and merge step so the API and transcript tailers keep the store's one
// connection; each pause is at least as long as the call it follows. Setting
// it to 0 disables pacing (tests).
var messageImagePause = 20 * time.Millisecond

// messageImageProgressEvery bounds how often the pass logs progress. A var so
// tests can log every page.
var messageImageProgressEvery = 5 * time.Second

// ImageCleanupReport is what CleanupMessageImages did in one pass.
type ImageCleanupReport struct {
	Scanned   int
	Rewritten int
	// Reclaimed is the number of content bytes replaced by placeholders.
	Reclaimed int64
}

// CleanupMessageImages replaces image blocks in stored message content with
// text placeholders, rewrites their search rows and marks the one-time
// backfill done. It is idempotent and resumes after an interrupted pass from
// the saved scan cursor; once marked done it returns an empty report without
// scanning.
func (o *Orchestrator) CleanupMessageImages(ctx context.Context) (ImageCleanupReport, error) {
	var rep ImageCleanupReport
	done, err := o.st.BackfillDone(ctx, messageImageBackfillName)
	if err != nil {
		return rep, err
	}
	if done {
		return rep, nil
	}
	after, err := o.st.BackfillCursor(ctx, messageImageBackfillName)
	if err != nil {
		return rep, err
	}
	needsMerge, err := o.st.BackfillNeedsMerge(ctx, messageImageBackfillName)
	if err != nil {
		return rep, err
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	start := time.Now()
	o.log.Info("message image cleanup started", "after", after, "page_rows", messageImagePageSize)
	lastProgress := start
	logProgress := func(at int64, saved bool) {
		if messageImageProgressEvery > 0 && time.Since(lastProgress) < messageImageProgressEvery {
			return
		}
		attrs := []any{
			"scanned", rep.Scanned,
			"rewritten", rep.Rewritten,
			"reclaimed_bytes", rep.Reclaimed,
			"elapsed", time.Since(start).Round(time.Millisecond).String(),
		}
		if saved {
			attrs = append([]any{"after", at}, attrs...)
		} else {
			attrs = append([]any{"rowid", at}, attrs...)
		}
		o.log.Info("message image cleanup progress", attrs...)
		lastProgress = time.Now()
	}
	for {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		readStart := time.Now()
		batch, err := o.st.ScrubPage(ctx, store.ScrubMessages, store.ScrubQuery{
			After: after,
			Limit: messageImagePageSize,
		})
		readTook := time.Since(readStart)
		if err != nil {
			return rep, err
		}
		if err := pacePause(ctx, messageImagePause, readTook); err != nil {
			return rep, err
		}
		rep.Scanned += len(batch.Rows)
		var changed []store.ScrubRow
		for _, row := range batch.Rows {
			if len(row.Fields) == 0 {
				return rep, fmt.Errorf("message %d has no content field", row.RowID)
			}
			content, ok := transcript.ReplaceImageBlocks(row.Fields[0])
			if !ok {
				continue
			}
			rep.Reclaimed += int64(len(row.Fields[0]) - len(content))
			row.Fields[0] = content
			changed = append(changed, row)
		}
		for len(changed) > 0 {
			n := scrubChunk(store.ScrubMessages, changed)
			if n <= 0 || n > len(changed) {
				n = len(changed)
			}
			if !needsMerge {
				if err := o.st.MarkBackfillNeedsMerge(ctx, messageImageBackfillName); err != nil {
					return rep, err
				}
				needsMerge = true
			}
			rewriteStart := time.Now()
			ids, err := o.st.ScrubRewriteOrdinary(ctx, store.ScrubMessages, changed[:n])
			rewriteTook := time.Since(rewriteStart)
			if err != nil {
				return rep, err
			}
			lastID := changed[n-1].RowID
			rep.Rewritten += len(ids)
			changed = changed[n:]
			if err := pacePause(ctx, messageImagePause, rewriteTook); err != nil {
				return rep, err
			}
			logProgress(lastID, false)
		}
		after = batch.Next
		if err := o.st.SaveBackfillCursor(ctx, messageImageBackfillName, after); err != nil {
			return rep, err
		}
		logProgress(after, true)
		if batch.Done {
			break
		}
	}
	if needsMerge {
		o.log.Info("message image cleanup: merging message search index",
			"scanned", rep.Scanned, "rewritten", rep.Rewritten, "reclaimed_bytes", rep.Reclaimed)
		if err := o.mergeMessageSearch(ctx, "message image cleanup", messageImagePause); err != nil {
			return rep, err
		}
	}
	if err := o.st.MarkBackfillDone(ctx, messageImageBackfillName); err != nil {
		return rep, err
	}
	// The write-ahead log still holds the old pages until it is checkpointed.
	o.st.ScrubCheckpoint(ctx)
	o.log.Info("message image cleanup done",
		"scanned", rep.Scanned,
		"rewritten", rep.Rewritten,
		"reclaimed_bytes", rep.Reclaimed,
		"took", time.Since(start).Round(time.Millisecond).String())
	return rep, nil
}

// StartMessageImageCleanup runs CleanupMessageImages once at boot in the
// background. A pass cut short by a restart resumes on the next boot; Close
// cancels it and waits for it to stop writing.
func (o *Orchestrator) StartMessageImageCleanup(ctx context.Context) {
	o.mu.Lock()
	if o.closed || o.imageCleanupCancel != nil {
		o.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	o.imageCleanupCancel = cancel
	o.imageCleanupWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.imageCleanupWG.Done()
		if _, err := o.CleanupMessageImages(runCtx); err != nil {
			if runCtx.Err() == nil {
				o.log.Warn("message image cleanup failed; it resumes next boot", "err", err)
			} else {
				o.log.Info("message image cleanup stopped; it resumes next boot")
			}
		}
	}()
}

// waitImageCleanup joins the cleanup after Close canceled it, bounded like
// the secret scrub so a wedged database cannot block shutdown forever.
func (o *Orchestrator) waitImageCleanup() {
	done := make(chan struct{})
	go func() {
		o.imageCleanupWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(scrubCloseWait):
		o.log.Warn("message image cleanup: shutdown wait timed out", "wait", scrubCloseWait)
	}
}
