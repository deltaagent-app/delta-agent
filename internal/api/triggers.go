package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- triggers --------------------------------------------------------------

// triggerSecretHeader carries a trigger's secret as an alternative to
// Authorization: Bearer.
const triggerSecretHeader = "X-Platform-Trigger-Secret"

func (s *Server) handleListTriggers(w http.ResponseWriter, r *http.Request) {
	triggers, err := s.orch.ListTriggers(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"triggers": triggers})
}

// handleCreateTrigger returns the trigger with its secret. This and rotate are
// the only responses that ever contain it.
func (s *Server) handleCreateTrigger(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.TriggerInput
	if !decode(w, r, &in) {
		return
	}
	trigger, err := s.orch.CreateTriggerAs(r.Context(), requestCaller(r), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, trigger)
}

func (s *Server) handleGetTrigger(w http.ResponseWriter, r *http.Request) {
	trigger, err := s.orch.GetTrigger(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, trigger)
}

func (s *Server) handleUpdateTrigger(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.TriggerInput
	if !decode(w, r, &in) {
		return
	}
	trigger, err := s.orch.UpdateTriggerAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, trigger)
}

func (s *Server) handleDeleteTrigger(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteTrigger(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleRotateTrigger(w http.ResponseWriter, r *http.Request) {
	trigger, err := s.orch.RotateTriggerSecretAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, trigger)
}

// triggerRunResponse is the fire result plus the refreshed trigger and, when
// a task was created or replayed, its view.
type triggerRunResponse struct {
	orchestrator.TriggerFireResult
	Trigger *model.Trigger  `json:"trigger"`
	Task    *model.TaskView `json:"task,omitempty"`
}

// handleRunTrigger is the authenticated "fire now". The optional body is
// {payload: <any JSON>} or {text: "..."}; it runs the same path as fire.
func (s *Server) handleRunTrigger(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Payload json.RawMessage `json:"payload"`
		Text    *string         `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	fire := orchestrator.TriggerFire{
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		Source:         "manual",
	}
	hasJSON := len(bytes.TrimSpace(body.Payload)) > 0 && string(bytes.TrimSpace(body.Payload)) != "null"
	switch {
	case hasJSON && body.Text != nil:
		s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "send payload or text, not both")
		return
	case hasJSON:
		fire.Payload, fire.JSON = body.Payload, true
	case body.Text != nil:
		fire.Payload = []byte(*body.Text)
	}
	trigger, result, task, err := s.orch.RunTriggerNow(r.Context(), r.PathValue("id"), fire)
	if err != nil {
		s.writeError(w, err)
		return
	}
	result.TaskURL = taskURL(r, result.TaskID)
	writeRetryAfter(w, result)
	s.writeJSON(w, fireStatus(result), triggerRunResponse{
		TriggerFireResult: *result, Trigger: trigger, Task: task,
	})
}

// handleFireTrigger is the external entry point. The guard lets it through
// without the Delta Agent token; the orchestrator authenticates the trigger's
// own secret. The body is read up to one byte past the cap so an oversized
// payload is refused rather than truncated.
func (s *Server) handleFireTrigger(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(r.Body, orchestrator.MaxTriggerPayloadBytes+1))
	if err != nil {
		s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "could not read the request body")
		return
	}
	result, err := s.orch.FireTrigger(r.Context(), r.PathValue("id"), presentedTriggerSecret(r), orchestrator.TriggerFire{
		Payload:        payload,
		JSON:           jsonMediaType(r.Header.Get("Content-Type")),
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		Source:         "external",
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	result.TaskURL = taskURL(r, result.TaskID)
	writeRetryAfter(w, result)
	s.writeJSON(w, fireStatus(result), result)
}

// presentedTriggerSecret reads X-Platform-Trigger-Secret, then
// Authorization: Bearer. It never logs or echoes the value.
func presentedTriggerSecret(r *http.Request) string {
	if secret := strings.TrimSpace(r.Header.Get(triggerSecretHeader)); secret != "" {
		return secret
	}
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		if scheme, value, ok := strings.Cut(h, " "); ok && strings.EqualFold(scheme, "bearer") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// jsonMediaType reports whether a Content-Type names JSON
// (application/json or any +json type).
func jsonMediaType(contentType string) bool {
	if contentType == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// taskURL links the task on the host the caller used, which the guard has
// already checked against the allowed hosts.
func taskURL(r *http.Request, taskID string) string {
	if taskID == "" {
		return ""
	}
	return requestScheme(r) + "://" + r.Host + "/tasks/" + url.PathEscape(taskID)
}

// fireStatus is 201 when the call created a task and 200 for a replay or a
// skip, so a caller using curl --fail treats every authenticated outcome as
// success and reads status from the body.
func fireStatus(result *orchestrator.TriggerFireResult) int {
	if result.Status == orchestrator.TriggerFireCreated {
		return http.StatusCreated
	}
	return http.StatusOK
}

func writeRetryAfter(w http.ResponseWriter, result *orchestrator.TriggerFireResult) {
	if result.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(result.RetryAfterSeconds))
	}
}
