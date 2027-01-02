package api

import (
	"context"
	"net/http"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// NewLimitsCollector builds the plan-usage collector for the top bar and the
// limit-aware queue. It reports the configured agent platforms only, with
// every Claude account the orchestrator knows while Claude is configured.
func NewLimitsCollector(o *orchestrator.Orchestrator, version string) *limits.Collector {
	opts := limits.Options{
		Version:  version,
		Accounts: claudeLimitAccounts(o),
	}
	if o != nil {
		opts.Offline = o.Offline
		opts.Client = &http.Client{Timeout: 5 * time.Second, Transport: orchestrator.OutboundTransport{Offline: o.Offline}}
		opts.Kinds = o.ConfiguredAgentKinds
		opts.HeldLogins = o.HeldClaudeLogins
		opts.RunReports = o.ClaudeRunReports
	}
	return limits.New(opts)
}

// claudeLimitAccounts adapts the orchestrator's account list to the limits
// collector. The default account is skipped because the collector always reads
// it from its own ClaudeDir. Added accounts with an empty ConfigDir are kept:
// the collector reports them unavailable unless a held sign-in can pay for
// them. A read failure leaves only the default provider, which is preferable
// to failing the whole limits endpoint.
func claudeLimitAccounts(o *orchestrator.Orchestrator) func() []limits.Account {
	return func() []limits.Account {
		if o == nil {
			return nil
		}
		accounts, err := o.ClaudeAccountConfigs(context.Background())
		if err != nil {
			return nil
		}
		out := make([]limits.Account, 0, len(accounts))
		for _, account := range accounts {
			if account.Default {
				continue
			}
			out = append(out, limits.Account{
				ID:        account.ID,
				Label:     account.Label,
				ConfigDir: account.ConfigDir,
			})
		}
		return out
	}
}

// handleListClaudeAccounts returns the default account followed by every
// additional Claude account.
func (s *Server) handleListClaudeAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.orch.ListClaudeAccounts(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

// handleCreateClaudeAccount adds a Claude account by its config directory, or
// a config-less account that runs only with a stored sign-in when config_dir
// is empty and label is set.
func (s *Server) handleCreateClaudeAccount(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ClaudeAccountInput
	if !decode(w, r, &in) {
		return
	}
	account, err := s.orch.CreateClaudeAccount(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, account)
}

// handleSetClaudeAccountFolder gives an account without a config directory the
// folder Claude Code is signed in to for it. An account that has one answers
// 409.
func (s *Server) handleSetClaudeAccountFolder(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ClaudeAccountFolderInput
	if !decode(w, r, &in) {
		return
	}
	account, err := s.orch.SetClaudeAccountFolder(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, account)
}

// handleDeleteClaudeAccount removes an additional account and its held sign-in.
// The default account is refused.
func (s *Server) handleDeleteClaudeAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteClaudeAccount(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleListAgentBilling lists every agent account with its billing mode.
func (s *Server) handleListAgentBilling(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.orch.ListAgentBilling(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

// handleSetAgentBilling chooses one account's billing mode.
func (s *Server) handleSetAgentBilling(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentBillingInput
	if !decode(w, r, &in) {
		return
	}
	account, err := s.orch.SetAgentBilling(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, account)
}
