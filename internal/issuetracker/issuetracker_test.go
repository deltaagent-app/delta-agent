package issuetracker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		provider, repo, base string
		wantRepo             string
		ok                   bool
	}{
		{"github", "acme/app.git", "", "acme/app", true},
		{"GitHub", " /acme/app/ ", "", "acme/app", true},
		{"github", "acme", "", "", false},
		{"gitlab", "group/sub/app", "https://git.example.com", "group/sub/app", true},
		{"gitlab", "app", "", "", false},
		{"linear", "eng", "", "ENG", true},
		{"linear", "eng-1", "", "", false},
		{"jira", "X", "", "", false},
		{"github", "a/b", "ftp://x", "", false},
	}
	for _, c := range cases {
		_, repo, _, err := Validate(c.provider, c.repo, c.base)
		if (err == nil) != c.ok {
			t.Errorf("Validate(%q, %q, %q) err = %v, want ok %v", c.provider, c.repo, c.base, err, c.ok)
			continue
		}
		if c.ok && repo != c.wantRepo {
			t.Errorf("Validate(%q, %q) repo = %q, want %q", c.provider, c.repo, repo, c.wantRepo)
		}
	}
}

func TestCLIHostAndAPIRoots(t *testing.T) {
	if got := CLIHost(GitHub, ""); got != "github.com" {
		t.Fatalf("github host %q", got)
	}
	if got := CLIHost(GitHub, "https://ghe.example.com"); got != "ghe.example.com" {
		t.Fatalf("ghe host %q", got)
	}
	if got := CLIHost(GitLab, ""); got != "gitlab.com" {
		t.Fatalf("gitlab host %q", got)
	}
	if got := CLIHost(Linear, ""); got != "" {
		t.Fatalf("linear host %q", got)
	}
	if got := githubAPI("https://ghe.example.com"); got != "https://ghe.example.com/api/v3" {
		t.Fatalf("ghe api %q", got)
	}
	if got := gitlabAPI(""); got != "https://gitlab.com/api/v4" {
		t.Fatalf("gitlab api %q", got)
	}
}

