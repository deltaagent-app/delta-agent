package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
)

// --- project files ---------------------------------------------------------

// handleProjectTree lists one folder of the project's working directory:
// GET /api/projects/{id}/tree?path=docs. An empty path is the project root.
func (s *Server) handleProjectTree(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	listing, err := s.orch.ProjectTree(r.Context(), id, r.URL.Query().Get("path"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	// A viewer sees neither the names nor the content of files that look
	// like they hold secrets.
	if hidesSecretFiles(r, id) {
		kept := listing.Entries[:0]
		for _, e := range listing.Entries {
			if projectfs.SecretLooking(e.Path) {
				listing.HiddenSecrets++
				continue
			}
			kept = append(kept, e)
		}
		listing.Entries = kept
	}
	s.writeJSON(w, http.StatusOK, listing)
}

// handleProjectFile reads one file of the project's working directory:
// GET /api/projects/{id}/file?path=README.md. Files that are not text come
// back with text false and no content, so the viewer can say why. A file
// that looks like it holds secrets is refused to a viewer (403
// secret_file).
func (s *Server) handleProjectFile(w http.ResponseWriter, r *http.Request) {
	id, rel := r.PathValue("id"), r.URL.Query().Get("path")
	if hidesSecretFiles(r, id) {
		clean, err := projectfs.CleanPath(rel)
		if err == nil && projectfs.SecretLooking(clean) {
			s.writeErrorCode(w, http.StatusForbidden, "secret_file", errSecretFile.Error())
			return
		}
	}
	file, err := s.orch.ProjectFile(r.Context(), id, rel)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, file)
}

// handleProjectGitStatus reports the git state of the project's working
// directory for the file pane: GET /api/projects/{id}/git-status. A project
// outside git answers 200 with git false.
func (s *Server) handleProjectGitStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	status, err := s.orch.ProjectGitStatus(r.Context(), id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if hidesSecretFiles(r, id) {
		kept := make([]model.GitPathStatus, 0, len(status.Entries))
		for _, e := range status.Entries {
			if !projectfs.SecretLooking(e.Path) {
				kept = append(kept, e)
			}
		}
		status.Entries = kept
	}
	s.writeJSON(w, http.StatusOK, status)
}

// handleProjectCheckout reports the work tree that holds the project folder,
// its branch, the local branches it can switch to and the active tasks that
// block a switch: GET /api/projects/{id}/checkout. A project outside git
// answers 200 with git false.
func (s *Server) handleProjectCheckout(w http.ResponseWriter, r *http.Request) {
	state, err := s.orch.ProjectCheckout(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

// switchBranchInput is the payload for POST /api/projects/{id}/checkout.
type switchBranchInput struct {
	Branch string `json:"branch"`
}

// handleSwitchProjectBranch checks out another local branch in the project's
// work tree: POST /api/projects/{id}/checkout {"branch": "feature"}. It
// answers with the checkout after the switch; 409 checkout_busy while an
// active task works there.
func (s *Server) handleSwitchProjectBranch(w http.ResponseWriter, r *http.Request) {
	var in switchBranchInput
	if !decode(w, r, &in) {
		return
	}
	state, err := s.orch.SwitchProjectBranch(r.Context(), r.PathValue("id"), in.Branch)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

// handlePullProjectBranch fast-forwards the branch checked out in the
// project's work tree to its upstream: POST /api/projects/{id}/pull. It
// answers with what moved and the checkout after; 409 no_upstream for a
// detached HEAD, a repository without a remote, or a branch that tracks
// nothing and has no namesake on its remote, 409 illegal_transition
// when the branch has diverged, 409 checkout_busy while an active task works there,
// 502 pull_failed when the fetch fails.
func (s *Server) handlePullProjectBranch(w http.ResponseWriter, r *http.Request) {
	pull, err := s.orch.PullProjectBranch(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pull)
}

// handleFetchProjectBranch fetches the remote the project's checked-out
// branch tracks and answers with the git status after, so the pull button's
// behind count reflects the remote: POST /api/projects/{id}/fetch. It never
// touches the work tree, so it is allowed while tasks work there. A branch
// without an upstream fetches the remote it would come from. 409
// no_upstream for a detached HEAD or when there is no remote to fetch, 502
// pull_failed when the fetch fails.
func (s *Server) handleFetchProjectBranch(w http.ResponseWriter, r *http.Request) {
	status, err := s.orch.FetchProjectBranch(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}
