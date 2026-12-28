package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- webhooks --------------------------------------------------------------

// webhookTestInput is the optional POST /api/webhooks/test body. An empty
// destination tests the first configured one.
type webhookTestInput struct {
	Destination string `json:"destination"`
}

func (s *Server) handleWebhookTest(w http.ResponseWriter, r *http.Request) {
	var in webhookTestInput
	if !decode(w, r, &in) {
		return
	}
	result, err := s.orch.TestWebhook(r.Context(), in.Destination)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleListWebhookDestinations(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{"destinations": s.orch.WebhookDestinationViews()})
}

func (s *Server) handleListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	deliveries, err := s.orch.ListWebhookDeliveries(r.Context(), orchestrator.WebhookDeliveryQuery{
		Destination: q.Get("destination"),
		State:       q.Get("state"),
		TaskID:      q.Get("task_id"),
		Limit:       queryInt(r, "limit", 50),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}

func (s *Server) handleRedeliverWebhook(w http.ResponseWriter, r *http.Request) {
	delivery, err := s.orch.RedeliverWebhook(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, delivery)
}
