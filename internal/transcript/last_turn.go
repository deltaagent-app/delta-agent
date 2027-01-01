package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// TurnEnd is how the last turn of a run's native log ended.
type TurnEnd struct {
	// Ended is set once the log holds the end of the turn. Without it the
	// turn still runs, or its end is not written yet.
	Ended bool `json:"ended,omitempty"`
	// Error is the error the turn ended in, such as a request the model
	// provider refused; "" for a turn that succeeded or was interrupted.
	Error string `json:"error,omitempty"`
}

// LastTurn reads how the last turn of a run's native log ended. Only OpenCode's
// log tells: it closes each turn with an idle row that carries the outcome.
// path is the transcript the run recorded and sessionID the agent session. An
// error wrapping ErrNoTranscript means there is no log to read (yet), and
// ErrUnsupportedAgent that kind's log does not tell.
func LastTurn(ctx context.Context, kind, path, sessionID string) (TurnEnd, error) {
	if err := ctx.Err(); err != nil {
		return TurnEnd{}, err
	}
	if kind != AgentOpenCode {
		return TurnEnd{}, fmt.Errorf("%w: %q", ErrUnsupportedAgent, kind)
	}
	if strings.TrimSpace(path) == "" {
		return TurnEnd{}, fmt.Errorf("%w: no transcript recorded for the run", ErrNoTranscript)
	}
	var end TurnEnd
	err := readOpenCodeSession(ctx, path, sessionID, func(tx *sql.Tx, _ bool) error {
		// Anything but a switch or an instruction after the idle row belongs
		// to a newer turn.
		var typ, data string
		err := tx.QueryRowContext(ctx, `
			SELECT type, data FROM session_message
			WHERE session_id = ? AND type NOT IN ('system', 'agent-switched', 'model-switched')
			ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&typ, &data)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("transcript: query opencode messages: %w", err)
		}
		if typ != "idle" {
			return nil
		}
		end.Ended = true
		var d opencodeV2Data
		if json.Unmarshal([]byte(data), &d) == nil && d.Outcome == opencodeFailed {
			end.Error = opencodeTurnError(d.Error)
		}
		return nil
	})
	return end, err
}
