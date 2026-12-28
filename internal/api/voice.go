package api

import (
	"errors"
	"io"
	"mime"
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// handleVoiceStatus says whether dictation is on and where audio goes, so
// the composer can tell a person before their first recording.
func (s *Server) handleVoiceStatus(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.VoiceStatus())
}

// handleTranscribe turns one recording, sent as the raw audio/wav body,
// into text for the caller's composer. The audio is read into memory,
// relayed and dropped; nothing of it or its text is stored or logged. The
// query names the destination the person agreed to (provider, host, local, as
// GET /api/voice gave them); without it the recording is refused as moved.
func (s *Server) handleTranscribe(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "audio/wav" && mediaType != "audio/wave" && mediaType != "audio/x-wav") {
		s.writeErrorCode(w, http.StatusUnsupportedMediaType, "invalid_upload",
			"send the recording as the request body with Content-Type audio/wav")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, orchestrator.MaxVoiceBytes)
	wav, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "payload_too_large",
				"the recording is longer than dictation accepts")
			return
		}
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_upload", "could not read the recording: "+err.Error())
		return
	}
	q := r.URL.Query()
	agreed := orchestrator.VoiceDestination{
		Provider: q.Get("provider"), Host: q.Get("host"), Local: q.Get("local") == "true",
	}
	text, err := s.orch.Transcribe(r.Context(), agreed, wav)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, text)
}

// handleGetVoiceSettings answers GET /api/admin/voice: dictation's
// endpoint, whether a key is held (never the key) and the composer's status.
func (s *Server) handleGetVoiceSettings(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.VoiceSettings(r.Context()))
}

// handleUpdateVoiceSettings answers PATCH /api/admin/voice.
func (s *Server) handleUpdateVoiceSettings(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.UpdateVoiceSettingsInput
	if !decode(w, r, &in) {
		return
	}
	v, err := s.orch.UpdateVoiceSettings(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleSetVoiceKey answers PUT /api/admin/voice/key. The key is sealed and
// never returned.
func (s *Server) handleSetVoiceKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &body) {
		return
	}
	v, err := s.orch.SetVoiceKey(r.Context(), body.Key)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleDeleteVoiceKey answers DELETE /api/admin/voice/key.
func (s *Server) handleDeleteVoiceKey(w http.ResponseWriter, r *http.Request) {
	v, err := s.orch.DeleteVoiceKey(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleTestVoice answers POST /api/admin/voice/test: a second of silence
// sent to the saved endpoint, and what came back.
func (s *Server) handleTestVoice(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	res, err := s.orch.TestVoice(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}
