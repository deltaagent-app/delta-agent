package api

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The list answers from the database alone; the status endpoint reads only a
// request the project's tasks recorded, and reports a signed-out CLI inside
// the status rather than as a failed call.
func TestPullRequestEndpoints(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const pr = "https://github.com/acme/shop/pull/9"
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_pr", ProjectID: project.ID, Title: "Add the cart", Prompt: "p",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_pr", TaskID: "tsk_pr", Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, Branch: "platform/cart", BaseBranch: "main", PRURL: pr, StartedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	var report model.PullRequestReport
	if code := doJSONProject(t, "GET", srv.URL+"/api/pull-requests", project.ID, nil, &report); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	if len(report.PullRequests) != 1 || report.PullRequests[0].URL != pr ||
		report.PullRequests[0].Provider != "github" || report.PullRequests[0].Tasks[0].ID != "tsk_pr" ||
		report.PullRequests[0].Status != nil {
		t.Fatalf("report = %+v", report)
	}
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/pull-requests", nil, &body); code != http.StatusBadRequest {
		t.Fatalf("list without a project = %d %+v", code, body)
	}

	// A gh that is installed but signed out: exit 4, as gh does.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"),
		[]byte("#!/bin/sh\necho 'To get started with GitHub CLI, please run:  gh auth login' >&2\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	statusURL := srv.URL + "/api/pull-requests/status?url=" + url.QueryEscape(pr)
	var status model.PullRequestStatus
	if code := doJSONProject(t, "GET", statusURL, project.ID, nil, &status); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if status.URL != pr || status.Number != 9 || status.ErrorCode != "gh_unauthenticated" || status.Error == "" {
		t.Fatalf("status = %+v", status)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/pull-requests", project.ID, nil, &report); code != http.StatusOK ||
		report.PullRequests[0].Status == nil || report.PullRequests[0].Status.ErrorCode != "gh_unauthenticated" {
		t.Fatalf("list after a read = %d %+v", code, report.PullRequests[0].Status)
	}

	var statuses model.PullRequestStatusReport
	if code := doJSONProject(t, "GET", srv.URL+"/api/pull-requests/statuses?url="+url.QueryEscape(pr)+
		"&url="+url.QueryEscape("https://github.com/evil/x/pull/1"), project.ID, nil, &statuses); code != http.StatusOK ||
		len(statuses.Statuses) != 1 || statuses.Statuses[0].URL != pr || statuses.Statuses[0].ErrorCode != "gh_unauthenticated" {
		t.Fatalf("statuses = %d %+v", code, statuses)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/pull-requests/statuses", project.ID, nil, &body); code != http.StatusBadRequest {
		t.Fatalf("statuses without a url = %d %+v", code, body)
	}

	other := srv.URL + "/api/pull-requests/status?url=" + url.QueryEscape("https://github.com/evil/x/pull/1")
	if code := doJSONProject(t, "GET", other, project.ID, nil, &body); code != http.StatusNotFound {
		t.Fatalf("status of an unrecorded request = %d %+v", code, body)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/pull-requests/status", project.ID, nil, &body); code != http.StatusBadRequest {
		t.Fatalf("status without a url = %d %+v", code, body)
	}
}
