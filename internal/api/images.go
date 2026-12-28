package api

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- images ----------------------------------------------------------------

// maxImageUploadBody leaves room for the multipart framing around one image.
const maxImageUploadBody = orchestrator.MaxImageBytes + 64<<10

// handleUploadImage stores one image from a multipart/form-data body (field
// "file") for the active project. The image is sent later by naming its id in
// image_ids on a new task, follow-up or message.
func (s *Server) handleUploadImage(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxImageUploadBody)
	defer r.Body.Close()
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		s.writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"upload the image as multipart/form-data with a file field")
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "could not read the upload: "+err.Error())
		return
	}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, orchestrator.MaxImageBytes+1))
		_ = part.Close()
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
		if len(data) > orchestrator.MaxImageBytes {
			s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "image_too_large",
				"the image is larger than 10 MiB")
			return
		}
		img, err := s.orch.UploadImage(r.Context(), projectID(r), part.FileName(), data)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusCreated, img)
		return
	}
	s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "the upload has no file field")
}

func (s *Server) writeUploadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "image_too_large",
			"the image is larger than 10 MiB")
		return
	}
	s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "could not read the upload: "+err.Error())
}

// handleGetImage serves an attached image. The type is the one sniffed at
// upload; nosniff and a locked-down CSP keep the browser from treating the
// bytes as anything else. An id's bytes never change, so the response is
// cacheable.
func (s *Server) handleGetImage(w http.ResponseWriter, r *http.Request) {
	img, data, err := s.orch.GetImage(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", img.MIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{
		"filename": imageFileName(img.Name),
	}))
	http.ServeContent(w, r, "", img.CreatedAt, bytes.NewReader(data))
}

// imageFileName keeps a header-safe download name.
func imageFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, name)
	if strings.TrimSpace(name) == "" {
		return "image"
	}
	return name
}
