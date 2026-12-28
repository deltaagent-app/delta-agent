package store

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Bake-offs for the threads of Agent mode: which of those an agent created
// are ready to compare, and its thread has not heard.

// ReadyAgentBakeOff is an undecided bake-off whose contenders have all
// settled once. TaskID is the contender its news is told on.
type ReadyAgentBakeOff struct {
	BakeOffID, TaskID, RunID string
	Action, Thread, Owner    string
	ThreadArchived           bool
	At                       time.Time
}

// UnheardBakeOffs are the ready bake-offs that are no news of their thread
// yet: those with a contender among ids, or every one without ids.
func (s *Store) UnheardBakeOffs(ctx context.Context, ids ...string) ([]ReadyAgentBakeOff, error) {
	const query = `SELECT b.id, k.id, ` + latestRun + `, a.id, t.id, coalesce(t.owner_user_id, '` + model.ActorOperator + `'), t.archived, b.ready_at
		FROM bake_off b
		JOIN agent_action a ON a.target_id = b.id AND a.name = 'create_bake_off' AND a.state = 'done'
		JOIN agent_thread t ON t.id = a.thread_id
		JOIN task k ON k.id = (SELECT c.id FROM task c WHERE c.bake_off_id = b.id ORDER BY c.created_at, c.rowid LIMIT 1)
		WHERE b.ready_at IS NOT NULL AND b.decision IS NULL
		AND NOT EXISTS (SELECT 1 FROM agent_follow_up f WHERE f.event = '` + model.FollowUpBakeOff + `:' || b.id AND f.thread_id = t.id)`
	if len(ids) == 0 {
		return s.unheardBakeOffs(ctx, query)
	}
	var out []ReadyAgentBakeOff
	seen := map[string]bool{}
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		found, err := s.unheardBakeOffs(ctx, query+` AND b.id IN (SELECT c.bake_off_id FROM task c WHERE c.id IN (`+placeholders(len(chunk))+`))`, args...)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			if !seen[f.BakeOffID] {
				seen[f.BakeOffID] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

func (s *Store) unheardBakeOffs(ctx context.Context, query string, args ...any) ([]ReadyAgentBakeOff, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list bake-offs for threads", err)
	}
	defer rows.Close()
	var out []ReadyAgentBakeOff
	for rows.Next() {
		var b ReadyAgentBakeOff
		var at int64
		if err := rows.Scan(&b.BakeOffID, &b.TaskID, &b.RunID, &b.Action, &b.Thread, &b.Owner, &b.ThreadArchived, &at); err != nil {
			return nil, wrap("list bake-offs for threads", err)
		}
		b.At = fromMillis(at)
		out = append(out, b)
	}
	return out, wrapNonNil("list bake-offs for threads", rows.Err())
}
