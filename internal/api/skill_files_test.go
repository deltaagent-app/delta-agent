package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestSkillFilesEndpoints(t *testing.T) {
	installAPIFakeAgent(t, "claude")
	st := newTestStore(t)
	orch := orchestrator.New(orchestrator.Deps{
		Config:     config.Defaults(),
		Store:      st,
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv.Close)

	ctx := t.Context()
	project, err := orch.CreateProject(ctx, orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	skill, err := orch.CreateSkill(ctx, project.ID, orchestrator.SkillInput{
		Name: strPtr("pdf"), Instructions: strPtr("Run scripts/fill.py"),
	})
	if err != nil {
		t.Fatal(err)
	}
	base := srv.URL + "/api/skills/" + skill.ID

	// A skill written in Delta Agent has no files: an empty list, not null.
	var empty map[string]any
	if code := doJSON(t, "GET", base+"/files", nil, &empty); code != http.StatusOK {
		t.Fatalf("empty list status = %d", code)
	}
	if files, ok := empty["files"].([]any); !ok || len(files) != 0 {
		t.Fatalf("empty list = %#v", empty)
	}

	if _, err := st.ReplaceSkillFiles(ctx, skill.ID, []model.SkillFile{
		{Path: "scripts/fill.py", Executable: true, Data: []byte("#!/usr/bin/env python3\nprint('fill')\n")},
		{Path: "reference.md", Data: []byte("# Reference\n")},
		{Path: "assets/logo.png", Data: []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")},
	}); err != nil {
		t.Fatal(err)
	}

	var raw map[string][]map[string]any
	if code := doJSON(t, "GET", base+"/files", nil, &raw); code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	if len(raw["files"]) != 3 {
		t.Fatalf("list = %#v", raw)
	}
	for _, f := range raw["files"] {
		for _, key := range []string{"data", "content"} {
			if _, ok := f[key]; ok {
				t.Fatalf("list entry %v carries %q", f["path"], key)
			}
		}
	}
	var list struct {
		Files []model.SkillFile `json:"files"`
	}
	doJSON(t, "GET", base+"/files", nil, &list)
	if got := list.Files; got[0].Path != "assets/logo.png" || got[1].Path != "reference.md" ||
		got[2].Path != "scripts/fill.py" || !got[2].Executable || got[2].Size != 37 || got[2].SHA256 == "" {
		t.Fatalf("files = %+v", got)
	}

	fileURL := func(p string) string { return base + "/file?path=" + url.QueryEscape(p) }

	var text model.SkillFileView
	if code := doJSON(t, "GET", fileURL("scripts/fill.py"), nil, &text); code != http.StatusOK {
		t.Fatalf("text file status = %d", code)
	}
	if !text.Text || text.Name != "fill.py" || text.Path != "scripts/fill.py" || !text.Executable ||
		text.Size != 37 || !strings.Contains(text.Content, "print('fill')") || text.MediaType == "" {
		t.Fatalf("text file = %+v", text)
	}

	var md model.SkillFileView
	doJSON(t, "GET", fileURL("reference.md"), nil, &md)
	if !md.Text || md.MediaType != "text/markdown" || md.Content != "# Reference\n" {
		t.Fatalf("markdown file = %+v", md)
	}

	var bin model.SkillFileView
	if code := doJSON(t, "GET", fileURL("assets/logo.png"), nil, &bin); code != http.StatusOK {
		t.Fatalf("binary file status = %d", code)
	}
	if bin.Text || bin.Content != "" || bin.MediaType != "image/png" || bin.Size != 16 {
		t.Fatalf("binary file = %+v", bin)
	}

	if code := doJSON(t, "GET", fileURL("missing.md"), nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing file status = %d", code)
	}
	if code := doJSON(t, "GET", base+"/file", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("no path status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills/skl_missing/files", nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing skill list status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills/skl_missing/file?path=reference.md", nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing skill file status = %d", code)
	}
}
