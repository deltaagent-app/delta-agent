package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func doJSONProject(t *testing.T, method, url, projectID string, body any, out any) int {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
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
			t.Fatalf("decode %s: %v", url, err)
		}
	}
	return resp.StatusCode
}

func TestArtifactEndpoints(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Pulse"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}

	var created model.Artifact
	code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "Landing page", "description": "Launch page",
		"type": "page",
		"html": "<!doctype html><html><body><h1>Launch</h1></body></html>",
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create artifact status = %d (%+v)", code, created)
	}
	if created.Type != model.ArtifactTypeHTML || created.ProjectID != project.ID ||
		created.Version != 1 || created.CreatedBy != model.ArtifactByUser {
		t.Fatalf("created artifact = %+v", created)
	}

	var list struct {
		Artifacts []model.ArtifactSummary `json:"artifacts"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts?type=html&q=landing", project.ID, nil, &list); code != http.StatusOK {
		t.Fatalf("list artifacts status = %d", code)
	}
	if len(list.Artifacts) != 1 || list.Artifacts[0].ID != created.ID ||
		list.Artifacts[0].SizeBytes == 0 {
		t.Fatalf("artifact list = %+v", list.Artifacts)
	}

	var fetched model.Artifact
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+created.ID, "", nil, &fetched); code != http.StatusOK {
		t.Fatalf("get artifact status = %d", code)
	}
	if !strings.Contains(fetched.HTML, "<h1>Launch</h1>") {
		t.Fatalf("artifact html = %q", fetched.HTML)
	}

	// The raw view is a sandboxed HTML response.
	resp, err := http.Get(srv.URL + "/api/artifacts/" + created.ID + "/raw")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("raw status = %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "<h1>Launch</h1>") {
		t.Fatalf("raw body = %q", body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("raw CSP = %q", resp.Header.Get("Content-Security-Policy"))
	}

	var updated model.Artifact
	if code := doJSONProject(t, "PATCH", srv.URL+"/api/artifacts/"+created.ID, "", map[string]any{
		"html": "<!doctype html><html><body><h1>Launch v2</h1></body></html>",
	}, &updated); code != http.StatusOK {
		t.Fatalf("update artifact status = %d", code)
	}
	if updated.Version != 2 || !strings.Contains(updated.HTML, "Launch v2") {
		t.Fatalf("updated artifact = %+v", updated)
	}

	// The other project does not see it.
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts", other.ID, nil, &list); code != http.StatusOK {
		t.Fatalf("other project list status = %d", code)
	}
	if len(list.Artifacts) != 0 {
		t.Fatalf("artifact leaked into another project: %+v", list.Artifacts)
	}

	var bodyErr errBody
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "Bad", "type": "hologram", "html": "<html></html>",
	}, &bodyErr); code != http.StatusBadRequest {
		t.Fatalf("bad type status = %d", code)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", "", map[string]any{
		"title": "No project", "html": "<html></html>",
	}, &bodyErr); code != http.StatusBadRequest {
		t.Fatalf("no project status = %d", code)
	}

	if code := doJSONProject(t, "DELETE", srv.URL+"/api/artifacts/"+created.ID, "", nil, &bodyErr); code != http.StatusOK {
		t.Fatalf("delete artifact status = %d", code)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+created.ID, "", nil, &bodyErr); code != http.StatusNotFound {
		t.Fatalf("deleted artifact status = %d", code)
	}
}

func TestTaskArtifactsEndpoint(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	autostart := false
	task, err := orch.CreateTask(t.Context(), orchestrator.CreateTaskInput{
		ProjectID: project.ID, Prompt: "make a page", Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "Task page", "type": "html", "task_id": task.ID,
		"html": "<html><body>page</body></html>",
	}, nil); code != http.StatusCreated {
		t.Fatalf("create task artifact status = %d", code)
	}
	var list struct {
		Artifacts []model.ArtifactSummary `json:"artifacts"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/tasks/"+task.ID+"/artifacts", "", nil, &list); code != http.StatusOK {
		t.Fatalf("task artifacts status = %d", code)
	}
	if len(list.Artifacts) != 1 || list.Artifacts[0].TaskID != task.ID {
		t.Fatalf("task artifacts = %+v", list.Artifacts)
	}
}

