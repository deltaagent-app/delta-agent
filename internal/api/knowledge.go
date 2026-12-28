package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// --- named agents ----------------------------------------------------------
//
// Named agents were archived: they can be read, and every write is refused.

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.orch.ListProfiles(r.Context(), projectID(r),
		queryFlag(r, "include_archived"), r.URL.Query().Get("q"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}

// handleRefusedProfileWrite answers creating, changing and deleting one.
func (s *Server) handleRefusedProfileWrite(w http.ResponseWriter, _ *http.Request) {
	s.writeError(w, s.orch.RefuseProfileWrite())
}

// handleArchivedAgents says what the upgrade that archived them did, for the
// notice in the interface.
func (s *Server) handleArchivedAgents(w http.ResponseWriter, r *http.Request) {
	archived, err := s.orch.ArchivedAgents(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, archived)
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	profile, err := s.orch.GetProfile(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, profile)
}

func (s *Server) handleProfileWork(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.orch.ProfileWork(r.Context(), r.PathValue("id"), queryInt(r, "limit", 50))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleProfileStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.orch.ProfileStats(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, stats)
}

// --- skills ----------------------------------------------------------------

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request) {
	skills, err := s.orch.ListSkills(r.Context(), projectID(r),
		queryFlag(r, "include_archived"), r.URL.Query().Get("q"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

// handleTaskSkills lists what /name can reach in the task's conversation:
// the skills and commands the agent CLIs load for its working directory, and
// the project's library skills.
func (s *Server) handleTaskSkills(w http.ResponseWriter, r *http.Request) {
	skills, err := s.orch.TaskSkills(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SkillInput
	if !decode(w, r, &in) {
		return
	}
	skill, err := s.orch.CreateSkillAs(r.Context(), requestCaller(r), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, skill)
}

func (s *Server) handleGetSkill(w http.ResponseWriter, r *http.Request) {
	skill, err := s.orch.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, skill)
}

// handleSkillFiles lists the supporting files loaded with a skill: paths,
// sizes and hashes, no bytes. GET /api/skills/{id}/files.
func (s *Server) handleSkillFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.orch.SkillFiles(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// handleSkillFile returns one supporting file for the viewer:
// GET /api/skills/{id}/file?path=scripts/fill.py.
func (s *Server) handleSkillFile(w http.ResponseWriter, r *http.Request) {
	file, err := s.orch.SkillFile(r.Context(), r.PathValue("id"), r.URL.Query().Get("path"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, file)
}

func (s *Server) handleUpdateSkill(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SkillInput
	if !decode(w, r, &in) {
		return
	}
	skill, err := s.orch.UpdateSkillAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, skill)
}

func (s *Server) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteSkillAs(r.Context(), requestCaller(r), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// --- skill sources (GitHub) ------------------------------------------------

func (s *Server) handleListSkillSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.orch.ListSkillSources(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

func (s *Server) handleScanSkillSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &in) {
		return
	}
	scan, err := s.orch.ScanSkillRepo(r.Context(), projectID(r), in.URL)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, scan)
}

func (s *Server) handleImportSkillSource(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SkillRepoImportInput
	if !decode(w, r, &in) {
		return
	}
	result, err := s.orch.ImportSkillRepo(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, result)
}

func (s *Server) handlePullSkillSource(w http.ResponseWriter, r *http.Request) {
	result, err := s.orch.PullSkillSource(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

// --- memories --------------------------------------------------------------

func (s *Server) handleListMemories(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	memories, err := s.orch.ListMemories(r.Context(), store.MemoryFilter{
		ProjectID:       projectID(r),
		Scope:           q.Get("scope"),
		ProfileID:       q.Get("profile_id"),
		RepoPath:        q.Get("repo"),
		Category:        q.Get("category"),
		Query:           q.Get("q"),
		Pinned:          optionalQueryFlag(r, "pinned"),
		IncludeArchived: queryFlag(r, "include_archived"),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"memories": memories})
}

func (s *Server) handleCreateMemory(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.MemoryInput
	if !decode(w, r, &in) {
		return
	}
	memory, err := s.orch.CreateMemoryAs(r.Context(), requestCaller(r), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, memory)
}

func (s *Server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	memory, err := s.orch.GetMemory(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, memory)
}

func (s *Server) handleUpdateMemory(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.MemoryInput
	if !decode(w, r, &in) {
		return
	}
	memory, err := s.orch.UpdateMemoryAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, memory)
}

func (s *Server) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteMemoryAs(r.Context(), requestCaller(r), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// --- query helpers ---------------------------------------------------------

// queryFlag reads a bool-like query parameter. Absent or unrecognised values
// are false, matching include_archived's historical zero value.
func queryFlag(r *http.Request, key string) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// optionalQueryFlag distinguishes "absent" from an explicit false, which the
// memory pinned filter needs.
func optionalQueryFlag(r *http.Request, key string) *bool {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return nil
	}
	v := queryFlag(r, key)
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		v = true
	case "0", "false", "no", "off":
		v = false
	default:
		return nil
	}
	return &v
}
