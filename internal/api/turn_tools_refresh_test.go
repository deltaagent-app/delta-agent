package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Codex in the jail of an Agent reply sends an attempt to renew its sign-in to
// the turn tools' route. That has to be a no: on another answer Codex would
// report something else than a refused sign-in.
func TestCodexRefreshIsRefused(t *testing.T) {
	for _, token := range []string{"", "secret-token"} {
		srv, _, _ := newUpdatesServer(t, func(c *config.Config) { c.Server.Token = token }, "1.0.0")
		res, err := http.Post(srv.URL+orchestrator.TurnToolsPath, "application/json",
			strings.NewReader(`{"client_id":"app","grant_type":"refresh_token","refresh_token":""}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %s", token, res.Status)
		}
	}
}