func TestCreateTaskReferencesArtifacts(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Pulse"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	deck, err := orch.CreateArtifact(t.Context(), project.ID, orchestrator.ArtifactInput{
		Title: strPtr("Launch deck"), Type: strPtr("slides"), HTML: strPtr("<html>deck</html>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := orch.CreateArtifact(t.Context(), other.ID, orchestrator.ArtifactInput{
		Title: strPtr("Theirs"), HTML: strPtr("<html>x</html>"),
	})
	if err != nil {
		t.Fatal(err)
	}

	var task model.TaskView
	code := doJSONProject(t, "POST", srv.URL+"/api/tasks", project.ID, map[string]any{
		"project_id": project.ID, "prompt": "Tighten the deck", "autostart": false,
		"artifact_ids": []string{deck.ID},
	}, &task)
	if code != http.StatusCreated {
		t.Fatalf("create task status = %d (%+v)", code, task)
	}
	if len(task.ArtifactRefs) != 1 || task.ArtifactRefs[0].ID != deck.ID || task.ArtifactRefs[0].Title != "Launch deck" {
		t.Fatalf("artifact_refs = %+v", task.ArtifactRefs)
	}
	if !strings.Contains(task.Context, "## Delta Agent artifacts\n") {
		t.Fatalf("task context lacks the artifacts skill: %q", task.Context)
	}

	var problem map[string]any
	if code := doJSONProject(t, "POST", srv.URL+"/api/tasks", project.ID, map[string]any{
		"project_id": project.ID, "prompt": "x", "autostart": false,
		"artifact_ids": []string{theirs.ID},
	}, &problem); code != http.StatusBadRequest {
		t.Fatalf("foreign artifact status = %d (%v)", code, problem)
	}
}