func TestNewNeedsToken(t *testing.T) {
	if _, err := New(Config{Provider: GitHub, Repo: "a/b"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestGitHubClient(t *testing.T) {
	var gotPatch map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues":
			if r.URL.Query().Get("state") != "open" {
				t.Errorf("first listing state = %q, want open", r.URL.Query().Get("state"))
			}
			_, _ = io.WriteString(w, `[
				{"number":1,"html_url":"https://github.com/acme/app/issues/1","title":"Bug","body":"b","state":"open","updated_at":"2026-12-01T10:00:00Z","labels":[{"name":"bug"}]},
				{"number":2,"title":"PR","state":"open","pull_request":{}}]`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/issues/1":
			_ = json.NewDecoder(r.Body).Decode(&gotPatch)
			_, _ = io.WriteString(w, `{"number":1,"title":"Bug","state":"closed","state_reason":"not_planned","labels":[]}`)
		case r.URL.Path == "/repos/acme/app/issues/9":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Provider: GitHub, Repo: "acme/app", BaseURL: srv.URL + "/", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	// A base with a path is used as given; the test server has none, so use
	// the root explicitly.
	c.(*githubClient).base = srv.URL
	ctx := context.Background()
	list, err := c.List(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Key != "#1" || list[0].Labels[0] != "bug" || !list[0].Open || list[0].StatusKey != "open" {
		t.Fatalf("list = %+v", list)
	}
	cancelled := model.IssueCancelled
	got, err := c.Update(ctx, "1", Fields{Status: &cancelled})
	if err != nil {
		t.Fatal(err)
	}
	if gotPatch["state"] != "closed" || gotPatch["state_reason"] != "not_planned" {
		t.Fatalf("patch = %v", gotPatch)
	}
	if got.Open || got.Status != model.IssueCancelled || got.StatusKey != "cancelled" {
		t.Fatalf("updated = %+v", got)
	}
	if _, err := c.Get(ctx, "#9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing err = %v", err)
	}
	bad, _ := New(Config{Provider: GitHub, Repo: "acme/app", Token: "nope"})
	bad.(*githubClient).base = srv.URL
	if err := bad.Check(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("check err = %v", err)
	}
}

func TestGitLabClient(t *testing.T) {
	var gotPut map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.EscapedPath(), "/api/v4/projects/grp%2Fapp") {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("updated_after") == "" {
				t.Errorf("listing since a time has no updated_after")
			}
			_, _ = io.WriteString(w, `[{"iid":4,"web_url":"u","title":"T","description":"d","state":"closed","labels":["x"],"updated_at":"2026-12-01T10:00:00Z"}]`)
		case http.MethodPut:
			_ = json.NewDecoder(r.Body).Decode(&gotPut)
			_, _ = io.WriteString(w, `{"iid":4,"title":"T2","state":"opened","labels":["a","b"]}`)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Provider: GitLab, Repo: "grp/app", BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	list, err := c.List(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Open || list[0].Status != model.IssueDone || list[0].StatusKey != "closed" {
		t.Fatalf("list = %+v", list)
	}
	title, labels, open := "T2", []string{"a", "b"}, model.IssueBacklog
	got, err := c.Update(ctx, "4", Fields{Title: &title, Labels: &labels, Status: &open})
	if err != nil {
		t.Fatal(err)
	}
	if gotPut["labels"] != "a,b" || gotPut["state_event"] != "reopen" || gotPut["title"] != "T2" {
		t.Fatalf("put = %v", gotPut)
	}
	if !got.Open || got.StatusKey != "opened" {
		t.Fatalf("updated = %+v", got)
	}
}

func TestLinearClient(t *testing.T) {
	var lastInput map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "lin_api_x" {
			// As api.linear.app answers a refused key: 401 and the reason in errors.
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"errors":[{"message":"Authentication required, not authenticated","extensions":{"type":"authentication error","code":"AUTHENTICATION_ERROR","statusCode":401}}]}`)
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		issue := `{"id":"uuid-1","identifier":"ENG-7","url":"https://linear.app/x/issue/ENG-7","title":"T","description":"d","priority":2,"updatedAt":"2026-12-01T10:00:00Z","state":{"id":"s-rev","name":"In Review","type":"started","position":3},"labels":{"nodes":[{"name":"bug"}]}}`
		switch {
		case strings.Contains(req.Query, "teams("):
			_, _ = io.WriteString(w, `{"data":{"teams":{"nodes":[{"id":"team-1","states":{"nodes":[
				{"id":"s-done","name":"Done","type":"completed","position":5},
				{"id":"s-back","name":"Backlog","type":"backlog","position":0},
				{"id":"s-todo","name":"Todo","type":"unstarted","position":1},
				{"id":"s-prog","name":"In Progress","type":"started","position":2},
				{"id":"s-rev","name":"In Review","type":"started","position":3},
				{"id":"s-can","name":"Canceled","type":"canceled","position":6}]}}]}}}`)
		case strings.Contains(req.Query, "issues("):
			_, _ = io.WriteString(w, `{"data":{"issues":{"nodes":[`+issue+`],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}`)
		case strings.Contains(req.Query, "issueLabels("):
			_, _ = io.WriteString(w, `{"data":{"issueLabels":{"nodes":[{"id":"l-bug","name":"Bug","team":null}]}}}`)
		case strings.Contains(req.Query, "issueLabelCreate"):
			_, _ = io.WriteString(w, `{"data":{"issueLabelCreate":{"issueLabel":{"id":"l-new"}}}}`)
		case strings.Contains(req.Query, "issueUpdate"):
			lastInput, _ = req.Variables["input"].(map[string]any)
			_, _ = io.WriteString(w, `{"data":{"issueUpdate":{"success":true,"issue":`+issue+`}}}`)
		case strings.Contains(req.Query, "issue(id"):
			_, _ = io.WriteString(w, `{"data":null,"errors":[{"message":"Entity not found: Issue"}]}`)
		default:
			t.Errorf("unexpected query %s", req.Query)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Provider: Linear, Repo: "eng", BaseURL: srv.URL, Token: "lin_api_x"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	list, err := c.List(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Key != "ENG-7" || list[0].Status != model.IssueInReview || list[0].StatusKey != "review" || list[0].Priority != 2 {
		t.Fatalf("list = %+v", list)
	}
	for status, want := range map[model.IssueStatus]string{
		model.IssueTriage: "backlog", model.IssueTodo: "unstarted", model.IssueInProgress: "started",
		model.IssueInReview: "review", model.IssueDone: "completed", model.IssueCancelled: "canceled",
	} {
		if got, _ := c.StatusKey(ctx, status); got != want {
			t.Errorf("StatusKey(%s) = %q, want %q", status, got, want)
		}
	}
	done, labels := model.IssueDone, []string{"bug", "new"}
	if _, err := c.Update(ctx, "uuid-1", Fields{Status: &done, Labels: &labels}); err != nil {
		t.Fatal(err)
	}
	if lastInput["stateId"] != "s-done" {
		t.Fatalf("stateId = %v", lastInput["stateId"])
	}
	ids, _ := lastInput["labelIds"].([]any)
	if len(ids) != 2 || ids[0] != "l-bug" || ids[1] != "l-new" {
		t.Fatalf("labelIds = %v", lastInput["labelIds"])
	}
	if _, err := c.Get(ctx, "ENG-99"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing err = %v", err)
	}
	bad, _ := New(Config{Provider: Linear, Repo: "eng", BaseURL: srv.URL, Token: "wrong"})
	if err := bad.Check(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("check err = %v", err)
	}
}

// TestLinearErrorStatusAndLabels covers what live Linear does that the
// happy-path fake did not: a GraphQL error arrives with HTTP 400, and labels
// resolve by name ignoring case on every update, not only the first.
func TestLinearErrorStatusAndLabels(t *testing.T) {
	existing := map[string]string{"bug": "l-bug", "feature": "l-feat"}
	created := 0
	var lastInput map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		issue := `{"id":"uuid-1","identifier":"ENG-7","url":"u","title":"T","priority":0,"updatedAt":"2026-12-01T10:00:00.123Z","state":{"id":"s-todo","name":"Todo","type":"unstarted","position":1},"labels":{"nodes":[]}}`
		switch {
		case strings.Contains(req.Query, "teams("):
			_, _ = io.WriteString(w, `{"data":{"teams":{"nodes":[{"id":"team-1","states":{"nodes":[{"id":"s-todo","name":"Todo","type":"unstarted","position":1}]}}]}}}`)
		case strings.Contains(req.Query, "issueLabels("):
			var nodes []string
			filter, _ := req.Variables["filter"].(map[string]any)
			or, _ := filter["or"].([]any)
			for _, f := range or {
				name := f.(map[string]any)["name"].(map[string]any)["eqIgnoreCase"].(string)
				if id, ok := existing[strings.ToLower(name)]; ok {
					nodes = append(nodes, `{"id":"`+id+`","name":"`+strings.ToLower(name)+`","team":{"id":"team-1"}}`)
				}
			}
			_, _ = io.WriteString(w, `{"data":{"issueLabels":{"nodes":[`+strings.Join(nodes, ",")+`]}}}`)
		case strings.Contains(req.Query, "issueLabelCreate"):
			created++
			_, _ = io.WriteString(w, `{"data":{"issueLabelCreate":{"issueLabel":{"id":"l-new"}}}}`)
		case strings.Contains(req.Query, "issueUpdate"):
			lastInput, _ = req.Variables["input"].(map[string]any)
			if lastInput["title"] == "bad" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"errors":[{"message":"Argument Validation Error","extensions":{"code":"INVALID_INPUT","http":{"status":400}}}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"issueUpdate":{"success":true,"issue":`+issue+`}}}`)
		default:
			t.Errorf("unexpected query %s", req.Query)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Provider: Linear, Repo: "ENG", BaseURL: srv.URL, Token: "lin_api_x"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		labels []string
		want   []any
	}{
		{[]string{"bug"}, []any{"l-bug"}},
		{[]string{"Feature", "bug"}, []any{"l-feat", "l-bug"}},
	} {
		labels := tc.labels
		r, err := c.Update(ctx, "uuid-1", Fields{Labels: &labels})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := lastInput["labelIds"].([]any); len(got) != len(tc.want) || got[0] != tc.want[0] {
			t.Fatalf("labels %v: labelIds = %v, want %v", tc.labels, got, tc.want)
		}
		if r.UpdatedAt.IsZero() {
			t.Fatal("fractional updatedAt did not parse")
		}
	}
	if created != 0 {
		t.Fatalf("created %d labels that already exist", created)
	}
	title := "bad"
	_, err = c.Update(ctx, "uuid-1", Fields{Title: &title})
	if err == nil || !strings.Contains(err.Error(), "Argument Validation Error") {
		t.Fatalf("400 error = %v, want Linear's message", err)
	}
}
