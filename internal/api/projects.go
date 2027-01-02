package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// projectHeader carries the selected project on every scoped request. The
// query parameter wins so a link can pin a different scope; the header is what
// the SPA sends, so handlers never have to repeat it.
const projectHeader = "X-Platform-Project"

// projectID returns the project a request is scoped to. Empty means "every
// project", which is only reachable before the first project exists.
func projectID(r *http.Request) string {
	if v := strings.TrimSpace(r.URL.Query().Get("project_id")); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get(projectHeader))
}

// --- projects --------------------------------------------------------------

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.orch.ListProjects(r.Context(), queryFlag(r, "include_archived"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"projects": reachableProjects(r, projects)})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ProjectInput
	if !decode(w, r, &in) {
		return
	}
	project, err := s.orch.CreateProject(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, project)
}

// handleProjectPlaces answers what to know before choosing sandbox or host for
// a project that does not exist yet, on the runner or pool it would run on.
func (s *Server) handleProjectPlaces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	in := orchestrator.PlaceInput{RunnerID: q.Get("runner_id"), RunnerPool: queryFlag(r, "runner_pool")}
	for _, label := range strings.Split(q.Get("runner_labels"), ",") {
		if label = strings.TrimSpace(label); label != "" {
			in.RunnerLabels = append(in.RunnerLabels, label)
		}
	}
	places, err := s.orch.ProjectPlaces(r.Context(), requestCaller(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, places)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	project, err := s.orch.GetProject(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, project)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ProjectInput
	if !decode(w, r, &in) {
		return
	}
	project, err := s.orch.UpdateProject(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, project)
}

// handleProjectContainerImage reports the image the project's task
// containers run in. It asks the container engine when isolation is on.
func (s *Server) handleProjectContainerImage(w http.ResponseWriter, r *http.Request) {
	image, err := s.orch.ProjectContainerImage(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, image)
}

// handleMergedTasks says which tasks in review would be marked done if the
// project marked tasks done after their merge, earlier merges included. It
// asks the Git host and changes nothing on a task.
func (s *Server) handleMergedTasks(w http.ResponseWriter, r *http.Request) {
	found, err := s.orch.MergedTasks(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, found)
}

