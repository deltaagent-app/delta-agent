//go:build unix

package orchestrator

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

func taskEventCount(t *testing.T, o *Orchestrator, taskID, typ string) int {
	t.Helper()
	evs, err := o.st.TaskEvents(context.Background(), taskID, typ)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

func warningCodes(t *testing.T, o *Orchestrator, taskID string) string {
	t.Helper()
	task, err := o.st.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	_, msgs := o.taskWarnings(context.Background(), *task)
	var codes []string
	for _, m := range msgs {
		codes = append(codes, strings.TrimPrefix(m.Code, "server.task.warning."))
	}
	return strings.Join(codes, " ")
}

func gitConfig(t *testing.T, repo string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", repo, "config"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git config %v: %v %s", args, err, out)
	}
}

// A task says that git on the host replaced a file its container had mounted
// read-only, and that the configuration got a program, each once. The first
// ends with the run, the second when the configuration is clean again.
func TestWatchGit(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
	ctx := context.Background()
	o.openGuard(ctx)
	r := addMemoryRun(t, o, "")
	r.dir = repo
	runs := []sweepRun{r}
	if _, err := o.containerMounts(ctx, repo, gitguard.TaskSpec{}); err != nil {
		t.Fatal(err)
	}
	o.noteGitMounts(ctx, o.localHost(), model.Run{ID: r.runID}, repo)
	o.watchGit(ctx, runs)
	if got := warningCodes(t, o, r.taskID); got != "" || len(runStatusRows(t, o, r.runID)) != 0 {
		t.Fatalf("warnings at the start = %q, want none", got)
	}

	gitConfig(t, repo, "user.name", "Someone")
	o.watchGit(ctx, runs)
	if got := warningCodes(t, o, r.taskID); got != "gitWritable" {
		t.Fatalf("warnings after git config = %q", got)
	}
	marker := plantGitCommand(t, filepath.Join(repo, ".git"))
	o.watchGit(ctx, runs)
	o.gitWatches = nil // the server restarts
	o.watchGit(ctx, runs)
	if got := warningCodes(t, o, r.taskID); got != "gitWritable gitProgram" {
		t.Fatalf("warnings after a program was set = %q", got)
	}
	noneRan(t, marker)
	lines := runStatusRows(t, o, r.runID)
	if len(lines) != 2 || !strings.Contains(lines[0].Content, filepath.Join(repo, ".git", "config")) ||
		!strings.Contains(lines[1].Content, "core.fsmonitor, diff.external") {
		t.Errorf("status lines = %+v", lines)
	}
	if a, b := taskEventCount(t, o, r.taskID, eventGitWritable), taskEventCount(t, o, r.taskID, eventGitProgram); a != 1 || b != 1 {
		t.Errorf("events = %d and %d, want one of each", a, b)
	}

	// A run that the snapshot leaves out is not over.
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "gitWritable gitProgram" {
		t.Errorf("warnings of a run whose runtime is away = %q", got)
	}
	o.mu.Lock()
	delete(o.active, r.taskID)
	o.mu.Unlock()
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "gitProgram" {
		t.Errorf("warnings after the run = %q", got)
	}
	watches := o.gitWatches
	isolated := o.conf().Container.Enabled
	o.conf().Container.Enabled = false
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "" {
		t.Errorf("warnings without isolation = %q", got)
	}
	o.conf().Container.Enabled = isolated
	o.gitWatches = watches
	gitConfig(t, repo, "--unset", "core.fsmonitor")
	gitConfig(t, repo, "--unset", "diff.external")
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "" || len(o.gitWatches) != 0 {
		t.Errorf("warnings of a clean configuration = %q, %d watches", got, len(o.gitWatches))
	}
}

