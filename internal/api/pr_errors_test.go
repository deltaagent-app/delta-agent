package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Each refusal of Open PR / Open MR has its own code, so the UI can say which
// CLI is missing or signed out.
func TestPullRequestErrorCodes(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler)}
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{orchestrator.ErrNoBranch, http.StatusConflict, "no_branch"},
		{worktree.ErrNoRemote, http.StatusConflict, "no_remote"},
		{worktree.ErrProviderUnknown, http.StatusConflict, "provider_unknown"},
		{orchestrator.ErrForgeConnection, http.StatusConflict, "forge_connection"},
		{worktree.ErrGHMissing, http.StatusConflict, "gh_missing"},
		{worktree.ErrGHAuth, http.StatusConflict, "gh_unauthenticated"},
		{worktree.ErrGLabMissing, http.StatusConflict, "glab_missing"},
		{worktree.ErrGLabAuth, http.StatusConflict, "glab_unauthenticated"},
		{worktree.ErrAzMissing, http.StatusConflict, "az_missing"},
		{worktree.ErrAzAuth, http.StatusConflict, "az_unauthenticated"},
		{worktree.ErrSignInNoAnswer, http.StatusBadGateway, "sign_in_no_answer"},
		{fmt.Errorf("%w: %w", worktree.ErrPRFailed, worktree.ErrSignInNoAnswer), http.StatusBadGateway, "sign_in_no_answer"},
		{worktree.ErrPushFailed, http.StatusBadGateway, "push_failed"},
		{worktree.ErrPRFailed, http.StatusBadGateway, "pr_failed"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		s.writeError(rec, fmt.Errorf("%w: detail", tc.err))
		var body errBody
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.status || body.Error.Code != tc.code {
			t.Errorf("%v → %d %q, want %d %q", tc.err, rec.Code, body.Error.Code, tc.status, tc.code)
		}
	}
}