// handleKeepTaskOpen records that a person keeps a task open after its merge,
// or no longer does.
func (s *Server) handleKeepTaskOpen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		KeepOpen *bool `json:"keep_open"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.KeepOpen == nil {
		s.writeError(w, fmt.Errorf("%w: keep_open is required", orchestrator.ErrInvalid))
		return
	}
	view, err := s.orch.KeepTaskOpen(r.Context(), r.PathValue("id"), *in.KeepOpen)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteProject(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleDeleteSampleProject removes an archived sample project with its
// tasks, their worktrees and its folder in the data directory.
func (s *Server) handleDeleteSampleProject(w http.ResponseWriter, r *http.Request) {
	result, err := s.orch.DeleteSampleProject(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleImportable(w http.ResponseWriter, r *http.Request) {
	projects, err := s.orch.Importable(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *Server) handleImportInto(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ImportRequest
	if !decode(w, r, &in) {
		return
	}
	result, err := s.orch.ImportInto(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, result)
}

// --- directory browser -----------------------------------------------------

// fsEntry is one folder in the working-directory picker.
type fsEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Hidden bool   `json:"hidden"`
}

// fsListing is what GET /api/fs returns for one directory. Only directories are
// listed: the picker chooses a working directory, never a file.
type fsListing struct {
	Path      string    `json:"path"`
	Parent    string    `json:"parent"`
	Home      string    `json:"home"`
	Git       bool      `json:"git"`
	Entries   []fsEntry `json:"entries"`
	Truncated bool      `json:"truncated,omitempty"`
}

const maxFSEntries = 500

func (s *Server) handleFS(w http.ResponseWriter, r *http.Request) {
	if runnerID := strings.TrimSpace(r.URL.Query().Get("runner_id")); runnerID != "" {
		s.handleRunnerFolders(w, r, runnerID)
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/"
	}
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		raw = home
	}
	path, err := resolveDir(raw)
	if err != nil {
		s.writeCodedError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}

	dir, err := os.Open(path)
	if err != nil {
		s.writeCodedError(w, http.StatusBadRequest, "unreadable_path",
			"Cannot open "+path+": "+err.Error())
		return
	}
	dirents, err := dir.ReadDir(maxFSEntries + 1)
	_ = dir.Close()
	if err != nil {
		s.writeError(w, err)
		return
	}

	listing := fsListing{Path: path, Entries: make([]fsEntry, 0, len(dirents))}
	if parent := filepath.Dir(path); parent != path {
		listing.Parent = parent
	}
	listing.Home = home
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		listing.Git = true
	}

	for _, entry := range dirents {
		if len(listing.Entries) >= maxFSEntries {
			listing.Truncated = true
			break
		}
		name := entry.Name()
		full := filepath.Join(path, name)
		info, err := os.Stat(full) // follows symlinks so linked checkouts appear
		if err != nil || !info.IsDir() {
			continue
		}
		listing.Entries = append(listing.Entries, fsEntry{
			Name:   name,
			Path:   full,
			Hidden: strings.HasPrefix(name, "."),
		})
	}
	sort.Slice(listing.Entries, func(i, j int) bool {
		a, b := listing.Entries[i], listing.Entries[j]
		if a.Hidden != b.Hidden {
			return !a.Hidden
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	s.writeJSON(w, http.StatusOK, listing)
}

// resolveDir expands ~ and requires an absolute directory path.
func resolveDir(raw string) (string, error) {
	path := raw
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		return "", os.ErrInvalid
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", os.ErrInvalid
	}
	return path, nil
}

func (s *Server) handleProjectCostStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.orch.ProjectCostStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleSetProjectCostPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		model.ProjectCostPolicy
		Revision int64 `json:"revision"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.orch.SetProjectCostPolicy(r.Context(), r.PathValue("id"), in.Revision, in.ProjectCostPolicy); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleProjectSandbox answers a project's sandbox with what the server gives
// it, for its settings and the form for a new task.
func (s *Server) handleProjectSandbox(w http.ResponseWriter, r *http.Request) {
	view, err := s.orch.ProjectSandbox(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

// handleSetProjectSandboxPersonal switches whether the project's sandboxed
// tasks get the person's own instructions and skills, read-only.
func (s *Server) handleSetProjectSandboxPersonal(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid", "enabled is required")
		return
	}
	project, err := s.orch.SetProjectSandboxPersonal(r.Context(), r.PathValue("id"), *in.Enabled)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, project)
}

// handlePreviewSandboxMove answers everything that changes when the project
// goes into the sandbox or onto the host (?to=), without changing it.
func (s *Server) handlePreviewSandboxMove(w http.ResponseWriter, r *http.Request) {
	plan, err := s.orch.PreviewSandboxMove(r.Context(), requestCaller(r), r.PathValue("id"), r.URL.Query().Get("to"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, plan)
}

// handleSandboxMove makes the move a preview showed.
func (s *Server) handleSandboxMove(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SandboxMoveInput
	if !decodeStrict(w, r, &in, maxJSONBody) {
		return
	}
	project, err := s.orch.MoveProjectSandbox(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, project)
}

// handleSandboxMoves answers the moves the project made, newest first.
func (s *Server) handleSandboxMoves(w http.ResponseWriter, r *http.Request) {
	history, err := s.orch.SandboxMoves(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, history)
}

// handleSetProjectSandbox changes the sandbox of a project's new runs: its
// hosts, limits and network. It is a route of its own so that neither
// an edit of the project nor an agent's proposal for one reaches them.
func (s *Server) handleSetProjectSandbox(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SandboxProjectInput
	if !decode(w, r, &in) {
		return
	}
	if in == (orchestrator.SandboxProjectInput{}) {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid", "name at least one of hosts, cpus, memory and network")
		return
	}
	project, err := s.orch.UpdateProjectSandbox(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, project)
}
