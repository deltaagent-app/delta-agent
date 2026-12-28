package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// bundleFiles reads a bundle's files by their name inside its folder.
func bundleFiles(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		_, name, _ := strings.Cut(f.Name, "/")
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[name] = string(body)
	}
	return out
}

func TestSupportBundle(t *testing.T) {
	stub := &stubChecks{}
	srv, _, _ := newPhase4Server(t, Options{
		Checks: stub.run,
		Environment: func(context.Context) bugreport.Environment {
			return bugreport.Environment{Platform: "test", OS: "linux", Arch: "amd64", Backend: "direct", Source: "server",
				Agents: []bugreport.Agent{{Kind: "claude", Version: "2.1.3", Compatibility: "ok"}}}
		},
	}, func(c *config.Config) {
		c.Server.Token = "operator-token-1234"
		c.Support.IssueURL = "https://github.com/acme/platform/issues"
	})
	auth := bearer("operator-token-1234")

	var created model.TaskView
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "Rotate the Globex billing key", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, auth)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}

	code, header, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/support/bundle?task="+created.ID, nil, auth)
	if code != http.StatusOK {
		t.Fatalf("bundle = %d %s", code, raw)
	}
	if header.Get("Content-Type") != "application/zip" || header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(header.Get("Content-Disposition"), `attachment; filename="delta-agent-bug-report-`) {
		t.Fatalf("headers = %v", header)
	}
	files := bundleFiles(t, raw)
	for _, name := range []string{"README.txt", "report.md", "environment.json", "doctor.txt", "doctor.json",
		"config.toml", "task/task.json", "task/events.jsonl"} {
		if _, ok := files[name]; !ok {
			t.Errorf("bundle lacks %s; it holds %v", name, keys(files))
		}
	}
	if _, ok := files["task/messages.jsonl"]; ok {
		t.Error("the conversation is in a bundle that did not ask for it")
	}
	for name, body := range files {
		for _, leak := range []string{"Globex", "operator-token-1234", "github.com/acme"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s holds %q", name, leak)
			}
		}
	}
	if !strings.Contains(files["config.toml"], `token = "[redacted]"`) || !strings.Contains(files["config.toml"], `issue_url = "https://[redacted]"`) {
		t.Errorf("config.toml:\n%s", files["config.toml"])
	}
	if !strings.Contains(files["doctor.txt"], "WARN  agent codex not found in PATH") ||
		!strings.Contains(files["task/task.json"], `"id": "`+created.ID+`"`) ||
		!strings.Contains(files["report.md"], "Agents: claude 2.1.3") {
		t.Errorf("doctor:\n%s\ntask:\n%s\nreport:\n%s", files["doctor.txt"], files["task/task.json"], files["report.md"])
	}
	if got := stub.last(); !got.Full || got.Deep {
		t.Errorf("checks ran with %+v, want full and not deep", got)
	}

	// The person may include the brief and conversation.
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/support/bundle?task="+created.ID+"&messages=1&lines=5", nil, auth)
	if code != http.StatusOK {
		t.Fatalf("bundle with messages = %d %s", code, raw)
	}
	files = bundleFiles(t, raw)
	if !strings.Contains(files["task/task.json"], "Rotate the Globex billing key") {
		t.Errorf("task.json lacks the brief:\n%s", files["task/task.json"])
	}
	if _, ok := files["task/messages.jsonl"]; !ok {
		t.Error("the conversation is missing")
	}

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"?task=tsk_missing", http.StatusNotFound},
		{"?messages=1", http.StatusBadRequest},
		{"?lines=0", http.StatusBadRequest},
		{"?lines=many", http.StatusBadRequest},
	} {
		if code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/support/bundle"+tc.query, nil, auth); code != tc.want {
			t.Errorf("bundle%s = %d %s, want %d", tc.query, code, raw, tc.want)
		}
	}

	var rep supportReport
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/support/report", nil, auth)
	if code != http.StatusOK || json.Unmarshal(raw, &rep) != nil {
		t.Fatalf("report = %d %s", code, raw)
	}
	if rep.IssueURL != "https://github.com/acme/platform/issues" || rep.IssuePublic || rep.Version != "test" ||
		!strings.Contains(rep.Summary, "- Delta Agent: test") || !strings.Contains(rep.Summary, "- System checks: 1 warned, nothing failed") {
		t.Errorf("report = %+v", rep)
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
