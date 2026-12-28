package orchestrator

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Exercise stored secret resolution, masking, snapshot persistence and the
// push retry queue through the real adapter without contacting a Jira site.
type jiraSyncTransport struct {
	t           *testing.T
	creates     int
	transitions int
}

func (j *jiraSyncTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	const token = "test-jira-secret"
	email, key, ok := req.BasicAuth()
	if !ok || email != "sync@example.test" || key != token {
		j.t.Error("Jira did not receive the stored credentials")
	}
	const issue = `{"key":"ENG-7","id":"10000","fields":{"project":{"key":"ENG"},"summary":"Imported test-jira-secret","updated":"2026-03-14T11:31:00.250+0000","status":{"statusCategory":{"key":"new"}}}}`
	status := 200
	var body string
	switch req.Method + " " + req.URL.Path {
	case "POST /rest/api/3/search/jql":
		body = `{"issues":[` + issue + `],"isLast":true}`
	case "GET /rest/api/3/issue/10000":
		body = issue
	case "GET /rest/api/3/issue/10000/comment":
		body = `{"total":1,"comments":[{"id":"20","author":{"displayName":"test-jira-secret"},"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"` + req.Header.Get("Authorization") + `"}]}]},"created":"2026-03-13T10:00:00Z","updated":"2026-03-13T10:00:00Z"}]}`
	case "POST /rest/api/3/issue":
		j.creates++
		status, body = 201, `{"id":"10001","key":"ENG-8"}`
	case "GET /rest/api/3/issue/10001":
		body = strings.NewReplacer("10000", "10001", "ENG-7", "ENG-8").Replace(issue)
	case "GET /rest/api/3/issue/10001/transitions":
		j.transitions++
		if j.transitions == 1 {
			status, body = 429, `{"message":"test-jira-secret"}`
		} else {
			body = `{"transitions":[{"id":"21","to":{"statusCategory":{"key":"done"}}}]}`
		}
	case "POST /rest/api/3/issue/10001/transitions":
		status = 204
	default:
		j.t.Errorf("unexpected Jira operation %s %s", req.Method, req.URL.Path)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func TestJiraSyncAndRetry(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Demo", t.TempDir())
	const secret = "sync@example.test:test-jira-secret"
	if _, err := o.CreateSecret(ctx, project.ID, SecretInput{Name: strp("JIRA_SYNC"), Value: strp(secret)}); err != nil {
		t.Fatal(err)
	}
	transport := &jiraSyncTransport{t: t}
	o.trackerNew = func(cfg issuetracker.Config) (issuetracker.Client, error) {
		cfg.HTTPClient.Transport = transport
		return issuetracker.New(cfg)
	}
	if _, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: strp("jira"), Repo: strp("eng"), BaseURL: strp("https://demo.atlassian.net"), TokenSecret: strp("JIRA_SYNC")}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	got, err := o.st.GetIssueByExternal(ctx, project.ID, issuetracker.Jira, "10000")
	if err != nil {
		t.Fatal(err)
	}
	comments, err := o.st.ListIssueComments(ctx, got.ID)
	if err != nil || len(comments) != 1 || got.Status != model.IssueBacklog {
		t.Fatal("missing imported issue or comment")
	}
	text := got.Title + got.External.Snapshot + comments[0].Author + comments[0].Body
	if strings.Contains(text, "test-jira-secret") || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte(secret))) {
		t.Fatal("stored an unmasked Jira credential")
	}
	local := createTestIssue(t, o, project.ID, "Closed", IssueInput{Status: issueStatusp(model.IssueDone)})
	o.FlushIssueTrackers(ctx)
	_, err = o.IssueExternalAction(ctx, project.ID, local.ID, IssueExternalInput{Action: "push"})
	if !errors.Is(err, ErrTrackerFailed) || strings.Contains(err.Error(), "test-jira-secret") {
		t.Fatal("expected a safe tracker failure")
	}
	mustSync(t, o, project.ID)
	linked, err := o.st.GetIssue(ctx, local.ID)
	if err != nil || linked.External == nil || linked.External.Key != "ENG-8" || parseSnapshot(linked.External.Snapshot).Status != "closed" || transport.creates != 1 || transport.transitions != 2 {
		t.Fatalf("expected one create and two transition attempts, got %d and %d", transport.creates, transport.transitions)
	}
}

type blockingJiraTransport struct {
	inner   *jiraSyncTransport
	started chan struct{}
	release chan struct{}
}

func (b *blockingJiraTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/rest/api/3/search/jql" {
		close(b.started)
		<-b.release
	}
	return b.inner.RoundTrip(req)
}

func TestJiraSyncSerializesTrackerChange(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Demo", t.TempDir())
	if _, err := o.CreateSecret(ctx, project.ID, SecretInput{Name: strp("JIRA_SYNC"), Value: strp("sync@example.test:test-jira-secret")}); err != nil {
		t.Fatal(err)
	}
	b := &blockingJiraTransport{inner: &jiraSyncTransport{t: t}, started: make(chan struct{}), release: make(chan struct{})}
	o.trackerNew = func(cfg issuetracker.Config) (issuetracker.Client, error) {
		cfg.HTTPClient.Transport = b
		return issuetracker.New(cfg)
	}
	if _, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: strp("jira"), Repo: strp("ENG"), BaseURL: strp("https://old.atlassian.net"), TokenSecret: strp("JIRA_SYNC"), Enabled: jiraBool(false)}); err != nil {
		t.Fatal(err)
	}
	initial, err := o.st.GetIssueTracker(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	initial.Enabled = true
	if _, err := o.st.PutIssueTracker(ctx, *initial); err != nil {
		t.Fatal(err)
	}
	syncDone := make(chan error, 1)
	go func() { _, err := o.SyncIssueTracker(ctx, project.ID); syncDone <- err }()
	<-b.started
	changed := make(chan error, 1)
	go func() {
		_, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{BaseURL: strp("https://new.atlassian.net"), Enabled: jiraBool(false)})
		changed <- err
	}()
	select {
	case err := <-changed:
		close(b.release)
		t.Fatalf("tracker changed during sync: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(b.release)
	if err := <-syncDone; err != nil {
		t.Fatal(err)
	}
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	tracker, err := o.st.GetIssueTracker(ctx, project.ID)
	if err != nil || tracker.BaseURL != "https://new.atlassian.net" || tracker.Cursor != nil {
		t.Fatalf("stale tracker: %+v, %v", tracker, err)
	}
	if _, err := o.st.GetIssueByExternal(ctx, project.ID, issuetracker.Jira, "10000"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old site link retained: %v", err)
	}
}

func jiraBool(v bool) *bool { return &v }
