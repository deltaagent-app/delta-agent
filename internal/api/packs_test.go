package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestPacksAPIEndpoints(t *testing.T) {
	st := newTestStore(t)
	orch := orchestrator.New(orchestrator.Deps{
		Config:     config.Defaults(),
		Store:      st,
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	h := NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler()

	do := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		r.Host = "127.0.0.1:8789"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// Create a project.
	projBody := `{"runs_in":"host","name":"PackProj","path":"` + t.TempDir() + `"}`
	rec := do(http.MethodPost, "/api/projects", projBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", rec.Code, rec.Body.String())
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &proj); err != nil {
		t.Fatal(err)
	}

	// List starter packs.
	rec = do(http.MethodGet, "/api/packs/starters", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("starters: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "go-review-gate") {
		t.Fatalf("expected go-review-gate starter, got %s", rec.Body.String())
	}

	// Preview starter pack.
	rec = do(http.MethodPost, "/api/packs/preview?project_id="+proj.ID, `{"starter":"go-review-gate"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview starter: %d %s", rec.Code, rec.Body.String())
	}
	var prevResp struct {
		Preview orchestrator.PackPreview `json:"preview"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prevResp); err != nil {
		t.Fatal(err)
	}
	if prevResp.Preview.Counts.Add != 3 || prevResp.Preview.Counts.Skip != 0 {
		t.Fatalf("expected 3 additions, got %+v", prevResp.Preview)
	}

	// Import starter pack.
	rec = do(http.MethodPost, "/api/packs/import?project_id="+proj.ID, `{"starter":"go-review-gate"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import starter: %d %s", rec.Code, rec.Body.String())
	}
	var impResp orchestrator.PackImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if len(impResp.Skills) != 1 || len(impResp.Rubrics) != 1 || len(impResp.Templates) != 1 || impResp.Created != 3 {
		t.Fatalf("unexpected import response: %+v", impResp)
	}

	// Export that skill as YAML.
	rec = do(http.MethodGet, "/api/packs/export?project_id="+proj.ID+"&skill_ids="+impResp.Skills[0].ID+"&format=yaml", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("export skill: %d %s", rec.Code, rec.Body.String())
	}
	exportedYAML := rec.Body.String()
	if !strings.Contains(exportedYAML, "kind: platform-pack") || !strings.Contains(exportedYAML, "Go review checklist") {
		t.Fatalf("unexpected exported YAML:\n%s", exportedYAML)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), ".pack.yaml") {
		t.Fatalf("unexpected Content-Disposition: %q", rec.Header().Get("Content-Disposition"))
	}

	// Export whole project as JSON.
	rec = do(http.MethodGet, "/api/packs/export?project_id="+proj.ID+"&all=1&format=json", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("export all: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"kind": "platform-pack"`) {
		t.Fatalf("unexpected exported JSON:\n%s", rec.Body.String())
	}

	// Preview pasted YAML against the same project: all unchanged.
	payload, _ := json.Marshal(map[string]string{"content": exportedYAML})
	req := httptest.NewRequest(http.MethodPost, "/api/packs/preview?project_id="+proj.ID, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8789"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview pasted yaml: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prevResp); err != nil {
		t.Fatal(err)
	}
	if prevResp.Preview.Counts.Unchanged != 1 {
		t.Fatalf("expected 1 unchanged item (the skill), got %+v", prevResp.Preview)
	}
}