func TestImageArtifactEndpoints(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	var upload model.Image
	if code := uploadImage(t, srv.URL+"/api/images", project.ID, "file", "shot.png", apiTestPNG, &upload); code != http.StatusCreated {
		t.Fatalf("upload status = %d", code)
	}

	var created model.Artifact
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "Home page, desktop", "image_id": upload.ID,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create image artifact status = %d (%+v)", code, created)
	}
	if created.Type != model.ArtifactTypeImage || created.MIME != "image/png" ||
		created.HTML != "" || created.SizeBytes != len(apiTestPNG) {
		t.Fatalf("created image artifact = %+v", created)
	}

	var list struct {
		Artifacts []model.ArtifactSummary `json:"artifacts"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts?type=image", project.ID, nil, &list); code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	if len(list.Artifacts) != 1 || list.Artifacts[0].MIME != "image/png" {
		t.Fatalf("image list = %+v", list.Artifacts)
	}

	// The raw view serves the bytes as the sniffed type, never as HTML.
	for query, disposition := range map[string]string{"": "inline", "?download=1": "attachment"} {
		resp, err := http.Get(srv.URL + "/api/artifacts/" + created.ID + "/raw" + query)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Equal(body, apiTestPNG) {
			t.Fatalf("raw%s = %d, %d bytes", query, resp.StatusCode, len(body))
		}
		if got := resp.Header.Get("Content-Type"); got != "image/png" {
			t.Fatalf("raw content type = %q", got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("raw nosniff = %q", got)
		}
		if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, disposition) ||
			!strings.Contains(got, `filename=home-page-desktop.png`) {
			t.Fatalf("raw%s disposition = %q", query, got)
		}
	}

	var bodyErr errBody
	if code := doJSONProject(t, "PATCH", srv.URL+"/api/artifacts/"+created.ID, "", map[string]any{
		"html": "<html>not an image</html>",
	}, &bodyErr); code != http.StatusBadRequest {
		t.Fatalf("html on image status = %d", code)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "No bytes", "type": "image",
	}, &bodyErr); code != http.StatusBadRequest {
		t.Fatalf("image without bytes status = %d", code)
	}
}

func TestArtifactHistoryEndpoints(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	var a model.Artifact
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts", project.ID, map[string]any{
		"title": "Plan", "type": "doc", "html": "<h1>Plan</h1>\n<p>one</p>",
	}, &a); code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	if code := doJSONProject(t, "PATCH", srv.URL+"/api/artifacts/"+a.ID, project.ID, map[string]any{
		"html": "<h1>Plan</h1>\n<p>two <script>alert(1)</script></p>",
	}, &a); code != http.StatusOK || a.Version != 2 {
		t.Fatalf("patch = %d, v%d", code, a.Version)
	}

	var list struct {
		ArtifactID       string                  `json:"artifact_id"`
		Revisions        []model.ArtifactVersion `json:"revisions"`
		MaxRevisions     int                     `json:"max_revisions"`
		MaxRevisionBytes int                     `json:"max_revision_bytes"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/revisions", project.ID, nil, &list); code != http.StatusOK {
		t.Fatalf("list revisions = %d", code)
	}
	if len(list.Revisions) != 2 || !list.Revisions[0].Current || list.Revisions[1].Version != 1 ||
		list.Revisions[1].CreatedBy != model.ArtifactByUser || list.MaxRevisions != 50 || list.MaxRevisionBytes != 32<<20 {
		t.Fatalf("revisions = %+v", list)
	}

	var rev model.ArtifactRevision
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/revisions/1", project.ID, nil, &rev); code != http.StatusOK ||
		rev.HTML != "<h1>Plan</h1>\n<p>one</p>" || rev.Version != 1 || rev.ArtifactID != a.ID {
		t.Fatalf("get revision = %d %+v", code, rev)
	}
	for _, path := range []string{"/revisions/0", "/revisions/x", "/revisions/9"} {
		var e errBody
		code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+path, project.ID, nil, &e)
		want := http.StatusBadRequest
		if path == "/revisions/9" {
			want = http.StatusNotFound
		}
		if code != want {
			t.Fatalf("GET %s = %d (%+v), want %d", path, code, e, want)
		}
	}

	// An old version is served under the same sandbox as the current one.
	resp, err := http.Get(srv.URL + "/api/artifacts/" + a.ID + "/revisions/1/raw")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || string(body) != "<h1>Plan</h1>\n<p>one</p>" {
		t.Fatalf("raw revision = %d %v %q", resp.StatusCode, resp.Header, body)
	}

	// The diff is JSON data: the markup comes back as text, never rendered.
	var diff orchestrator.ArtifactDiff
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/diff?from=1", project.ID, nil, &diff); code != http.StatusOK {
		t.Fatalf("diff = %d", code)
	}
	if diff.To.Version != 2 || diff.Added != 1 || diff.Removed != 1 || len(diff.Hunks) != 1 {
		t.Fatalf("diff = %+v", diff)
	}
	var sawScript bool
	for _, line := range diff.Hunks[0].Lines {
		if line.Kind == "add" && strings.Contains(line.Text, "<script>alert(1)</script>") {
			sawScript = true
		}
	}
	if !sawScript {
		t.Fatalf("diff lines = %+v", diff.Hunks[0].Lines)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/diff?from=1&to=2&mode=text", project.ID, nil, &diff); code != http.StatusOK ||
		diff.Mode != "text" {
		t.Fatalf("text diff = %d %+v", code, diff)
	}
	for _, q := range []string{"", "?from=x", "?from=1&to=0", "?from=1&mode=pdf"} {
		if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/diff"+q, project.ID, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("diff%s = %d, want 400", q, code)
		}
	}

	var restored model.Artifact
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts/"+a.ID+"/restore", project.ID,
		map[string]any{"version": 1}, &restored); code != http.StatusOK ||
		restored.Version != 3 || restored.RestoredFrom != 1 || restored.HTML != "<h1>Plan</h1>\n<p>one</p>" {
		t.Fatalf("restore = %d %+v", code, restored)
	}
	var conflict errBody
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts/"+a.ID+"/restore", project.ID,
		map[string]any{"version": 3}, &conflict); code != http.StatusConflict {
		t.Fatalf("restore current = %d %+v", code, conflict)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts/"+a.ID+"/restore", project.ID,
		map[string]any{}, nil); code != http.StatusBadRequest {
		t.Fatalf("restore without version = %d", code)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/art_missing/revisions", project.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing artifact revisions = %d", code)
	}

	// Deleting the artifact takes its history with it.
	if code := doJSONProject(t, "DELETE", srv.URL+"/api/artifacts/"+a.ID, project.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/artifacts/"+a.ID+"/revisions/1", project.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("revision after delete = %d", code)
	}
}

// doRawProject sends body as is, so a test can choose the JSON encoding.
func doRawProject(t *testing.T, method, url, projectID string, body []byte, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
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
			t.Fatalf("decode %s: %v", url, err)
		}
	}
	return resp.StatusCode
}

