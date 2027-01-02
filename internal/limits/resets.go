package limits

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ResetSummary reports one-time reset credits independently of scheduled resets.
type ResetSummary struct {
	Available int           `json:"available"`
	Credits   []ResetCredit `json:"credits"`
}

type ResetCredit struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Description string     `json:"description,omitempty"`
	Remaining   int        `json:"remaining"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Redeemable  bool       `json:"redeemable"`
	next        bool
}

type RedeemInput struct {
	Kind      string `json:"kind"`
	Account   string `json:"account"`
	ResetID   string `json:"reset_id"`
	Remaining int    `json:"remaining"`
	RequestID string `json:"request_id"`
}

var (
	ErrResetInvalid     = errors.New("Invalid usage reset request")
	ErrResetUnavailable = errors.New("Usage reset unavailable")
	ErrResetCheck       = errors.New("Usage resets could not be checked")
	ErrResetUnknown     = errors.New("The reset result could not be verified. Refresh usage before using another reset.")
)

// ErrClaudeReset refuses a Claude reset: only Claude itself uses one.
var ErrClaudeReset = fmt.Errorf("%w. Use a Claude usage reset in Claude: type /usage in Claude Code, or open Settings > Usage on claude.ai.", ErrResetUnavailable)

func resetConflict(message string) error {
	return fmt.Errorf("%w. %s", ErrResetUnavailable, message)
}

func resetCheck(message string) error {
	return fmt.Errorf("%w. %s", ErrResetCheck, message)
}

func findReset(provider Provider, in RedeemInput) (ResetCredit, error) {
	if provider.Status != StatusOK || provider.Resets == nil {
		reason := firstNonEmpty(provider.Reason, "The provider did not report available resets.")
		return ResetCredit{}, resetCheck(reason)
	}
	for _, credit := range provider.Resets.Credits {
		if credit.ID == in.ResetID && credit.Redeemable && credit.Remaining == in.Remaining {
			return credit, nil
		}
	}
	return ResetCredit{}, resetConflict("This reset changed. Refresh usage to see current resets.")
}

// Redeem uses one selected credit and caches the provider's fresh readings.
// The same lock orders polls and reset requests, including requests from
// multiple browsers.
func (c *Collector) Redeem(ctx context.Context, in RedeemInput) (Provider, error) {
	if in.Kind == KindClaude {
		return Provider{}, ErrClaudeReset
	}
	if in.Kind != KindCodex || in.Account != "" ||
		len(in.ResetID) > 256 || strings.TrimSpace(in.ResetID) == "" ||
		in.Remaining < 1 || len(in.RequestID) != 36 || uuid.Validate(in.RequestID) != nil {
		return Provider{}, ErrResetInvalid
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.offline != nil && c.offline() {
		return Provider{}, ErrResetUnavailable
	}

	for _, plan := range c.plans() {
		if plan.kind != KindCodex {
			continue
		}
		provider, err := c.redeemCodex(ctx, in)
		if err != nil {
			// The reset state is uncertain: read again on the next poll.
			if prev := c.entries[plan.key]; prev.valid {
				prev.next = time.Time{}
				c.entries[plan.key] = prev
			}
			return Provider{}, err
		}
		c.entries[plan.key] = c.settle(provider, c.now())
		return provider, nil
	}
	return Provider{}, resetConflict("Codex is not a configured agent platform. Add it under Settings > Subscriptions.")
}
