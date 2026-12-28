//go:build unix

package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

func gitToolCall(name string, args map[string]any) toolCall {
	return toolCall{callToolName, map[string]any{"name": name, "arguments": args}}
}

func TestAgentGitRequestsDiscoverAndReportFailures(t *testing.T) {
	for _, tc := range []struct {
		name, reply, code string
	}{
		{"open", `printf '[{"iid":42},{"iid":43}]'`, ""},
		{"empty", `printf '[]'`, ""},
		{"unreachable", `echo 'could not resolve host with private diagnostic' >&2; exit 1`, "host_unavailable"},
		{"lost host access", `echo 'HTTP 403 with private diagnostic' >&2; exit 1`, "access_denied"},
		{"rate limit", `echo 'HTTP 429 with private diagnostic' >&2; exit 1`, "rate_limited"},
		{"no Git connection", "", "no_connection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPushWorld(t)
			if tc.reply == "" {
				gitRun(t, w.repo, "remote", "remove", "origin")
			} else {
				script := "#!/bin/sh\ncase \"$3\" in *projects/acme%2Fshop/merge_requests?state=opened*) ;; *) exit 2 ;; esac\n" +
					"echo list >> \"" + filepath.Join(w.glab, "calls") + "\"\n" + tc.reply
				if err := os.WriteFile(filepath.Join(w.glab, "glab"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			w.host.CI, w.host.Review = model.CIFailure, model.ReviewRequired
			w.host.Conflicts, w.host.Blocked = true, true
			call := gitToolCall("list_merge_requests", map[string]any{"project_id": w.project.ID})
			answers := actingTurn(t, w.o, w.owner, w.thread, toolCall{loadToolsName, map[string]any{"area": "git"}}, call, call)
			if answers[0].failed || !strings.Contains(answers[0].text, "get_checkout_status") {
				t.Fatalf("load tools: %s", answers[0].text)
			}
			for _, answer := range answers[1:] {
				var out gitRequestsAnswer
				if answer.failed || json.Unmarshal(answer.Data, &out) != nil || strings.Contains(answer.text, "private diagnostic") {
					t.Fatalf("list requests: %s", answer.text)
				}
				if tc.code != "" {
					if out.Requests != nil || out.Problem == nil || out.Problem.Code != tc.code {
						t.Fatalf("wanted %s, got %s", tc.code, answer.text)
					}
					continue
				}
				if out.Problem != nil || out.Requests == nil {
					t.Fatalf("expected request list: %s", answer.text)
				}
				if tc.name == "empty" {
					if len(out.Requests.Items) != 0 {
						t.Fatalf("expected empty list: %s", answer.text)
					}
					continue
				}
				if len(out.Requests.Items) != 2 {
					t.Fatalf("expected two requests: %s", answer.text)
				}
				pr := out.Requests.Items[0]
				if pr.URL != pushedURL || pr.State != "open" || pr.CI != model.CIFailure || pr.Review != model.ReviewRequired ||
					!pr.Conflicts || !pr.Blocked || len(pr.Tasks) != 1 || pr.Tasks[0] != w.task {
					t.Fatalf("wrong request status or task: %s", answer.text)
				}
			}
			if tc.reply != "" && strings.Count(w.calls(), "list\n") != 1 {
				t.Fatalf("repeated read reached the host: %q", w.calls())
			}
			if w.run().PRURL != "" || w.hosted(w.branch) != "" {
				t.Fatal("request listing recorded a request or pushed a task branch")
			}
		})
	}
}

func TestAgentGitReadsRefuseLostProjectAccess(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	repo := newGitRepo(t)
	if _, err := o.UpdateProject(ctx, w.atlas.ID, ProjectInput{Path: &repo}); err != nil {
		t.Fatal(err)
	}
	grants := []model.ProjectGrant{{ProjectID: w.atlas.ID, Role: userauth.RoleOperator}, {ProjectID: w.pulse.ID, Role: userauth.RoleViewer}}
	owner := limitedPerson(t, o, userauth.RoleOperator, grants...)
	thread := agentThread(t, o, owner, model.AutonomyAsk, w.atlas.ID)
	grants[0].Role = userauth.RoleViewer
	if _, err := o.UpdateUser(ctx, owner, UpdateUserInput{Projects: &grants}); err != nil {
		t.Fatal(err)
	}
	call := gitToolCall("list_merge_requests", map[string]any{"project_id": w.atlas.ID})
	if a := actingTurn(t, o, owner, thread, call)[0]; a.failed || !strings.Contains(a.text, "no_connection") {
		t.Fatalf("viewer should be able to read: %s", a.text)
	}
	grants = grants[1:]
	if _, err := o.UpdateUser(ctx, owner, UpdateUserInput{Projects: &grants}); err != nil {
		t.Fatal(err)
	}
	if a := actingTurn(t, o, owner, thread, call)[0]; !a.failed || strings.Contains(a.text, "no_connection") {
		t.Fatalf("project access was revoked: %s", a.text)
	}
	createProjectTask(t, o.st, "tsk_other_project", w.pulse.ID, repo, false)
	if _, err := o.projectRequestsAs(ctx, AgentCaller("tsk_other_project"), gitRepoInputValues{ProjectID: w.atlas.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a run token reached another project: %v", err)
	}
}

func TestAgentGitBranchesCheckoutAndTaskDiff(t *testing.T) {
	w := newPushWorld(t)
	w.o.wt = worktree.New(filepath.Dir(w.dir))
	gitRun(t, w.repo, "remote", "set-url", "origin", w.bare)
	gitRun(t, w.repo, "push", "-u", "origin", w.branch)
	gitRun(t, w.repo, "update-ref", "refs/remotes/origin/main", w.base)
	gitRun(t, w.repo, "branch", "--set-upstream-to=origin/main", "main")
	// The host advances to a tip we have locally, but the cached main
	// tracking ref still points at the old tip.
	gitRun(t, w.bare, "update-ref", "refs/heads/main", w.commit)
	writeTestFile(t, filepath.Join(w.repo, "untracked.txt"), "a local change\n")
	writeTestFile(t, filepath.Join(w.dir, "local.txt"), "content only ask_code should get\nsecond line\n")
	cleanTree := filepath.Join(w.o.wt.Root, "already-merged")
	gitRun(t, w.repo, "worktree", "add", "-q", "-b", "already-merged", cleanTree, "main")

	gitArgs := map[string]any{"project_id": w.project.ID}
	as := actingTurn(t, w.o, w.owner, w.thread,
		gitToolCall("list_branches", gitArgs), gitToolCall("get_checkout_status", gitArgs),
		gitToolCall("get_task_diff", map[string]any{"task_id": w.task}))
	for _, a := range as {
		if a.failed {
			t.Fatalf("git tool failed: %s", a.text)
		}
	}
	var branches gitToolPage[gitListedBranch]
	if err := json.Unmarshal(as[0].Data, &branches); err != nil {
		t.Fatal(err)
	}
	var found, cleanable bool
	for _, b := range branches.Items {
		if b.Name == "already-merged" {
			cleanable = b.Cleanable && b.Merged && b.Checkout != nil && b.Checkout.Path == cleanTree
		}
		if b.Name == w.branch {
			found = true
			if b.Merged || b.Ahead != 1 || b.PushState != "pushed" || len(b.Tasks) != 1 || b.Tasks[0] != w.task || b.Cleanable {
				t.Fatalf("wrong branch summary: %s", as[0].text)
			}
		}
	}
	if !found || !cleanable {
		t.Fatalf("missing task branch or cleanup candidate: %s", as[0].text)
	}
	if _, err := os.Stat(cleanTree); err != nil {
		t.Fatalf("cleanup preview modified the worktree: %v", err)
	}
	var checkout struct {
		Clean bool                     `json:"clean"`
		Live  *worktree.UpstreamStatus `json:"live_upstream"`
	}
	if err := json.Unmarshal(as[1].Data, &checkout); err != nil || checkout.Clean || checkout.Live == nil ||
		checkout.Live.State != "behind" || checkout.Live.Behind == nil || *checkout.Live.Behind != 1 {
		t.Fatalf("expected dirty checkout behind the host: %s", as[1].text)
	}
	if got := strings.TrimSpace(gitOutput(t, w.repo, "rev-parse", "origin/main")); got != w.base {
		t.Fatalf("changed remote-tracking ref: %s", got)
	}
	if !strings.Contains(as[2].text, `"path":"local.txt","status":"untracked","additions":2`) ||
		strings.Contains(as[2].text, "content only") || strings.Contains(as[2].text, `"patch"`) {
		t.Fatalf("expected counts and paths only: %s", as[2].text)
	}

	commitFile(t, w.repo, "local-main.txt", "local commit\n", "Local main advance")
	gitRun(t, w.repo, "checkout", "-q", "-b", "other-checkout")
	a := actingTurn(t, w.o, w.owner, w.thread, gitToolCall("get_checkout_status", gitArgs))[0]
	var other struct {
		Branch      string                   `json:"branch"`
		DefaultLive *worktree.UpstreamStatus `json:"default_live_upstream"`
	}
	if a.failed || json.Unmarshal(a.Data, &other) != nil || other.Branch != "other-checkout" ||
		other.DefaultLive == nil || other.DefaultLive.State != "diverged" {
		t.Fatalf("expected the default branch's diverged upstream from another checkout: %s", a.text)
	}
}
