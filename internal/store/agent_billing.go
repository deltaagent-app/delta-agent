package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// runModelProviderSQL is the provider prefix of a task's model: the part
// before the first '/', when both sides are non-empty after trimming, else ”.
// It mirrors splitOpenCodeModel in the orchestrator. It needs the task as t
// in scope.
const runModelProviderSQL = `(CASE
	WHEN INSTR(TRIM(COALESCE(t.agent_model, '')), '/') > 1
	 AND INSTR(TRIM(COALESCE(t.agent_model, '')), '/') < LENGTH(TRIM(COALESCE(t.agent_model, '')))
	THEN SUBSTR(TRIM(COALESCE(t.agent_model, '')), 1, INSTR(TRIM(COALESCE(t.agent_model, '')), '/') - 1)
	ELSE '' END)`

// runBillingSQL is the billing mode a run's cost falls under: the mode its
// plan had when the attempt started, or, for a run that recorded none, the
// plan's current mode, or 'api_key' when the plan has none. The plan is the
// one that pays for the task's model, mirroring planAccount: Claude Code and
// Codex on opencode-go/<model> spend OpenCode Go (opencode, ”); OpenCode on
// opencode-go/<model> spends OpenCode Go (opencode, ”), on mistral/ or
// google/ spends that OpenCode provider account, on openai/ spends ChatGPT
// (codex, ”), and on claude-agent/<model> spends the task's Claude account
// ('default' or its account id); Claude's own models spend its account unless
// on opencode-go/. A run records its mode under r.agent_kind; the account is
// read from the task, so it needs the run as r and its task as t in scope.
//
// Spend limits count every mode but 'subscription'; a query that adds up
// spend for a limit selects this as a column and filters on it after the
// resumed-run deltas are taken over all of a task's runs.
const runBillingSQL = `COALESCE(r.billing, (
	SELECT b.billing FROM agent_billing b
	WHERE b.agent_kind = CASE
	      WHEN t.agent_kind IN ('claude', 'codex') AND ` + runModelProviderSQL + ` = 'opencode-go' THEN 'opencode'
	      WHEN t.agent_kind = 'opencode' AND ` + runModelProviderSQL + ` = 'claude-agent' THEN 'claude'
	      WHEN t.agent_kind = 'opencode' AND ` + runModelProviderSQL + ` IN ('opencode-go', 'mistral', 'google') THEN 'opencode'
	      WHEN t.agent_kind = 'opencode' AND ` + runModelProviderSQL + ` = 'openai' THEN 'codex'
	      ELSE t.agent_kind
	  END
	  AND b.account = CASE
	      WHEN (t.agent_kind = 'claude' AND ` + runModelProviderSQL + ` <> 'opencode-go')
	        OR (t.agent_kind = 'opencode' AND ` + runModelProviderSQL + ` = 'claude-agent')
	        THEN COALESCE(NULLIF(t.agent_account, ''), 'default')
	      WHEN t.agent_kind = 'opencode' AND ` + runModelProviderSQL + ` IN ('mistral', 'google')
	        THEN ` + runModelProviderSQL + `
	      ELSE ''
	  END
), 'api_key')`

// billingSplitSQL is two aggregate columns over a set of runs: the sum of
// their cost deltas that spend limits count (every billing mode but
// 'subscription'), then the subscription work's. A negative delta counts as
// zero. billing names a column holding runBillingSQL and delta one holding a
// run's cost increase over the attempt before it. Spend limits and Insights
// both add up through it, so their totals agree for the same window.
func billingSplitSQL(billing, delta string) string {
	return `TOTAL(CASE WHEN ` + billing + ` <> 'subscription' THEN MAX(` + delta + `, 0) END),
		TOTAL(CASE WHEN ` + billing + ` = 'subscription' THEN MAX(` + delta + `, 0) END)`
}

// ListAgentBilling returns every stored billing mode. Kind, Account, Billing
// and UpdatedAt are set; the orchestrator adds labels and plans.
func (s *Store) ListAgentBilling(ctx context.Context) ([]model.AgentBilling, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_kind, account, billing, updated_at
		FROM agent_billing ORDER BY agent_kind, account`)
	if err != nil {
		return nil, wrap("list agent billing", err)
	}
	defer rows.Close()
	out := make([]model.AgentBilling, 0)
	for rows.Next() {
		var (
			b       model.AgentBilling
			updated int64
		)
		if err := rows.Scan(&b.Kind, &b.Account, &b.Billing, &updated); err != nil {
			return nil, wrap("list agent billing", err)
		}
		at := fromMillis(updated)
		b.UpdatedAt = &at
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list agent billing", err)
	}
	return out, nil
}

// AgentBilling returns one account's billing mode, or "" when none is set.
func (s *Store) AgentBilling(ctx context.Context, kind, account string) (string, error) {
	var billing string
	err := s.db.QueryRowContext(ctx,
		`SELECT billing FROM agent_billing WHERE agent_kind = ? AND account = ?`, kind, account).
		Scan(&billing)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", wrapID("read agent billing", kind, err)
	}
	return billing, nil
}

// SetAgentBilling stores one account's billing mode. The caller validates
// the kind, the account and the mode.
func (s *Store) SetAgentBilling(ctx context.Context, kind, account, billing string, now time.Time) error {
	if !model.ValidBilling(billing) {
		return errors.New("store: set agent billing: unknown billing mode " + billing)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_billing (agent_kind, account, billing, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (agent_kind, account) DO UPDATE SET
		  billing = excluded.billing, updated_at = excluded.updated_at`,
		kind, account, billing, toMillis(now))
	if err != nil {
		return wrapID("set agent billing", kind, err)
	}
	return nil
}
