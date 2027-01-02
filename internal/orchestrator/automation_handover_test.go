//go:build unix

package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// A scheduled task whose commit waits in the open request of a branch that
// several tasks share leaves no follow-up. One whose commit did not get there,
// or whose request nobody can see, still does.
func TestAutomationWorkInASharedRequest(t *testing.T) {
	const request = `[{"source_project_id":12,"web_url":"https://gitlab.example.test/acme/shop/-/merge_requests/8","target_branch":%q}]`
	toMain, toOther := fmt.Sprintf(request, "main"), fmt.Sprintf(request, "release")
	for _, tc := range []struct {
		name string
		// push is the branch the commit is pushed to, "" for a failed push.
		push string
		// requests is what GitLab lists, "" for a glab that is signed out.
		requests string
		// after runs once the commit is pushed.
		after func(t *testing.T, bare, wt string)
		filed string
	}{
		{name: "waits in the shared request", push: "jobs/daily", requests: toMain},
		{name: "a later commit on the shared branch", push: "jobs/daily", requests: toMain, after: func(t *testing.T, _, wt string) {
			commitFile(t, wt, "later.txt", "later\n", "later")
			gitRun(t, wt, "push", "-q", "origin", "HEAD:refs/heads/jobs/daily")
			gitRun(t, wt, "reset", "-q", "--hard", "HEAD~1")
		}},
		{name: "landed on a base that is behind here", push: "main", requests: "[]"},
		{name: "push failed", requests: toMain, filed: "has 1 commit that"},
		{name: "committed again after the push", push: "jobs/daily", requests: toMain, after: func(t *testing.T, _, wt string) {
			commitFile(t, wt, "more.txt", "more\n", "more")
		}, filed: "has 2 commits that"},
		{name: "no open request", push: "jobs/daily", requests: "[]", filed: "has 1 commit that"},
		{name: "a request into another branch", push: "jobs/daily", requests: toOther, filed: "has 1 commit that"},
		{name: "the shared branch is gone", push: "jobs/daily", requests: toMain, after: func(t *testing.T, bare, _ string) {
			gitRun(t, bare, "update-ref", "-d", "refs/heads/jobs/daily")
		}, filed: "has 1 commit that"},
		{name: "signed out", push: "jobs/daily", filed: "has 1 commit that"},
		{name: "uncommitted changes beside it", push: "jobs/daily", requests: toMain, after: func(t *testing.T, _, wt string) {
			if err := os.WriteFile(filepath.Join(wt, "left.txt"), []byte("left\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, filed: "Its worktree has uncommitted changes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newGitRepo(t)
			bare, bin := filepath.Join(t.TempDir(), "origin.git"), t.TempDir()
			gitRun(t, repo, "init", "-q", "--bare", "-b", "main", bare)
			gitRun(t, repo, "remote", "add", "origin", "https://gitlab.example.test/acme/shop.git")
			gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
			gitRun(t, repo, "push", "-q", "origin", "main")
			auth := 0
			if tc.requests == "" {
				auth = 1
			}
			script := fmt.Sprintf(`#!/bin/sh
case "$1 $3" in
auth*) exit %d ;;
*merge_requests*source_branch=jobs%%2Fdaily*) echo '%s' ;;
*merge_requests*) echo '[]' ;;
*) echo '{"id":12}' ;;
esac
`, auth, tc.requests)
			if err := os.WriteFile(filepath.Join(bin, "glab"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			root := filepath.Join(t.TempDir(), "worktrees")
			o, st, _ := newPhase3Test(t, func(c *config.Config) {
				c.Git.Worktrees = true
				c.Git.WorktreeRoot = root
			})
			ctx := context.Background()
			project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
			if err != nil {
				t.Fatal(err)
			}
			sched := createNamedSchedule(t, o, project.ID, "Daily job")
			created, err := o.CreateTask(ctx, CreateTaskInput{
				ProjectID: project.ID, Prompt: "do the daily job", AgentKind: "claude",
				ScheduleID: sched.ID, Autostart: boolp(false), Worktree: boolp(true),
			})
			if err != nil {
				t.Fatal(err)
			}
			view, err := o.StartTask(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			wt := view.Run.WorktreePath
			commitFile(t, wt, "job.txt", "done\n", "daily job")
			if tc.push != "" {
				gitRun(t, wt, "push", "-q", "origin", "HEAD:refs/heads/"+tc.push)
			}
			if tc.after != nil {
				tc.after(t, bare, wt)
			}
			waitTaskStatus(t, st, created.ID, model.TaskReview)

			o.closeAutomationTasks(ctx, time.Now().Add(time.Minute))

			if got := taskStatus(t, st, created.ID); got != model.TaskDone {
				t.Fatalf("status = %s, want done", got)
			}
			issues := triageIssues(t, st, project.ID)
			if tc.filed == "" {
				if len(issues) != 0 {
					t.Fatalf("filed %q", issues[0].Description)
				}
				return
			}
			if len(issues) != 1 || !strings.Contains(issues[0].Description, tc.filed) {
				t.Fatalf("issues = %+v, want one with %q", issues, tc.filed)
			}
		})
	}
}
