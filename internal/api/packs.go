package api

import (
	"fmt"
	"mime"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/pack"
)

type packRequest struct {
	URL     string     `json:"url"`
	Starter string     `json:"starter"`
	Content string     `json:"content"`
	Pack    *pack.Pack `json:"pack"`
	orchestrator.PackImportOptions
}

func (s *Server) handleExportPack(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := orchestrator.PackExportRequest{
		Name:        q.Get("name"),
		Description: q.Get("description"),
		ProfileIDs:  splitQueryList(q.Get("profile_ids")),
		SkillIDs:    splitQueryList(q.Get("skill_ids")),
		MemoryIDs:   splitQueryList(q.Get("memory_ids")),
		RubricIDs:   splitQueryList(q.Get("rubric_ids")),
		TemplateIDs: splitQueryList(q.Get("template_ids")),
		All:         queryFlag(r, "all"),
	}
	p, err := s.orch.ExportPack(r.Context(), projectID(r), req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writePackDownload(w, p, pack.Slug(p.Name), q.Get("format"))
}

func (s *Server) handleListPackStarters(w http.ResponseWriter, _ *http.Request) {
	starters := pack.Starters()
	type starterSummary struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Skills      int    `json:"skills"`
		Rubrics     int    `json:"rubrics"`
		Templates   int    `json:"templates"`
		Memories    int    `json:"memories"`
	}
	out := make([]starterSummary, 0, len(starters))
	for _, st := range starters {
		out = append(out, starterSummary{
			ID:          st.ID,
			Name:        st.Name,
			Description: st.Description,
			Skills:      len(st.Pack.Skills),
			Rubrics:     len(st.Pack.Rubrics),
			Templates:   len(st.Pack.Templates),
			Memories:    len(st.Pack.Memories),
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"starters": out})
}

func (s *Server) handlePreviewPack(w http.ResponseWriter, r *http.Request) {
	var in packRequest
	if !decode(w, r, &in) {
		return
	}
	pid := projectID(r)
	if strings.TrimSpace(in.URL) != "" {
		scan, err := s.orch.PreviewPackFromURL(r.Context(), pid, in.URL)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, scan)
		return
	}
	p, err := resolvePackPayload(in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	preview, err := s.orch.PreviewPack(r.Context(), pid, p)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"preview": preview})
}

func (s *Server) handleImportPack(w http.ResponseWriter, r *http.Request) {
	var in packRequest
	if !decode(w, r, &in) {
		return
	}
	pid := projectID(r)
	if strings.TrimSpace(in.URL) != "" {
		res, err := s.orch.ImportPackFromURL(r.Context(), pid, orchestrator.PackURLImportInput{
			URL:               in.URL,
			PackImportOptions: in.PackImportOptions,
		})
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusCreated, res)
		return
	}
	p, err := resolvePackPayload(in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	res, err := s.orch.ImportPack(r.Context(), pid, p, in.PackImportOptions)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, res)
}

func resolvePackPayload(in packRequest) (*pack.Pack, error) {
	switch {
	case strings.TrimSpace(in.Starter) != "":
		st, ok := pack.FindStarter(strings.TrimSpace(in.Starter))
		if !ok {
			return nil, fmt.Errorf("%w: starter pack %q not found", orchestrator.ErrNotFound, in.Starter)
		}
		p := st.Pack
		return &p, nil
	case strings.TrimSpace(in.Content) != "":
		p, err := pack.Parse([]byte(in.Content))
		if err != nil {
			return nil, fmt.Errorf("%w: %s", orchestrator.ErrInvalid, strings.TrimPrefix(err.Error(), pack.ErrInvalid.Error()+": "))
		}
		return p, nil
	case in.Pack != nil:
		p := *in.Pack
		if err := p.NormalizeAndValidate(); err != nil {
			return nil, fmt.Errorf("%w: %s", orchestrator.ErrInvalid, strings.TrimPrefix(err.Error(), pack.ErrInvalid.Error()+": "))
		}
		return &p, nil
	default:
		return nil, fmt.Errorf("%w: provide url, starter, content or pack", orchestrator.ErrInvalid)
	}
}

func (s *Server) writePackDownload(w http.ResponseWriter, p *pack.Pack, stem, format string) {
	if stem == "" {
		stem = "platform"
	}
	format = strings.ToLower(strings.TrimSpace(format))
	var (
		raw         []byte
		err         error
		ext         string
		contentType string
	)
	if format == "json" {
		raw, err = p.EncodeJSON()
		ext = ".pack.json"
		contentType = "application/json; charset=utf-8"
	} else {
		raw, err = p.EncodeYAML()
		ext = ".pack.yaml"
		contentType = "application/yaml; charset=utf-8"
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": stem + ext}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func splitQueryList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
