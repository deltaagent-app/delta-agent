package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/transcript"
)

func secretsKeyStatus(t *testing.T, c *http.Client, url, token string) orchestrator.SecretsKeyStatus {
	t.Helper()
	code, _, raw := doRequest(t, c, http.MethodGet, url+"/api/secrets-key", nil, bearer(token))
	if code != http.StatusOK {
		t.Fatalf("GET /api/secrets-key = %d %s", code, raw)
	}
	var s orchestrator.SecretsKeyStatus
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// With token_sha256 the secrets key opens only with the operator's token:
// after a restart an agent's read waits (503 secrets_locked) until the
// human's next request, which opens it. A run token never opens it.
func TestOperatorRequestUnlocksTheSecretsKey(t *testing.T) {
	// The production KDF makes every lock and unlock slow under -race.
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	sum := sha256.Sum256([]byte(human))
	hash := hex.EncodeToString(sum[:])
	opts := Options{TokenSHA256: hash}
	var cfg config.Config
	srv, orch, st := newPhase4Server(t, opts, func(c *config.Config) {
		c.Server.TokenSHA256 = hash
		cfg = *c
	})
	c := http.DefaultClient
	repo := t.TempDir()

	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/secrets?project_id="+project.ID,
		map[string]any{"name": "NPM_TOKEN", "value": "npm-locked-value"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create secret = %d %s", code, raw)
	}
	keyPath := filepath.Join(filepath.Dir(st.Path()), secretbox.KeyFile)
	if state, err := secretbox.Inspect(keyPath); err != nil || state != secretbox.KeyLocked {
		t.Fatalf("key file = %q, %v; want locked", state, err)
	}
	if b, err := os.ReadFile(keyPath); err != nil || len(b) == 32 {
		t.Fatalf("key file holds %d bytes, %v", len(b), err)
	}

	// Restart: a new server on the same database and state directory.
	orch.Close()
	srv.Close()
	orch2 := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch2.Close)
	opts.UI = testUI
	srv2 := httptest.NewServer(NewWithOptions(orch2, nil, "test", opts).Handler())
	t.Cleanup(srv2.Close)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	read := srv2.URL + "/api/tasks/tsk_agent/secrets/NPM_TOKEN"

	code, _, raw = doRequest(t, c, http.MethodGet, read, nil, bearer(agent))
	if code != http.StatusServiceUnavailable || decodeErr(t, raw).Error.Code != "secrets_locked" {
		t.Fatalf("agent read while locked = %d %s", code, raw)
	}
	if s := secretsKeyStatus(t, c, srv2.URL, agent); s.State != "locked" || !s.Protected {
		t.Fatalf("status seen by the agent = %+v", s)
	}
	// The operator's hash is not the operator's token.
	code, _, _ = doRequest(t, c, http.MethodGet, srv2.URL+"/api/secrets-key", nil, bearer(hash))
	if code != http.StatusUnauthorized {
		t.Fatalf("the token's hash authenticated: %d", code)
	}

	if s := secretsKeyStatus(t, c, srv2.URL, human); s.State != "open" || !s.Protected {
		t.Fatalf("status after the human's request = %+v", s)
	}
	code, _, raw = doRequest(t, c, http.MethodGet, read, nil, bearer(agent))
	if code != http.StatusOK || string(raw) != "npm-locked-value" {
		t.Fatalf("agent read once open = %d %q", code, raw)
	}
}

// The login exchange opens the key too, so the SPA's first sign-in after a
// restart unlocks it.
func TestAuthSessionUnlocksTheSecretsKey(t *testing.T) {
	// The production KDF makes every lock and unlock slow under -race.
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	const human = "operator-token"
	sum := sha256.Sum256([]byte(human))
	hash := hex.EncodeToString(sum[:])
	srv, orch, _ := newPhase4Server(t, Options{TokenSHA256: hash}, func(c *config.Config) {
		c.Server.TokenSHA256 = hash
	})
	if s := orch.SecretsKey(); s.State != "none" {
		t.Fatalf("status before sign-in = %+v", s)
	}
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/auth/session",
		map[string]any{"token": human}, nil)
	if code != http.StatusOK {
		t.Fatalf("sign in = %d %s", code, raw)
	}
	if s := orch.SecretsKey(); s.State != "open" || !s.Protected {
		t.Fatalf("status after sign-in = %+v", s)
	}
}

// A run token cannot put a task on a triage issue, by a link or a create.
func TestRunTokenCannotLinkATriageIssue(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	scoped := "?project_id=" + project.ID
	var issue model.IssueDetail
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/issues"+scoped,
		map[string]any{"title": "Proposal", "status": "triage"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create issue = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &issue)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)

	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/issues/"+issue.ID+"/tasks"+scoped,
		map[string]any{"task_id": "tsk_agent"}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent link = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks"+scoped,
		map[string]any{"prompt": "work", "issue_id": issue.Identifier, "autostart": false}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent create under triage = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/issues/"+issue.ID+scoped, nil, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("get issue = %d %s", code, raw)
	}
	var after model.IssueDetail
	_ = json.Unmarshal(raw, &after)
	if after.Status != model.IssueTriage {
		t.Fatalf("issue status = %s, want triage", after.Status)
	}
}
