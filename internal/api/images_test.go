package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// apiTestPNG is a valid 1×1 PNG.
var apiTestPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0d, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0xf0,
	0x1f, 0x00, 0x05, 0x00, 0x01, 0xff, 0x89, 0x99, 0x3d, 0x1d, 0x00, 0x00,
	0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func uploadImage(t *testing.T, url, projectID, field, name string, data []byte, out any) int {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if projectID != "" {
		req.Header.Set(projectHeader, projectID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil && err != io.EOF {
			t.Fatalf("decode upload: %v", err)
		}
	}
	return resp.StatusCode
}

func TestImageEndpoints(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}

	var img model.Image
	if code := uploadImage(t, srv.URL+"/api/images", project.ID, "file", "shot.png", apiTestPNG, &img); code != http.StatusCreated {
		t.Fatalf("upload = %d", code)
	}
	if img.MIME != "image/png" || img.Name != "shot.png" || img.ProjectID != project.ID || img.Size != int64(len(apiTestPNG)) {
		t.Fatalf("uploaded = %+v", img)
	}

	resp, err := http.Get(srv.URL + "/api/images/" + img.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, apiTestPNG) {
		t.Fatalf("get = %d, %d bytes", resp.StatusCode, len(body))
	}
	for header, want := range map[string]string{
		"Content-Type":           "image/png",
		"X-Content-Type-Options": "nosniff",
		"Content-Disposition":    `inline; filename=shot.png`,
	} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("CSP = %q", csp)
	}

	var apiErr struct {
		Error struct{ Code string } `json:"error"`
	}
	if code := uploadImage(t, srv.URL+"/api/images", project.ID, "file", "evil.png",
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), &apiErr); code != http.StatusBadRequest {
		t.Fatalf("svg upload = %d", code)
	}
	if code := uploadImage(t, srv.URL+"/api/images", project.ID, "other", "a.png", apiTestPNG, &apiErr); code != http.StatusBadRequest || apiErr.Error.Code != "invalid_upload" {
		t.Fatalf("no file field = %d %+v", code, apiErr)
	}
	big := append(append([]byte{}, apiTestPNG...), make([]byte, orchestrator.MaxImageBytes)...)
	if code := uploadImage(t, srv.URL+"/api/images", project.ID, "file", "big.png", big, &apiErr); code != http.StatusRequestEntityTooLarge || apiErr.Error.Code != "image_too_large" {
		t.Fatalf("oversized upload = %d %+v", code, apiErr)
	}
	if code := doJSONProject(t, http.MethodPost, srv.URL+"/api/images", project.ID, map[string]string{"x": "y"}, &apiErr); code != http.StatusUnsupportedMediaType {
		t.Fatalf("json upload = %d", code)
	}
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/images/img_missing", project.ID, nil, &apiErr); code != http.StatusNotFound {
		t.Fatalf("missing image = %d", code)
	}

	// A task brief names the upload by id.
	var task model.TaskView
	if code := doJSONProject(t, http.MethodPost, srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": "Fix the layout", "project_id": project.ID, "autostart": false,
		"image_ids": []string{img.ID},
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task = %d", code)
	}
	if len(task.ImageRefs) != 1 || task.ImageRefs[0].ID != img.ID || task.ImageRefs[0].Name != "shot.png" {
		t.Fatalf("task image refs = %+v", task.ImageRefs)
	}

	// An upload is single-use: a second task cannot share the row that the
	// first task's retention will delete.
	if code := doJSONProject(t, http.MethodPost, srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": "Use the same shot", "project_id": project.ID, "autostart": false,
		"image_ids": []string{img.ID},
	}, &apiErr); code != http.StatusBadRequest || apiErr.Error.Code != "invalid_input" {
		t.Fatalf("reuse claimed image = %d %+v, want 400 invalid_input", code, apiErr)
	}
}
