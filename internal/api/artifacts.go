package api

import (
	"bytes"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// --- artifacts -------------------------------------------------------------

// maxArtifactBody caps a create or update body. JSON may spell any byte of
// the document as a six-byte \u escape (Go escapes <, > and & that way,
// Python's ensure_ascii every non-ASCII character), so six times
// MaxHTMLBytes fits every encoding of a document the orchestrator accepts,
// and 64 KiB more fits the title, description and ids. The decoded document
// is then checked against MaxHTMLBytes. The shared 1 MiB cap refused
// documents that a delta-agent:artifact block publishes.
const maxArtifactBody = 6*artifactspkg.MaxHTMLBytes + 64<<10

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	artifacts, err := s.orch.ListArtifacts(r.Context(), projectID(r),
		q.Get("type"), q.Get("q"), queryInt(r, "limit", 200))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"artifacts": artifacts})
}

func (s *Server) handleCreateArtifact(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ArtifactInput
	if !decodeLimit(w, r, &in, maxArtifactBody) {
		return
	}
	artifact, err := s.orch.CreateArtifact(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, artifact)
}

func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.orch.GetArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, artifact)
}

func (s *Server) handleUpdateArtifact(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ArtifactInput
	if !decodeLimit(w, r, &in, maxArtifactBody) {
		return
	}
	artifact, err := s.orch.UpdateArtifact(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, artifact)
}

func (s *Server) handleDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteArtifact(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleTaskArtifacts(w http.ResponseWriter, r *http.Request) {
	artifacts, err := s.orch.TaskArtifacts(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"artifacts": artifacts})
}

// handleArtifactRaw serves the document for "open in new tab" and download.
// The sandbox CSP makes the response a unique origin: artifact JavaScript can
// run, but it cannot read Delta Agent cookies or call its authenticated API. An
// image artifact is served as its bytes instead.
func (s *Server) handleArtifactRaw(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.orch.GetArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if artifactspkg.IsImage(artifact.Type) {
		s.serveArtifactImage(w, r, artifact.Title, artifact.MIME, artifact.Data, artifact.UpdatedAt)
		return
	}
	s.serveArtifactHTML(w, artifact.ID, artifact.HTML)
}

// serveArtifactHTML serves an artifact document under the sandbox CSP.
func (s *Server) serveArtifactHTML(w http.ResponseWriter, id, doc string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	policy := "sandbox allow-scripts allow-forms allow-modals allow-popups"
	if s.orch != nil && s.orch.Offline() {
		policy += "; " + offlineCSP
	}
	w.Header().Set("Content-Security-Policy", policy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(strings.TrimSpace(doc))); err != nil {
		s.log.Debug("write artifact", "artifact", id, "err", err)
	}
}

// --- artifact history --------------------------------------------------------

// handleListArtifactRevisions lists every kept version, newest first, without
// bodies. The first entry is the current version.
func (s *Server) handleListArtifactRevisions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	versions, err := s.orch.ListArtifactVersions(r.Context(), id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"artifact_id":        id,
		"revisions":          versions,
		"max_revisions":      store.MaxArtifactRevisions,
		"max_revision_bytes": store.MaxArtifactRevisionBytes,
	})
}

func (s *Server) handleGetArtifactRevision(w http.ResponseWriter, r *http.Request) {
	version, ok := s.pathVersion(w, r)
	if !ok {
		return
	}
	rev, err := s.orch.GetArtifactRevision(r.Context(), r.PathValue("id"), version)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rev)
}

// handleArtifactRevisionRaw serves one version like /raw serves the current
// one: an HTML version under the sandbox CSP, an image version as its bytes.
func (s *Server) handleArtifactRevisionRaw(w http.ResponseWriter, r *http.Request) {
	version, ok := s.pathVersion(w, r)
	if !ok {
		return
	}
	rev, err := s.orch.GetArtifactRevision(r.Context(), r.PathValue("id"), version)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if artifactspkg.IsImage(rev.Type) {
		s.serveArtifactImage(w, r, rev.Title, rev.MIME, rev.Data, rev.CreatedAt)
		return
	}
	s.serveArtifactHTML(w, rev.ArtifactID, rev.HTML)
}

// handleArtifactDiff compares ?from= with ?to= (default: the current
// version); ?mode=text diffs the visible text instead of the HTML source.
func (s *Server) handleArtifactDiff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := strconv.Atoi(strings.TrimSpace(q.Get("from")))
	if err != nil || from <= 0 {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "from must be a version number")
		return
	}
	to := 0
	if raw := strings.TrimSpace(q.Get("to")); raw != "" {
		if to, err = strconv.Atoi(raw); err != nil || to <= 0 {
			s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "to must be a version number")
			return
		}
	}
	diff, err := s.orch.DiffArtifact(r.Context(), r.PathValue("id"), from, to, q.Get("mode"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, diff)
}

func (s *Server) handleRestoreArtifact(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version int `json:"version"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Version <= 0 {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "version must be a version number")
		return
	}
	artifact, err := s.orch.RestoreArtifact(r.Context(), r.PathValue("id"), in.Version)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, artifact)
}

// pathVersion parses {version}, answering 400 when it is not a version number.
func (s *Server) pathVersion(w http.ResponseWriter, r *http.Request) (int, bool) {
	version, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || version <= 0 {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "version must be a version number")
		return 0, false
	}
	return version, true
}

// serveArtifactImage serves an image artifact's bytes with the type sniffed
// when it was stored. nosniff and a locked-down CSP keep the browser from
// treating them as anything else. Unlike an attached image, an artifact's
// bytes change with its version, so the response is not cached; ?download=1
// asks the browser to save it.
func (s *Server) serveArtifactImage(w http.ResponseWriter, r *http.Request, title, mimeType string, data []byte, modified time.Time) {
	ext, ok := artifactspkg.ImageExtension(mimeType)
	if !ok {
		ext = "img"
	}
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{
		"filename": imageFileName(artifactFileBase(title) + "." + ext),
	}))
	http.ServeContent(w, r, "", modified, bytes.NewReader(data))
}

// artifactFileBase is a download name stem: the title's letters and digits
// joined by dashes.
func artifactFileBase(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 80 {
			break
		}
	}
	if out := strings.Trim(b.String(), "-"); out != "" {
		return out
	}
	return "image"
}