// What the agent wrote just before its run ended is found too.
func TestWatchGitAfterTheRun(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
	ctx := context.Background()
	o.openGuard(ctx)
	r := addMemoryRun(t, o, "")
	r.dir = repo
	if _, err := o.containerMounts(ctx, repo, gitguard.TaskSpec{}); err != nil {
		t.Fatal(err)
	}
	o.watchGit(ctx, []sweepRun{r})
	if err := os.WriteFile(filepath.Join(repo, ".git", "commondir"), []byte(t.TempDir()), 0o644); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	delete(o.active, r.taskID)
	o.mu.Unlock()
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "gitMoved" || taskEventCount(t, o, r.taskID, eventGitMoved) != 1 {
		t.Errorf("warnings = %q", got)
	}
}

// A project in the sandbox is looked at without [container] as well, and
// nothing else is then. Such a run has no file of the repository mounted, so
// what a person's git replaces there is no news.
func TestWatchGitInTheSandbox(t *testing.T) {
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	o.openGuard(ctx)
	r := addMemoryRun(t, o, "")
	r.dir = repo
	if _, err := o.guard.Isolate(ctx, repo); err != nil {
		t.Fatal(err)
	}
	plantGitCommand(t, filepath.Join(repo, ".git"))
	o.watchGit(ctx, []sweepRun{r})
	if got := warningCodes(t, o, r.taskID); got != "" || len(o.gitWatches) != 0 {
		t.Errorf("warnings of a run on the host = %q, %d watches", got, len(o.gitWatches))
	}
	r.sandboxed = true
	o.watchGit(ctx, []sweepRun{r})
	if got := warningCodes(t, o, r.taskID); got != "gitProgram" {
		t.Errorf("warnings of a run in the sandbox = %q", got)
	}
	o.mu.Lock()
	delete(o.active, r.taskID)
	o.mu.Unlock()
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "gitProgram" {
		t.Errorf("warnings after that run = %q", got)
	}
	gitConfig(t, repo, "--unset", "core.fsmonitor")
	gitConfig(t, repo, "--unset", "diff.external")
	o.watchGit(ctx, nil)
	if got := warningCodes(t, o, r.taskID); got != "" || len(o.gitWatches) != 0 {
		t.Errorf("warnings of a clean configuration = %q, %d watches", got, len(o.gitWatches))
	}
}

// A runner looks at its own repositories; one of an older build is not asked.
func TestWatchGitOnARunner(t *testing.T) {
	for _, tc := range []struct {
		feature, want string
		calls         int
	}{
		{runnerapi.FeatureGitLook, "gitWritable gitProgram", 2},
		{runnerapi.FeatureUpkeep, "", 0},
	} {
		t.Run(tc.feature, func(t *testing.T) {
			stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
			o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
			ctx := context.Background()
			var asked []runnerapi.GitLookRequest
			api := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var in runnerapi.GitLookRequest
				if req.URL.Path != runnerapi.PathGitLook || !runnerapi.Decode(w, req, &in) {
					return
				}
				asked = append(asked, in)
				runnerapi.WriteJSON(w, http.StatusOK, runnerapi.GitLookResponse{
					Replaced: []string{"/r/.git/config"}, Programs: []string{"core.fsmonitor"},
				})
			})
			const runner = "rnr_git"
			connectLookRunner(t, o, runner, api, tc.feature)
			r := addMemoryRun(t, o, runner)
			r.dir = "/r"
			o.noteGitMounts(ctx, &host{o: o, rc: o.runnerConn(runner)}, model.Run{ID: r.runID}, r.dir)
			o.watchGit(ctx, []sweepRun{r})
			if got := warningCodes(t, o, r.taskID); got != tc.want || len(asked) != tc.calls {
				t.Fatalf("warnings = %q after %+v, want %q", got, asked, tc.want)
			}
			if tc.calls > 0 && (!asked[0].Start || asked[1].Start || asked[1].RunID != r.runID || asked[1].Dir != "/r") {
				t.Errorf("asked %+v", asked)
			}
		})
	}
}
