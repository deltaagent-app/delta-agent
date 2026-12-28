package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
)

const claudeResetProgramID = "cedar_ember"

type claudeResetProgram struct {
	Eligible      bool       `json:"eligible"`
	CooldownUntil *time.Time `json:"cooldown_until"`
	Grants        []struct {
		ID        string     `json:"id"`
		Label     string     `json:"label"`
		Type      string     `json:"type"`
		Remaining int        `json:"resets_left"`
		UsableNow bool       `json:"usable_now"`
		Paused    bool       `json:"paused"`
		StartsAt  *time.Time `json:"starts_at"`
		EndsAt    *time.Time `json:"ends_at"`
	} `json:"grants"`
}

func claudeUsageURL(endpoint string) (string, error) {
	usage, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	params := usage.Query()
	params.Set(claudeResetProgramID, "1")
	params.Set("skip_spend", "1")
	usage.RawQuery = params.Encode()
	return usage.String(), nil
}

func claudeResets(program *claudeResetProgram, now time.Time) *ResetSummary {
	if program == nil {
		return nil
	}
	summary := &ResetSummary{Credits: []ResetCredit{}}
	cooldown := program.CooldownUntil != nil && program.CooldownUntil.After(now)
	for _, grant := range program.Grants {
		if grant.ID == "" || grant.Remaining <= 0 || (grant.EndsAt != nil && !grant.EndsAt.After(now)) {
			continue
		}
		label := "Usage reset"
		switch grant.Type {
		case "session":
			label = "5-hour reset"
		case "weekly":
			label = "Weekly reset"
		case "full":
			label = "Full reset"
		}
		started := grant.StartsAt == nil || !grant.StartsAt.After(now)
		credit := ResetCredit{
			ID: grant.ID, Label: firstNonEmpty(grant.Label, label), Remaining: grant.Remaining, ExpiresAt: grant.EndsAt,
			Redeemable: program.Eligible && grant.UsableNow && !grant.Paused && started && !cooldown,
		}
		if credit.Redeemable {
			summary.Available += credit.Remaining
		}
		summary.Credits = append(summary.Credits, credit)
	}
	return summary
}

func (c *Collector) redeemClaude(ctx context.Context, account Account, in RedeemInput) (Provider, error) {
	creds, held, err := c.claudeAuth(ctx, account)
	if err != nil {
		return Provider{}, resetCheck(err.Error())
	}
	// A held token that cannot read plan usage cannot redeem a reset either;
	// the reset the row offered was read with the same account's own sign-in.
	if held && c.heldUsageRefused(creds) && c.localUsageBlocked(ctx, account) == nil {
		if creds, err = c.localUsageCredentials(ctx, account); err != nil {
			return Provider{}, resetCheck(err.Error())
		}
		held = false
	}
	if _, err := findReset(c.readClaudeProvider(ctx, account, creds, held), in); err != nil {
		return Provider{}, err
	}
	base, err := url.Parse(c.claudeURL)
	if err != nil {
		return Provider{}, resetCheck("Claude usage could not be requested.")
	}
	base.Path, base.RawPath, base.RawQuery = "/api/oauth/profile", "", ""
	resp, err := c.claudeRequest(ctx, http.MethodGet, base.String(), creds, nil)
	var profile struct {
		Organization struct {
			UUID string `json:"uuid"`
		} `json:"organization"`
	}
	if err != nil || resp.status != http.StatusOK || json.Unmarshal(resp.body, &profile) != nil ||
		len(profile.Organization.UUID) != 36 || uuid.Validate(profile.Organization.UUID) != nil {
		return Provider{}, resetCheck("The Claude account's organization could not be verified.")
	}

	payload, _ := json.Marshal(map[string]string{
		"program": claudeResetProgramID, "grant_id": in.ResetID, "request_id": in.RequestID,
	})
	base.Path = "/api/organizations/" + profile.Organization.UUID + "/reset_rate_limits"
	resp, err = c.claudeRequest(ctx, http.MethodPost, base.String(), creds, bytes.NewReader(payload))
	if err != nil {
		return Provider{}, ErrResetUnknown
	}
	var result struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(resp.body, &result) != nil || result.Result == "" {
		switch resp.status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return Provider{}, resetConflict("Claude denied the reset for this account.")
		case http.StatusTooManyRequests:
			return Provider{}, resetConflict("Claude is rate limiting reset requests. Try again shortly.")
		default:
			return Provider{}, ErrResetUnknown
		}
	}
	switch result.Result {
	case "reset":
		next := c.readClaudeProvider(ctx, account, creds, held)
		if next.Status != StatusOK {
			next.Reason = "Reset used. Updated usage could not be read."
		}
		return next, nil
	case "already_used":
		return Provider{}, resetConflict("Claude reports that this reset was already used.")
	case "not_limited":
		return Provider{}, resetConflict("Claude reports that your usage does not qualify for this reset yet.")
	case "cooldown":
		return Provider{}, resetConflict("Claude has a cooldown before another reset can be used.")
	case "ineligible", "unavailable":
		return Provider{}, resetConflict("This Claude reset is no longer available.")
	default:
		return Provider{}, ErrResetUnknown
	}
}
