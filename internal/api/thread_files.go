package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"deltaagent.app/delta-agent/internal/datafile"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Private files of an Agent thread. Like every /api/threads route these
// are the owner's alone: a human gate (caller.go), no project scope
// (membership.go), and another person's thread is not found. Uploads are
// read in memory, never spooled to disk, and their content is never logged.

// maxThreadFileUploadBody leaves room for the multipart framing and the
// sheet field.
const maxThreadFileUploadBody = orchestrator.MaxThreadFileBytes + 64<<10

// maxSheetField bounds the sheet field: a sheet name is short.
const maxSheetField = 1 << 10

func (s *Server) handleUploadThreadFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxThreadFileUploadBody)
	defer r.Body.Close()
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		s.writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"upload the file as multipart/form-data with a file field")
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "could not read the upload: "+err.Error())
		return
	}
	// The file and the workbook's sheet may come in either order.
	var data []byte
	var name, sheet string
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.writeThreadUploadError(w, err)
			return
		}
		switch part.FormName() {
		case "file":
			if data == nil {
				name = part.FileName()
				data, err = io.ReadAll(io.LimitReader(part, orchestrator.MaxThreadFileBytes+1))
				if data == nil {
					data = []byte{}
				}
			}
		case "sheet":
			var raw []byte
			raw, err = io.ReadAll(io.LimitReader(part, maxSheetField))
			sheet = string(raw)
		}
		_ = part.Close()
		if err != nil {
			s.writeThreadUploadError(w, err)
			return
		}
	}
	if data == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "the upload has no file field")
		return
	}
	f, err := s.orch.AddThreadFile(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), name, sheet, data)
	if err != nil {
		s.writeThreadFileError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, f)
}

func (s *Server) writeThreadUploadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.writeThreadFileError(w, &orchestrator.FileRefusedError{Code: datafile.RefuseTooLarge})
		return
	}
	s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "could not read the upload: "+err.Error())
}

// writeThreadFileError explains a refused file with a code the UI words:
// file_too_large and file_sheet_too_large (413), file_limit (409),
// file_sheet_required (422, the sheets to pick from in details) or
// file_<reason> (415) for content that is not CSV, UTF-8 text or a
// readable workbook.
func (s *Server) writeThreadFileError(w http.ResponseWriter, err error) {
	var refused *orchestrator.FileRefusedError
	if !errors.As(err, &refused) {
		s.writeError(w, err)
		return
	}
	switch refused.Code {
	case datafile.RefuseTooLarge, datafile.RefuseSheetTooLarge:
		s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "file_"+refused.Code, refused.Error())
	case "sheet_required":
		var body errBody
		body.Error.Code = "file_sheet_required"
		body.Error.Message = refused.Error()
		body.Error.Details = sheetChoice{Sheet: refused.Sheet, Sheets: refused.Sheets}
		s.writeJSON(w, http.StatusUnprocessableEntity, body)
	case "file_limit":
		s.writeErrorCode(w, http.StatusConflict, "file_limit", refused.Error())
	default:
		s.writeErrorCode(w, http.StatusUnsupportedMediaType, "file_"+refused.Code, refused.Error())
	}
}

// sheetChoice is file_sheet_required's details: the workbook's sheets,
// and the name asked for when the workbook has none by it.
type sheetChoice struct {
	Sheet  string            `json:"sheet,omitempty"`
	Sheets []model.FileSheet `json:"sheets"`
}

func (s *Server) handleListThreadFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.orch.ListThreadFiles(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"files": files, "limits": orchestrator.ThreadFileLimits()})
}

// handleGetThreadFile returns a file's profile, problems and a window of
// rows (start from 1, limit up to 200, 50 when unset), every cell as text.
func (s *Server) handleGetThreadFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	start, limit := 1, 0
	for name, v := range map[string]*int{"start": &start, "limit": &limit} {
		if raw := q.Get(name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", name+" must be a whole number")
				return
			}
			*v = n
		}
	}
	view, err := s.orch.GetThreadFile(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("file"), start, limit)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteThreadFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("file")
	if err := s.orch.DeleteThreadFile(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}
