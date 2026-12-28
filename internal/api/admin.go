package api

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/store"
)

// backupTimestamp is filename-safe and sorts chronologically.
const backupTimestamp = "20060102-150405"

// handleAdminBackup writes a consistent database copy into the configured
// backup directory and describes it: path and bytes, plus the fields of a
// GET /api/admin/backups entry.
func (s *Server) handleAdminBackup(w http.ResponseWriter, r *http.Request) {
	backup, err := s.orch.BackupNow(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, backup)
}

// handleAdminBackups lists the database copies in the backup directory.
func (s *Server) handleAdminBackups(w http.ResponseWriter, r *http.Request) {
	list, err := s.orch.ListBackups(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, list)
}

// handleAdminBackupDownload streams one copy from the backup directory as an
// attachment. Range requests work, so a large copy can resume. Compressed
// copies are served as application/zstd (.db.zst) or application/gzip (older
// .db.gz).
func (s *Server) handleAdminBackupDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	f, fi, err := s.orch.OpenBackup(name)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer f.Close()
	contentType := "application/vnd.sqlite3"
	if strings.HasSuffix(fi.Name(), store.BackupArchiveExt) {
		contentType = "application/zstd"
	} else if strings.HasSuffix(fi.Name(), ".gz") {
		contentType = "application/gzip"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fi.Name()}))
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// handleAdminBackupDelete removes one copy from the backup directory.
func (s *Server) handleAdminBackupDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.orch.DeleteBackup(name); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "name": name})
}

// handleAdminExport streams the full JSON export as a download.
func (s *Server) handleAdminExport(w http.ResponseWriter, r *http.Request) {
	doc, err := s.orch.Export(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	name := fmt.Sprintf("delta-agent-export-%s.json", time.Now().UTC().Format(backupTimestamp))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		s.log.Warn("encode export", "err", err)
	}
}
