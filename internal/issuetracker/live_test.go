package issuetracker

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestLiveRoundTrip runs one issue through a real tracker: create, read,
// find it in a listing, edit, close, reopen and, on Linear, move it to the
// team's review state. It is skipped unless the provider's variables are
// set, and it files a real issue, so point it at a scratch repository:
//
//	ISSUETRACKER_LIVE_GITHUB_REPO=owner/scratch  ISSUETRACKER_LIVE_GITHUB_TOKEN=…
//	ISSUETRACKER_LIVE_GITLAB_REPO=group/scratch  ISSUETRACKER_LIVE_GITLAB_TOKEN=…  [ISSUETRACKER_LIVE_GITLAB_BASE_URL=https://gitlab.example.com]
//	ISSUETRACKER_LIVE_LINEAR_REPO=ENG            ISSUETRACKER_LIVE_LINEAR_TOKEN=lin_api_…
//
// For Jira also set ISSUETRACKER_LIVE_JIRA_BASE_URL to the site root,
// _REPO to the project key and _TOKEN to email:API_TOKEN. The project
// must allow Task creation and direct close and reopen transitions.
//
// The issue is left closed (cancelled) at the end.
func TestLiveRoundTrip(t *testing.T) {
	for _, p := range Providers {
		t.Run(p, func(t *testing.T) {
			env := func(k string) string { return os.Getenv("ISSUETRACKER_LIVE_" + strings.ToUpper(p) + "_" + k) }
			repo, token := env("REPO"), env("TOKEN")
			if repo == "" || token == "" {
				t.Skipf("set ISSUETRACKER_LIVE_%s_REPO and _TOKEN", strings.ToUpper(p))
			}
			c, err := New(Config{Provider: p, Repo: repo, BaseURL: env("BASE_URL"), Token: token})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := c.Check(ctx); err != nil {
				t.Fatalf("check: %v", err)
			}
			start := time.Now().Add(-time.Minute)
			title := fmt.Sprintf("Delta Agent live sync check %s", time.Now().UTC().Format(time.RFC3339))
			body, labels := "Created by TestLiveRoundTrip.", []string{"platform-sync-check"}
			fields := Fields{Title: &title, Body: &body, Labels: &labels}
			if c.HasPriority() {
				prio := 3
				fields.Priority = &prio
			}
			r, err := c.Create(ctx, fields)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			t.Logf("created %s %s", r.Key, r.URL)
			defer func() {
				cancelled := model.IssueCancelled
				if _, err := c.Update(ctx, r.ID, Fields{Status: &cancelled}); err != nil {
					t.Errorf("cleanup close: %v", err)
				}
			}()
			if !r.Open || r.Title != title || r.Body != body || !slices.Contains(r.Labels, labels[0]) {
				t.Fatalf("created = %+v", r)
			}
			if c.HasPriority() && r.Priority != 3 {
				t.Errorf("priority = %d", r.Priority)
			}
			got, err := c.Get(ctx, r.Key)
			if err != nil || got.ID != r.ID {
				t.Fatalf("get %s = %+v, %v", r.Key, got, err)
			}
			list, err := c.List(ctx, start)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if !slices.ContainsFunc(list, func(x RemoteIssue) bool { return x.ID == r.ID }) {
				t.Errorf("list since %s misses %s", start.Format(time.RFC3339), r.Key)
			}
			edited, newLabels := title+" (edited)", []string{"platform-sync-check", "platform-sync-check-2"}
			u, err := c.Update(ctx, r.ID, Fields{Title: &edited, Labels: &newLabels})
			if err != nil {
				t.Fatalf("edit: %v", err)
			}
			if u.Title != edited || len(u.Labels) != 2 || !u.UpdatedAt.After(r.UpdatedAt.Add(-time.Second)) {
				t.Errorf("edited = %+v", u)
			}
			steps := []model.IssueStatus{model.IssueDone, model.IssueTodo}
			if p == Linear {
				steps = append(steps, model.IssueInReview, model.IssueInProgress)
			}
			for _, s := range steps {
				s := s
				u, err := c.Update(ctx, r.ID, Fields{Status: &s})
				if err != nil {
					t.Fatalf("status %s: %v", s, err)
				}
				want, _ := c.StatusKey(ctx, s)
				if u.StatusKey != want || u.Open == s.Closed() {
					t.Errorf("status %s: key %q open %v, want key %q", s, u.StatusKey, u.Open, want)
				}
				if p == Linear && u.Status != s && !(s == model.IssueInReview && want != "review") {
					t.Errorf("status %s came back as %s", s, u.Status)
				}
			}
			if p == Linear {
				if k, _ := c.StatusKey(ctx, model.IssueInReview); k != "review" {
					t.Logf("note: team %s has no started state named for review; in_review maps to %q", repo, k)
				}
			}
		})
	}
}
