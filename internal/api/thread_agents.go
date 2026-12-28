package api

import (
	"errors"
	"net/http"
	"strconv"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Agents in Agent mode: human-only, a person's own and the ones others share
// with them. Only the owner changes one; what anyone else gets of it is
// decided in internal/orchestrator/thread_agent_access.go.

// maxThreadAgentBody fits 16 KiB of instructions with JSON escaping.
const maxThreadAgentBody = 128 << 10

func (s *Server) handleListThreadAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.orch.ListThreadAgents(r.Context(), callerOf(r).threadOwner(), sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	builtin, err := s.orch.BuiltinAgent(r.Context(), callerOf(r).threadOwner())
	if err != nil {
		s.writeError(w, err)
		return
	}
	lost, err := s.orch.LostNotes(r.Context(), callerOf(r).threadOwner())
	if err != nil {
		s.writeError(w, err)
		return
	}
	defaults := map[model.Autonomy]model.AgentLimitValues{}
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		defaults[level] = model.DefaultAgentLimits(level)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"agents": agents, "builtin": builtin, "lost_notes": lost, "limit_defaults": defaults})
}

// builtinAgentPath names the built-in Agent where a path takes an agent's id.
const builtinAgentPath = "builtin"

// handleThreadAgentChoices answers GET /api/thread-agents/{agent}/choices:
// the Claude accounts, models and efforts the caller's threads with an agent
// can run on, and what runs now. ?thread= adds one of those threads.
func (s *Server) handleThreadAgentChoices(w http.ResponseWriter, r *http.Request) {
	agent := r.PathValue("agent")
	if agent == builtinAgentPath {
		agent = ""
	}
	out, err := s.orch.ChatChoices(r.Context(), callerOf(r).threadOwner(), agent, r.URL.Query().Get("thread"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleUpdateBuiltinAgent answers PATCH /api/thread-agents/builtin: how far
// the built-in Agent goes in Work for the caller, and what their threads with
// it start from.
func (s *Server) handleUpdateBuiltinAgent(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.BuiltinAgentPatch
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	builtin, err := s.orch.UpdateBuiltinAgent(r.Context(), callerOf(r).threadOwner(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, builtin)
}

// handleCreateThreadAgent answers POST /api/thread-agents. A project the
// caller does not read is refused as such, never linked.
func (s *Server) handleCreateThreadAgent(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentInput
	if !decodeStrict(w, r, &in, maxThreadAgentBody) {
		return
	}
	a, err := s.orch.CreateThreadAgent(r.Context(), callerOf(r).threadOwner(), in, sourceReader(r))
	if err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, a)
}

func (s *Server) writeThreadAgentError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, orchestrator.ErrLinkNotFound) && callerOf(r).limited() {
		s.refuseProject(w, callerOf(r), msgNotMember)
		return
	}
	s.writeError(w, err)
}

// handleUpdateThreadAgent answers PATCH /api/thread-agents/{agent}. A new
// link is checked as in handleCreateThreadAgent; one the agent has stays,
// also when the caller cannot open that project any more.
func (s *Server) handleUpdateThreadAgent(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentPatch
	if !decodeStrict(w, r, &in, maxThreadAgentBody) {
		return
	}
	a, err := s.orch.UpdateThreadAgent(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), in, sourceReader(r))
	if err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, a)
}

func (s *Server) handleDeleteThreadAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent")
	if err := s.orch.DeleteThreadAgent(r.Context(), callerOf(r).threadOwner(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}

// handleSetThreadAgentLevel answers PUT /api/thread-agents/{agent}/level: how
// far an agent somebody shares with the caller goes for the caller alone.
func (s *Server) handleSetThreadAgentLevel(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentLevel
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	a, err := s.orch.SetThreadAgentLevel(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, a)
}

// handlePauseThreadAgent answers PUT /api/thread-agents/{agent}/pause: the
// agent changes nothing more in Work for the caller, or may again.
func (s *Server) handlePauseThreadAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paused *bool `json:"paused"`
	}
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	if in.Paused == nil {
		s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "paused is required")
		return
	}
	if err := s.orch.PauseAgent(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), *in.Paused); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"paused": *in.Paused})
}

// handleThreadAgentActivity answers GET /api/thread-agents/{agent}/activity:
// what the agent did for the caller, newest first.
func (s *Server) handleThreadAgentActivity(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := orchestrator.ActivityQuery{Project: v.Get("project"), Before: v.Get("before")}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "limit must be a positive number")
			return
		}
		q.Limit = n
	}
	out, err := s.orch.AgentActivity(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), q, sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleDismissThreadAgentNotice answers POST
// /api/thread-agents/links-notice/dismiss: the notice about agents that
// reached every project before links never shows again.
func (s *Server) handleDismissThreadAgentNotice(w http.ResponseWriter, r *http.Request) {
	if err := s.orch.DismissThreadAgentNotice(r.Context(), callerOf(r).threadOwner()); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"dismissed": true})
}
