package transcript

import (
	"context"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/pricing"
)

// SessionFinder and LogUsageReader implementations for the built-in adapters.

var (
	_ SessionFinder  = (*claudeAdapter)(nil)
	_ SessionFinder  = (*codexAdapter)(nil)
	_ SessionFinder  = (*opencodeAdapter)(nil)
	_ SessionFinder  = (*agyAdapter)(nil)
	_ LogUsageReader = (*claudeAdapter)(nil)
	_ LogUsageReader = (*codexAdapter)(nil)
	_ LogUsageReader = (*opencodeAdapter)(nil)
	_ LogUsageReader = (*agyAdapter)(nil)
)

func (a *claudeAdapter) DetectLog(ref RunRef) (string, error) {
	if dir := strings.TrimSpace(ref.ConfigDir); dir != "" {
		return DetectClaudeLogIn(dir, ref.RepoPath, ref.AgentSessionID)
	}
	return DetectClaudeLog(a.home, ref.RepoPath, ref.AgentSessionID)
}

func (a *claudeAdapter) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	dir := strings.TrimSpace(ref.ConfigDir)
	if dir == "" {
		base, err := resolveHome(a.home)
		if err != nil {
			return "", "", err
		}
		dir = base + "/.claude"
	}
	return FindClaudeSessionByPrompt(dir, ref.RepoPath, prompt, from, until)
}

func (a *claudeAdapter) LogUsage(ctx context.Context, path, _ string, pricingProvider string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	u, _, err := ClaudeLogUsageWithProvider(ctx, path, pricingProvider, since, until, prices)
	return u, err
}

func (a *codexAdapter) DetectLog(ref RunRef) (string, error) {
	return DetectCodexLog(a.home, ref.RepoPath, ref.AgentSessionID)
}

func (a *codexAdapter) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	return FindCodexSessionByPrompt(a.home, ref.RepoPath, prompt, from, until)
}

func (a *codexAdapter) LogUsage(ctx context.Context, path, _ string, pricingProvider string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	return CodexLogUsageWithProvider(ctx, path, pricingProvider, since, until, prices)
}

func (a *opencodeAdapter) DetectLog(ref RunRef) (string, error) {
	return DetectOpenCodeDB(a.home, ref.RepoPath, ref.AgentSessionID)
}

func (a *opencodeAdapter) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	session, err := FindOpenCodeSessionByPrompt(a.home, ref.RepoPath, prompt, from, until)
	if err != nil {
		return "", "", err
	}
	path, err := DetectOpenCodeDB(a.home, ref.RepoPath, session)
	if err != nil {
		return session, "", err
	}
	return session, path, nil
}

func (a *opencodeAdapter) LogUsage(_ context.Context, path, sessionID, _ string, since, until time.Time, _ *pricing.Catalog) (Usage, error) {
	rc, err := OpenCodeLogContext(context.Background(), path, sessionID, since, until)
	return Usage{Context: rc}, err
}

func (a *agyAdapter) DetectLog(ref RunRef) (string, error) {
	return DetectAgyLog(a.home, ref.RepoPath, ref.AgentSessionID)
}

func (a *agyAdapter) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	return FindAgySessionByPrompt(a.home, ref.RepoPath, prompt, from, until)
}

func (a *agyAdapter) LogUsage(ctx context.Context, path, _, _ string, since, until time.Time, prices *pricing.Catalog) (Usage, error) {
	return AgyLogUsage(ctx, path, since, until, prices)
}
