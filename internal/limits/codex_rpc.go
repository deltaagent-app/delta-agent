package limits

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

const codexReadLimits = "account/rateLimits/read"

type codexRPC struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.WriteCloser
	writer *json.Encoder
	reader *json.Decoder
	id     int
}

func (c *Collector) startCodexRPC(ctx context.Context, timeout time.Duration) (*codexRPC, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	cmd := c.codexCommand(ctx)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	rpc := &codexRPC{
		cmd: cmd, cancel: cancel, stdin: stdin,
		writer: json.NewEncoder(stdin), reader: json.NewDecoder(stdout),
	}
	err = rpc.call("initialize", map[string]any{
		"clientInfo": map[string]string{"name": "platform", "title": "Delta Agent", "version": "1"},
	}, nil)
	if err == nil {
		err = rpc.writer.Encode(map[string]string{"method": "initialized"})
	}
	if err != nil {
		rpc.close()
		return nil, err
	}
	return rpc, nil
}

func (rpc *codexRPC) close() {
	_ = rpc.stdin.Close()
	rpc.cancel()
	_ = rpc.cmd.Wait()
}

func (rpc *codexRPC) call(method string, params any, result any) error {
	rpc.id++
	id := strconv.Itoa(rpc.id)
	request := struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{rpc.id, method, params}
	if err := rpc.writer.Encode(request); err != nil {
		return err
	}
	for {
		var reply struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct{}       `json:"error"`
		}
		if err := rpc.reader.Decode(&reply); err != nil {
			return err
		}
		if reply.Method != "" || string(reply.ID) != id {
			continue
		}
		if reply.Error != nil || len(reply.Result) == 0 {
			return errors.New("Codex app-server request failed")
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(reply.Result, result)
	}
}

type codexLiveWindow struct {
	UsedPercent   float64 `json:"usedPercent"`
	WindowMinutes int     `json:"windowDurationMins"`
	ResetsAt      int64   `json:"resetsAt"`
}

func (w *codexLiveWindow) rateWindow() *codexRateWindow {
	if w == nil {
		return nil
	}
	return &codexRateWindow{UsedPercent: w.UsedPercent, WindowMinutes: w.WindowMinutes, ResetsAt: w.ResetsAt}
}

type codexLiveLimits struct {
	Primary   *codexLiveWindow `json:"primary"`
	Secondary *codexLiveWindow `json:"secondary"`
	PlanType  string           `json:"planType"`
}

func (c *Collector) readCodexProvider(rpc *codexRPC) (Provider, error) {
	var live struct {
		AccountID  string                     `json:"accountId"`
		RateLimits *codexLiveLimits           `json:"rateLimits"`
		ByLimitID  map[string]codexLiveLimits `json:"rateLimitsByLimitId"`
		Resets     *struct {
			Available int `json:"availableCount"`
			Credits   []struct {
				ID          string `json:"id"`
				Status      string `json:"status"`
				Title       string `json:"title"`
				Description string `json:"description"`
				ExpiresAt   int64  `json:"expiresAt"`
			} `json:"credits"`
		} `json:"rateLimitResetCredits"`
	}
	if err := rpc.call(codexReadLimits, nil, &live); err != nil {
		return Provider{}, err
	}
	if limits, ok := live.ByLimitID["codex"]; ok {
		live.RateLimits = &limits
	}
	if live.RateLimits == nil {
		return Provider{}, errors.New("Codex app-server did not report rate limits")
	}
	limits := live.RateLimits
	at := c.now().UTC()
	provider := Provider{
		Kind: KindCodex, Label: "Codex", Plan: displayPlan(limits.PlanType), Status: StatusOK,
		Windows:   codexWindows(&codexRateLimits{Primary: limits.Primary.rateWindow(), Secondary: limits.Secondary.rateWindow()}),
		UpdatedAt: &at,
	}
	if live.Resets != nil {
		summary := &ResetSummary{Available: max(0, live.Resets.Available), Credits: []ResetCredit{}}
		for _, credit := range live.Resets.Credits {
			expiry := secondsTime(credit.ExpiresAt)
			if credit.ID == "" || credit.Status != "available" || (expiry != nil && !expiry.After(at)) {
				continue
			}
			summary.Credits = append(summary.Credits, ResetCredit{
				ID: credit.ID, Label: firstNonEmpty(credit.Title, "Usage reset"), Description: credit.Description,
				ExpiresAt: expiry, Remaining: 1, Redeemable: true,
			})
		}
		// When only a count is available, the app server can select the
		// next credit. Bind that choice to the account and reviewed count.
		if summary.Available > 0 && live.Resets.Credits == nil && live.AccountID != "" {
			summary.Credits = append(summary.Credits, ResetCredit{
				ID:          fmt.Sprintf("next-%x", sha256.Sum256([]byte(live.AccountID))),
				Label:       "Next available reset",
				Description: "Codex will select one saved reset for this account.",
				Remaining:   summary.Available,
				Redeemable:  true,
				next:        true,
			})
		}
		provider.Resets = summary
	}
	return provider, nil
}

func (c *Collector) codex(ctx context.Context) Provider {
	if rpc, err := c.startCodexRPC(ctx, requestTimeout); err == nil {
		defer rpc.close()
		if provider, err := c.readCodexProvider(rpc); err == nil {
			return provider
		}
	}
	return c.codexTranscript(ctx)
}

func (c *Collector) redeemCodex(ctx context.Context, in RedeemInput) (Provider, error) {
	rpc, err := c.startCodexRPC(ctx, 3*requestTimeout)
	if err != nil {
		return Provider{}, resetCheck("Codex usage could not be checked.")
	}
	defer rpc.close()
	provider, err := c.readCodexProvider(rpc)
	if err != nil {
		return Provider{}, resetCheck("Codex usage could not be checked.")
	}
	credit, err := findReset(provider, in)
	if err != nil {
		return Provider{}, err
	}
	var result struct {
		Outcome string `json:"outcome"`
	}
	params := map[string]string{"idempotencyKey": in.RequestID}
	if !credit.next {
		params["creditId"] = credit.ID
	}
	if err := rpc.call("account/rateLimitResetCredit/consume", params, &result); err != nil {
		return Provider{}, ErrResetUnknown
	}
	switch result.Outcome {
	case "reset", "alreadyRedeemed":
		next, err := c.readCodexProvider(rpc)
		if err != nil {
			return unavailable(KindCodex, "Codex", "Reset used. Updated usage could not be read."), nil
		}
		return next, nil
	case "nothingToReset":
		return Provider{}, resetConflict("Codex reports that no usage window qualifies for this reset.")
	case "noCredit":
		return Provider{}, resetConflict("This Codex reset is no longer available.")
	default:
		return Provider{}, ErrResetUnknown
	}
}
