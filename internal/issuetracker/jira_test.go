package issuetracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

type jiraTransport func(*http.Request) (*http.Response, error)

func (fn jiraTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func jiraFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/jira/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func jiraItem(t *testing.T, name, field string, n int) string {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jiraFixture(t, name)), &raw); err != nil {
		t.Fatal(err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw[field], &items); err != nil {
		t.Fatal(err)
	}
	return string(items[n])
}

func jiraTestClient(t *testing.T, reply func(string, *http.Request) (int, string)) Client {
	t.Helper()
	transport := jiraTransport(func(r *http.Request) (*http.Response, error) {
		email, token, ok := r.BasicAuth()
		if !ok || email != "sync@example.test" || token != "test-token" || r.URL.Scheme != "https" || r.URL.Host != "demo.atlassian.net" || !strings.HasPrefix(r.URL.Path, "/rest/api/3/") || strings.Contains(r.URL.String(), token) {
			t.Fatal("unexpected Jira credentials or destination")
		}
		status, data := reply(r.Method+" "+strings.TrimPrefix(r.URL.Path, "/rest/api/3"), r)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}, nil
	})
	c, err := New(Config{Provider: Jira, Repo: "ed", BaseURL: "https://Demo.atlassian.net/", Token: "sync@example.test:test-token", HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestJiraSearch(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 3, 14, 11, 31, 0, 250000000, time.UTC)
	var openOnly bool
	var pages int
	c := jiraTestClient(t, func(op string, r *http.Request) (int, string) {
		switch op {
		case "GET /myself":
			return 200, `{"accountId":"demo"}`
		case "GET /project/ED":
			return 200, `{"key":"ED"}`
		case "POST /search/jql":
			var query struct {
				JQL, NextPageToken string
				Fields             []string
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(query.JQL, `project = "ED" AND `) || strings.Contains(query.JQL, "statusCategory != Done") != openOnly || strings.Contains(query.JQL, "updated >=") == openOnly || strings.Join(query.Fields, ",") != jiraFields {
				t.Fatalf("search: %+v", query)
			}
			pages++
			if pages%2 == 1 && query.NextPageToken == "" {
				return 200, jiraFixture(t, "search1")
			}
			if pages%2 == 0 && query.NextPageToken == "cursor/2=" {
				return 200, jiraFixture(t, "search2")
			}
		}
		t.Fatalf("unexpected %s, page %d", op, pages)
		return 500, ""
	})
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	openOnly = true
	got, err := c.List(ctx, time.Time{})
	if err != nil || len(got) != 1 || got[0].ID != "10000" || got[0].Key != "ED-24" || got[0].URL != "https://demo.atlassian.net/browse/ED-24" || got[0].Body != "Review @Team\nline two\nCheck logs" || !got[0].UpdatedAt.Equal(since) || !got[0].Open {
		t.Fatalf("open: %+v %v", got, err)
	}
	openOnly = false
	got, err = c.List(ctx, since)
	if err != nil || len(got) != 2 || got[1].Status != model.IssueDone || got[1].StatusKey != "closed" || got[1].Open || got[1].Body != "" {
		t.Fatalf("incremental: %+v %v", got, err)
	}
	got, err = c.List(ctx, since.Add(time.Millisecond))
	if err != nil || len(got) != 1 || got[0].ID != "10003" || pages != 6 {
		t.Fatalf("precision: %+v %v", got, err)
	}
}

func TestJiraWrites(t *testing.T) {
	ctx := context.Background()
	title, body, labels := "Demo sync", "first\n\nnext", []string{"bug"}
	open := jiraItem(t, "search1", "issues", 0)
	closed := strings.Replace(open, "indeterminate", "done", 1)
	current := open
	writes := 0
	c := jiraTestClient(t, func(op string, r *http.Request) (int, string) {
		switch op {
		case "GET /issue/10000", "GET /issue/ED-24":
			return 200, current
		case "GET /issue/10000/transitions":
			return 200, jiraFixture(t, "transitions")
		case "POST /issue", "PUT /issue/10000", "POST /issue/10000/transitions":
			var request struct {
				Fields     map[string]json.RawMessage
				Transition struct{ ID string }
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			f := request.Fields
			writes++
			switch op {
			case "POST /issue":
				var doc jiraNode
				if string(f["project"]) != `{"key":"ED"}` || string(f["issuetype"]) != `{"name":"Task"}` || string(f["summary"]) != `"Demo sync"` || json.Unmarshal(f["description"], &doc) != nil || doc.Type != "doc" || doc.Version != 1 || doc.plain() != body {
					t.Fatal("incorrect create payload")
				}
				return 201, jiraFixture(t, "created")
			case "PUT /issue/10000":
				if len(f) != 2 || string(f["labels"]) != "[]" || string(f["description"]) != "null" {
					t.Fatal("expected only description and labels cleared")
				}
			default:
				if current == open && request.Transition.ID == "2" {
					current = closed
				} else if current == closed && request.Transition.ID == "1" {
					current = open
				} else {
					t.Fatal("wrong transition")
				}
			}
			return 204, ""
		}
		t.Fatalf("unexpected %s", op)
		return 500, ""
	})
	r, err := c.Create(ctx, Fields{Title: &title, Body: &body, Labels: &labels})
	if err != nil || r.ID != "10000" || r.Key != "ED-24" || r.Body != body {
		t.Fatalf("create: %+v %v", r, err)
	}
	if got, err := c.Get(ctx, "ed-24"); err != nil || got.ID != r.ID {
		t.Fatalf("get: %+v %v", got, err)
	}
	empty := ""
	done, todo := model.IssueDone, model.IssueTodo
	if got, err := c.Update(ctx, r.ID, Fields{Status: &done, Body: &empty, Labels: &[]string{}}); err != nil || got.Open {
		t.Fatalf("close: %+v %v", got, err)
	}
	if got, err := c.Update(ctx, r.ID, Fields{Status: &todo}); err != nil || !got.Open || writes != 4 {
		t.Fatalf("reopen: %+v %v", got, err)
	}
}

func TestJiraComments(t *testing.T) {
	ctx := context.Background()
	c := jiraTestClient(t, func(op string, r *http.Request) (int, string) {
		switch op {
		case "GET /issue/10000":
			return 200, jiraItem(t, "search1", "issues", 0)
		case "POST /search/jql":
			return 200, `{"isLast":true,"issues":[` + jiraItem(t, "search1", "issues", 0) + `]}`
		case "GET /issue/10000/comment":
			if r.URL.Query().Get("orderBy") != "created" {
				t.Fatal("wrong order")
			}
			switch r.URL.Query().Get("startAt") {
			case "0":
				return 200, jiraFixture(t, "comments1")
			case "2":
				return 200, jiraFixture(t, "comments2")
			}
		case "POST /issue/10000/comment":
			var payload struct{ Body jiraNode }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Body.plain() != "Edited note" || payload.Body.Version != 1 {
				t.Fatal("invalid comment")
			}
			return 201, jiraItem(t, "comments1", "comments", 1)
		}
		t.Fatalf("unexpected %s", op)
		return 500, ""
	})
	all, err := c.IssueComments(ctx, "10000")
	if err != nil || len(all) != 2 || all[0].Author != "Demo reviewer" || all[0].ID != "10001" || all[1].ID != "10002" {
		t.Fatalf("history: %+v %v", all, err)
	}
	changes, err := c.Comments(ctx, all[0].UpdatedAt)
	if err != nil || len(changes) != 1 || changes[0].Body != "Edited note" || changes[0].IssueID != "10000" {
		t.Fatalf("edits: %+v %v", changes, err)
	}
	sent, err := c.AddComment(ctx, "10000", "Edited note")
	if err != nil || sent.ID != "10001" || !strings.HasSuffix(sent.URL, "ED-24?focusedCommentId=10001") {
		t.Fatalf("post: %+v %v", sent, err)
	}
}

func TestJiraIsolationAndErrors(t *testing.T) {
	ctx := context.Background()
	for _, site := range []string{"", "http://demo.atlassian.net", "https://demo.atlassian.net/browse/ED", "https://demo.atlassian.net.evil.example", "https://user:test-token@demo.atlassian.net", "https://demo.atlassian.net?token=test-token"} {
		if _, _, _, err := Validate(Jira, "ED", site); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "test-token") {
			t.Fatal("unsafe Jira site validation")
		}
	}
	if _, err := New(Config{Provider: Jira, Repo: "ED", BaseURL: "https://demo.atlassian.net", Token: "test-token"}); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "test-token") {
		t.Fatal("unsafe credential validation")
	}
	c := jiraTestClient(t, func(op string, r *http.Request) (int, string) {
		if op != "GET /issue/10000" {
			t.Fatalf("unexpected call %s", op)
		}
		return 200, strings.ReplaceAll(jiraItem(t, "search1", "issues", 0), "ED", "OTHER")
	})
	if _, err := c.Get(ctx, "OTHER-7"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, "10000"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := c.AddComment(ctx, "10000", "private"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := c.Update(ctx, "10000", Fields{Title: new("private")}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, status := range []int{400, 401, 403, 404, 429, 500} {
		c := jiraTestClient(t, func(_ string, r *http.Request) (int, string) {
			return status, fmt.Sprintf(`{"message":"test-token %s"}`, r.Header.Get("Authorization"))
		})
		err := c.Check(ctx)
		if err == nil || strings.Contains(err.Error(), "test-token") || errors.Is(err, ErrUnauthorized) != (status == 401 || status == 403) || errors.Is(err, ErrNotFound) != (status == 404) {
			t.Fatalf("bad or unsafe error for %d", status)
		}
	}
	c = jiraTestClient(t, func(_ string, _ *http.Request) (int, string) { return 200, jiraFixture(t, "search1") })
	if got, err := c.List(ctx, time.Time{}); err == nil || got != nil {
		t.Fatal("returned partial result for repeated token")
	}
}

func TestJiraIncompleteListings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		status int
		data   string
	}{
		{"rate limit", 429, `{"errorMessages":["test-token"]}`},
		{"invalid JSON", 200, "test-token"},
		{"missing cursor", 200, `{"isLast":false,"issues":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := jiraTestClient(t, func(_ string, _ *http.Request) (int, string) {
				calls++
				if calls == 1 {
					return 200, jiraFixture(t, "search1")
				}
				return tc.status, tc.data
			})
			if got, err := c.List(ctx, time.Time{}); got != nil || err == nil || strings.Contains(err.Error(), "test-token") || calls != 2 {
				t.Fatal("expected a safe error with no partial search results")
			}
		})
	}
	c := jiraTestClient(t, func(op string, r *http.Request) (int, string) {
		if op == "GET /issue/10000" {
			return 200, jiraItem(t, "search1", "issues", 0)
		}
		if r.URL.Query().Get("startAt") == "0" {
			return 200, jiraFixture(t, "comments1")
		}
		return 200, `{"comments":[],"startAt":2,"total":3}`
	})
	if got, err := c.IssueComments(ctx, "10000"); got != nil || !errors.Is(err, errJiraData) {
		t.Fatal("expected a missing comment page to fail without advancing the cursor")
	}
}

func TestJiraRejectsRedirect(t *testing.T) {
	calls := 0
	transport := jiraTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls > 1 {
			t.Fatal("Jira followed a redirect")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://other.atlassian.net/"}}, Body: http.NoBody}, nil
	})
	c, err := New(Config{Provider: Jira, Repo: "ED", BaseURL: "https://demo.atlassian.net", Token: "sync@example.test:test-token", HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(context.Background()); err == nil || calls != 1 {
		t.Fatal("expected Jira redirect to fail")
	}
}