// artifactDoc returns an ASCII document of exactly size bytes, dense with
// the markup Go's encoder escapes.
func artifactDoc(size int, fill string) string {
	const head, tail = "<!doctype html><html><body>", "</body></html>"
	var b strings.Builder
	b.WriteString(head)
	for b.Len() < size-len(tail) {
		b.WriteString(fill)
	}
	doc := b.String()[:size-len(tail)] + tail
	return doc
}

// The artifact routes accept every document a delta-agent:artifact block can
// publish, however the client escapes it; a body over the cap is a 413 that
// names the limit, not a parse error.
func TestArtifactBodyLimit(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Worst case: a document at the cap with every byte a six-byte \u escape.
	doc := artifactDoc(artifactspkg.MaxHTMLBytes, `<g id="n"><rect/></g>`)
	var raw bytes.Buffer
	raw.WriteString(`{"title":"Diagram","type":"whiteboard","html":"`)
	for i := 0; i < len(doc); i++ {
		fmt.Fprintf(&raw, `\u%04x`, doc[i])
	}
	raw.WriteString(`"}`)
	var created model.Artifact
	if code := doRawProject(t, "POST", srv.URL+"/api/artifacts", project.ID, raw.Bytes(), &created); code != http.StatusCreated {
		t.Fatalf("create escaped artifact of %d bytes: status = %d", raw.Len(), code)
	}
	if created.HTML != doc || created.Version != 1 {
		t.Fatalf("created artifact: version %d, html %d bytes, want %d", created.Version, len(created.HTML), len(doc))
	}

	// A revision through PATCH, encoded as Go encodes it, over the old 1 MiB
	// shared cap.
	revised := artifactDoc(artifactspkg.MaxHTMLBytes, `<p class="a">&amp;</p>`)
	body, err := json.Marshal(map[string]any{"html": revised})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= maxJSONBody {
		t.Fatalf("PATCH body is %d bytes; the test needs more than %d", len(body), maxJSONBody)
	}
	var updated model.Artifact
	if code := doRawProject(t, "PATCH", srv.URL+"/api/artifacts/"+created.ID, "", body, &updated); code != http.StatusOK {
		t.Fatalf("update artifact of %d bytes: status = %d", len(body), code)
	}
	if updated.HTML != revised || updated.Version != 2 {
		t.Fatalf("updated artifact: version %d, html %d bytes", updated.Version, len(updated.HTML))
	}

	// One byte over the route's cap.
	over := []byte(`{"title":"Diagram","html":"` + strings.Repeat("a", maxArtifactBody) + `"}`)
	over = over[:maxArtifactBody+1]
	var bodyErr errBody
	if code := doRawProject(t, "POST", srv.URL+"/api/artifacts", project.ID, over, &bodyErr); code != http.StatusRequestEntityTooLarge ||
		bodyErr.Error.Code != "payload_too_large" ||
		!strings.Contains(bodyErr.Error.Message, fmt.Sprintf("%d KiB", maxArtifactBody>>10)) {
		t.Fatalf("over-cap body: status %d, error %+v", code, bodyErr.Error)
	}

	// A body within the cap still has its document checked.
	bodyErr = errBody{}
	if code := doJSONProject(t, "PATCH", srv.URL+"/api/artifacts/"+created.ID, "", map[string]any{
		"html": artifactDoc(artifactspkg.MaxHTMLBytes+1, "<i></i>"),
	}, &bodyErr); code != http.StatusBadRequest ||
		bodyErr.Error.Code != "invalid_input" || !strings.Contains(bodyErr.Error.Message, "1536 KiB") {
		t.Fatalf("over-cap document: status %d, error %+v", code, bodyErr.Error)
	}

	// Other routes keep the shared cap, and say so.
	bodyErr = errBody{}
	pad := strings.Repeat("a", maxJSONBody)
	if code := doJSONProject(t, "POST", srv.URL+"/api/artifacts/"+created.ID+"/restore", "", map[string]any{
		"version": 1, "pad": pad,
	}, &bodyErr); code != http.StatusRequestEntityTooLarge ||
		bodyErr.Error.Code != "payload_too_large" || !strings.Contains(bodyErr.Error.Message, "1024 KiB") {
		t.Fatalf("over-cap restore body: status %d, error %+v", code, bodyErr.Error)
	}
}
