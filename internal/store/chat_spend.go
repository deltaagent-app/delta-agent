package store

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ChatSpend is what one Agent chat turn, report job or scheduled run cost. It
// says nothing about whose chat it was or what it was about.
type ChatSpend struct {
	// StartedAt decides the day and month it counts in.
	StartedAt time.Time
	// Kind and Account are the plan that paid; Billing is the mode it was
	// billed under, empty when the plan has none yet.
	Kind, Account, Billing string
	CostUSD                float64
	// Automated is set for a run a schedule started by itself.
	Automated bool
}

// AddChatSpend records what a chat step cost, for the spend limits. Work on a
// subscription and work without a cost leave nothing.
func (s *Store) AddChatSpend(ctx context.Context, c ChatSpend) error {
	if !model.BillingCounted(c.Billing) || c.CostUSD <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_spend (started_at, agent_kind, account, billing, cost_usd, automated)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, ?)`,
		toMillis(c.StartedAt), c.Kind, c.Account, c.Billing, c.CostUSD, c.Automated)
	if err != nil {
		return wrap("add chat spend", err)
	}
	return nil
}

// ChatSpendBetween adds up the chat spend that limits count and that started
// in [from, to), of scheduled runs only when automated is set. A row without
// a billing mode follows its account's current one, as a run does.
func (s *Store) ChatSpendBetween(ctx context.Context, automated bool, from, to time.Time) (float64, error) {
	var sum float64
	err := s.db.QueryRowContext(ctx, `
		SELECT TOTAL(c.cost_usd) FROM chat_spend c
		WHERE c.started_at >= ? AND c.started_at < ? AND (? = 0 OR c.automated = 1)
		  AND COALESCE(c.billing, (
		      SELECT b.billing FROM agent_billing b
		      WHERE b.agent_kind = c.agent_kind AND b.account = c.account
		  ), 'api_key') <> 'subscription'`,
		toMillis(from), toMillis(to), automated).Scan(&sum)
	if err != nil {
		return 0, wrap("read chat spend", err)
	}
	return sum, nil
}

// PruneChatSpend drops chat spend that started before before.
func (s *Store) PruneChatSpend(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_spend WHERE started_at < ?`, toMillis(before))
	if err != nil {
		return 0, wrap("prune chat spend", err)
	}
	return res.RowsAffected()
}
