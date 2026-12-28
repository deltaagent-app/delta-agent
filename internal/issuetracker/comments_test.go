package issuetracker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGitHubComments(t *testing.T) {
	var posted map[string]any
	// A host other than api.github.com is an Enterprise server: /api/v3.
	srv := httptest.NewServer(http.StripPrefix("/api/v3", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues/comments":
			if r.URL.Query().Get("since") != "2026-12-01T10:00:00Z" || r.URL.Query().Get("sort") != "updated" {
				t.Errorf("repo comments query = %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `[{"id":501,"html_url":"https://github.com/acme/app/issues/3#issuecomment-501",
				"issue_url":"https://api.github.com/repos/acme/app/issues/3","body":"hi","user":{"login":"alice"},
				"created_at":"2026-12-01T10:05:00Z","updated_at":"2026-12-01T10:06:00Z"}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues/3/comments":
			_, _ = io.WriteString(w, `[{"id":500,"body":"old","user":{"login":"bob"},"created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-01T00:00:00Z"}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/3/comments":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = io.WriteString(w, `{"id":502,"html_url":"https://github.com/acme/app/issues/3#issuecomment-502","body":"fixed","created_at":"2026-12-01T11:00:00Z","updated_at":"2026-12-01T11:00:00Z"}`)
		default:
			t.Logf("unhandled %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer srv.Close()
	c, err := New(Config{Provider: GitHub, Repo: "acme/app", BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	list, err := c.Comments(ctx, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	if err != nil || len(list) != 1 {
		t.Fatalf("Comments = %+v, %v", list, err)
	}
	if rc := list[0]; rc.ID != "501" || rc.IssueID != "3" || rc.Author != "alice" || rc.Body != "hi" ||
		!rc.UpdatedAt.Equal(time.Date(2026, 12, 1, 10, 6, 0, 0, time.UTC)) {
		t.Fatalf("comment = %+v", rc)
	}
	hist, err := c.IssueComments(ctx, "3")
	if err != nil || len(hist) != 1 || hist[0].IssueID != "3" || hist[0].Author != "bob" {
		t.Fatalf("IssueComments = %+v, %v", hist, err)
	}
	rc, err := c.AddComment(ctx, "3", "fixed")
	if err != nil || rc.ID != "502" || rc.IssueID != "3" || posted["body"] != "fixed" {
		t.Fatalf("AddComment = %+v, %v (posted %v)", rc, err, posted)
	}
}

func TestGitLabComments(t *testing.T) {
	var posted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		switch {
		case r.Method == http.MethodGet && path == "/api/v4/projects/grp%2Fapp/issues":
			if r.URL.Query().Get("updated_after") == "" {
				t.Errorf("issue listing without updated_after: %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `[{"iid":4,"web_url":"https://gitlab.com/grp/app/-/issues/4","title":"T","state":"opened","updated_at":"2026-12-01T10:10:00Z"}]`)
		case r.Method == http.MethodGet && path == "/api/v4/projects/grp%2Fapp/issues/4/notes":
			if r.URL.Query().Get("order_by") == "updated_at" {
				// Newest update first: a system note, a user note, then one
				// older than since that ends the listing.
				_, _ = io.WriteString(w, `[
					{"id":9,"body":"changed the label","system":true,"updated_at":"2026-12-01T10:09:00Z"},
					{"id":8,"body":"new","author":{"username":"carol"},"created_at":"2026-12-01T10:08:00Z","updated_at":"2026-12-01T10:08:00Z"},
					{"id":7,"body":"old","updated_at":"2026-11-30T00:00:00Z"}]`)
				return
			}
			_, _ = io.WriteString(w, `[{"id":7,"body":"old","author":{"username":"dan"},"updated_at":"2026-11-30T00:00:00Z"}]`)
		case r.Method == http.MethodGet && path == "/api/v4/projects/grp%2Fapp/issues/4":
			_, _ = io.WriteString(w, `{"iid":4,"web_url":"https://gitlab.com/grp/app/-/issues/4","state":"opened"}`)
		case r.Method == http.MethodPost && path == "/api/v4/projects/grp%2Fapp/issues/4/notes":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = io.WriteString(w, `{"id":10,"body":"fixed"}`)
		default:
			t.Logf("unhandled %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Provider: GitLab, Repo: "grp/app", BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.Comments(ctx, time.Time{}); err == nil {
		t.Fatal("GitLab Comments without a start time should fail")
	}
	list, err := c.Comments(ctx, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	if err != nil || len(list) != 1 {
		t.Fatalf("Comments = %+v, %v", list, err)
	}
	if rc := list[0]; rc.ID != "8" || rc.IssueID != "4" || rc.Author != "carol" ||
		rc.URL != "https://gitlab.com/grp/app/-/issues/4#note_8" {
		t.Fatalf("comment = %+v", rc)
	}
	hist, err := c.IssueComments(ctx, "4")
	if err != nil || len(hist) != 1 || hist[0].Author != "dan" {
		t.Fatalf("IssueComments = %+v, %v", hist, err)
	}
	rc, err := c.AddComment(ctx, "4", "fixed")
	if err != nil || rc.ID != "10" || posted["body"] != "fixed" {
		t.Fatalf("AddComment = %+v, %v", rc, err)
	}
}

func TestLinearComments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch {
		case strings.Contains(req.Query, "teams("):
			_, _ = io.WriteString(w, `{"data":{"teams":{"nodes":[{"id":"team1","states":{"nodes":[]}}]}}}`)
		case strings.Contains(req.Query, "comments(filter"):
			f, _ := req.Variables["filter"].(map[string]any)
			if _, ok := f["updatedAt"]; !ok {
				t.Errorf("comments filter = %v", f)
			}
			_, _ = io.WriteString(w, `{"data":{"comments":{"nodes":[{"id":"c1","body":"hi","url":"https://linear.app/c1",
				"createdAt":"2026-12-01T10:00:00Z","updatedAt":"2026-12-01T10:00:00Z",
				"user":{"name":"eve","displayName":"Eve"},"issue":{"id":"uuid-1"}}],"pageInfo":{"hasNextPage":false}}}}`)
		case strings.Contains(req.Query, "issue(id"):
			_, _ = io.WriteString(w, `{"data":{"issue":{"comments":{"nodes":[{"id":"c0","body":"old","user":{"name":"frank"}}],"pageInfo":{"hasNextPage":false}}}}}`)
		case strings.Contains(req.Query, "commentCreate"):
			in, _ := req.Variables["input"].(map[string]any)
			if in["issueId"] != "uuid-1" || in["body"] != "fixed" {
				t.Errorf("commentCreate input = %v", in)
			}
			_, _ = io.WriteString(w, `{"data":{"commentCreate":{"success":true,"comment":{"id":"c2","body":"fixed","issue":{"id":"uuid-1"}}}}}`)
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
	list, err := c.Comments(ctx, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil || len(list) != 1 || list[0].IssueID != "uuid-1" || list[0].Author != "Eve" {
		t.Fatalf("Comments = %+v, %v", list, err)
	}
	hist, err := c.IssueComments(ctx, "uuid-1")
	if err != nil || len(hist) != 1 || hist[0].IssueID != "uuid-1" || hist[0].Author != "frank" {
		t.Fatalf("IssueComments = %+v, %v", hist, err)
	}
	rc, err := c.AddComment(ctx, "uuid-1", "fixed")
	if err != nil || rc.ID != "c2" {
		t.Fatalf("AddComment = %+v, %v", rc, err)
	}
}
