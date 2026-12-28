package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// newBakeOffTest is a git repository plus an orchestrator with a worktree
// root and the global worktree setting off, so a contender's worktree can
// only come from the bake-off forcing it.
func newBakeOffTest(t *testing.T, mutate func(*config.Config)) (*Orchestrator, *store.Store, *resumeFakeHerdr, string, string) {
	t.Helper()
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = false
		c.Git.WorktreeRoot = root
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 2
		if mutate != nil {
			mutate(c)
		}
	})
	return o, st, fake, repo, root
}

func twoContenders() []BakeOffContenderInput {
	return []BakeOffContenderInput{
		{AgentKind: "claude", AgentModel: ptr("sonnet")},
		{AgentKind: "claude", AgentModel: ptr("opus"), AgentEffort: ptr("high")},
	}
}

func createTestBakeOff(t *testing.T, o *Orchestrator, repo string, autostart bool) *model.BakeOffView {
	t.Helper()
	view, err := o.CreateBakeOff(context.Background(), CreateBakeOffInput{
		Title: "Fix the parser", Prompt: "Fix the parser bug", RepoPath: repo,
		Autostart: ptr(autostart), Contenders: twoContenders(),
	})
	if err != nil {
		t.Fatalf("CreateBakeOff: %v", err)
	}
	if len(view.Contenders) != 2 {
		t.Fatalf("contenders = %d, want 2", len(view.Contenders))
	}
	return view
}

func contenderIDs(view *model.BakeOffView) (string, string) {
	return view.Contenders[0].TaskID, view.Contenders[1].TaskID
}

func gitOK(dir string, args ...string) bool {
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Run() == nil
}

// TestBakeOffCreateForcesWorktrees checks creation: one brief, one bake-off
// id, and a separate worktree per contender although [git]
// worktrees is off.
func TestBakeOffCreateForcesWorktrees(t *testing.T) {
	o, st, fake, repo, root := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)

	if view.ID == "" || !strings.HasPrefix(view.ID, "bko_") || view.RepoPath != repo {
		t.Fatalf("bake-off = %+v", view.BakeOff)
	}
	if view.Decision != nil || view.KeptTaskID != "" {
		t.Fatalf("new bake-off already decided: %+v", view.BakeOff)
	}
	wantLabels := []string{"claude · sonnet", "claude · opus · high"}
	for i, c := range view.Contenders {
		if c.Task == nil || c.Deleted {
			t.Fatalf("contender %d has no task: %+v", i, c)
		}
		task := c.Task.Task
		if task.BakeOffID != view.ID || !task.Worktree {
			t.Fatalf("contender %d = bake_off %q worktree %v", i, task.BakeOffID, task.Worktree)
		}
		if task.Prompt != "Fix the parser bug" || task.Status != model.TaskQueued {
			t.Fatalf("contender %d prompt %q status %s", i, task.Prompt, task.Status)
		}
		if c.Label != wantLabels[i] || task.Title != "Fix the parser · "+wantLabels[i] {
			t.Fatalf("contender %d label %q title %q", i, c.Label, task.Title)
		}
		if c.DiffError != "Not started yet." || c.Diff != nil {
			t.Fatalf("unstarted contender %d diff = %+v / %q", i, c.Diff, c.DiffError)
		}
		if payload := eventPayload(t, st, task.ID, "task.created"); payload["bake_off"] != view.ID {
			t.Fatalf("task.created payload = %v", payload)
		}
	}

	a, b := contenderIDs(view)
	paths := map[string]bool{}
	for _, id := range []string{a, b} {
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
		run, err := st.LatestRun(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if run.WorktreePath != filepath.Join(root, id) || run.Branch == "" || run.BaseCommit == "" {
			t.Fatalf("contender %s run = path %q branch %q base %q", id, run.WorktreePath, run.Branch, run.BaseCommit)
		}
		paths[run.WorktreePath] = true
	}
	if len(paths) != 2 {
		t.Fatalf("contenders share a checkout: %v", paths)
	}
	for _, cwd := range fake.workspaceCwds() {
		if !paths[cwd] {
			t.Fatalf("workspace cwd %q is not a contender worktree (%v)", cwd, paths)
		}
	}

	// An ordinary task asking for a worktree does not get one while the
	// setting is off: the bake-off is what forced it.
	plain, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "plain", RepoPath: repo, AgentKind: "claude", Worktree: ptr(true), Autostart: ptr(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, plain.ID); err != nil {
		t.Fatalf("StartTask plain: %v", err)
	}
	waitTaskStatus(t, st, plain.ID, model.TaskReview)
	if run, _ := st.LatestRun(ctx, plain.ID); run == nil || run.WorktreePath != "" {
		t.Fatalf("plain task got a worktree with worktrees off: %+v", run)
	}

	// The comparison reads each contender's own worktree.
	runA, _ := st.LatestRun(ctx, a)
	if err := os.WriteFile(filepath.Join(runA.WorktreePath, "a.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatalf("GetBakeOff: %v", err)
	}
	ca, cb := got.Contenders[0], got.Contenders[1]
	if ca.Diff == nil || ca.Diff.Additions != 2 || len(ca.Diff.Files) != 1 || ca.Diff.Files[0].Path != "a.txt" {
		t.Fatalf("contender A diff = %+v (%q)", ca.Diff, ca.DiffError)
	}
	if cb.Diff == nil || cb.Diff.Additions != 0 || len(cb.Diff.Files) != 0 {
		t.Fatalf("contender B diff = %+v (%q)", cb.Diff, cb.DiffError)
	}
	if ca.Usage.Runs != 1 || ca.Task.Status != model.TaskReview {
		t.Fatalf("contender A usage %+v status %s", ca.Usage, ca.Task.Status)
	}
	list, err := o.ListBakeOffs(ctx, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != view.ID {
		t.Fatalf("ListBakeOffs = %+v, %v", list, err)
	}
}

// TestBakeOffImagesReachEveryContenderAndSurviveRivalDeletion checks that a
// shared upload becomes private per-contender copies, each exported into its
// own worktree, and that deleting one task removes only its copies.
func TestBakeOffImagesReachEveryContenderAndSurviveRivalDeletion(t *testing.T) {
	o, st, fake, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", repo)
	upload, err := o.UploadImage(ctx, project.ID, "broken layout.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	other := createTestProject(t, o, "Pulse", t.TempDir())
	foreign, err := o.UploadImage(ctx, other.ID, "foreign.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateBakeOff(ctx, CreateBakeOffInput{
		Prompt: "Fix the layout", ProjectID: project.ID, Autostart: ptr(false),
		ImageIDs: []string{foreign.ID}, Contenders: twoContenders(),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign bake-off image: %v, want ErrInvalid", err)
	}

	view, err := o.CreateBakeOff(ctx, CreateBakeOffInput{
		Title: "Fix the layout", Prompt: "Fix the layout", ProjectID: project.ID,
		RepoPath: repo, Autostart: ptr(false), ImageIDs: []string{upload.ID, upload.ID},
		Contenders: twoContenders(),
	})
	if err != nil {
		t.Fatalf("CreateBakeOff: %v", err)
	}
	a, b := contenderIDs(view)
	if a == b {
		t.Fatal("contenders share a task id")
	}
	refs := make([]model.ImageRef, 0, len(view.Contenders))
	seen := map[string]bool{}
	for _, contender := range view.Contenders {
		if contender.Task == nil || len(contender.Task.ImageRefs) != 1 {
			t.Fatalf("contender %s images = %+v", contender.TaskID, contender.Task)
		}
		ref := contender.Task.ImageRefs[0]
		if ref.ID == upload.ID || seen[ref.ID] || ref.Name != upload.Name || ref.MIME != upload.MIME || ref.Size != upload.Size {
			t.Fatalf("contender %s image ref = %+v, upload = %+v", contender.TaskID, ref, upload)
		}
		seen[ref.ID] = true
		refs = append(refs, ref)
		image, body, err := st.GetImageData(ctx, ref.ID)
		if err != nil || image.TaskID != contender.TaskID || !bytes.Equal(body, testPNG) {
			t.Fatalf("contender %s image = %+v, %d bytes, %v", contender.TaskID, image, len(body), err)
		}
	}
	if source, err := st.GetImage(ctx, upload.ID); err != nil || source.TaskID != "" {
		t.Fatalf("source upload = %+v, %v; want unclaimed", source, err)
	}

	prompts := fake.promptsCopy()
	if len(prompts) != 0 {
		t.Fatalf("unstarted bake-off delivered %d prompts", len(prompts))
	}
	for i, id := range []string{a, b} {
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
		run, err := st.LatestRun(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		path := artifactspkg.ImagePath(refs[i].ID, refs[i].MIME)
		body, err := os.ReadFile(filepath.Join(run.WorktreePath, filepath.FromSlash(path)))
		if err != nil || !bytes.Equal(body, testPNG) {
			t.Fatalf("contender %s exported image = %d bytes, %v", id, len(body), err)
		}
	}
	prompts = fake.promptsCopy()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want 2", len(prompts))
	}
	for i, id := range []string{a, b} {
		path := artifactspkg.ImagePath(refs[i].ID, refs[i].MIME)
		if !strings.Contains(prompts[i], imageRefsHeading) || !strings.Contains(prompts[i], "id "+refs[i].ID) || !strings.Contains(prompts[i], path) {
			t.Fatalf("contender %s prompt lacks its image:\n%s", id, prompts[i])
		}
	}

	if _, err := o.StopTask(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CleanupTask(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DeleteTask(ctx, a); err != nil {
		t.Fatalf("DeleteTask A: %v", err)
	}
	if _, err := st.GetImage(ctx, refs[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted contender's image: %v, want ErrNotFound", err)
	}
	image, body, err := st.GetImageData(ctx, refs[1].ID)
	if err != nil || image.TaskID != b || !bytes.Equal(body, testPNG) {
		t.Fatalf("remaining contender's image = %+v, %d bytes, %v", image, len(body), err)
	}
	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Contenders[0].Deleted || got.Contenders[1].Deleted || got.Contenders[1].Task == nil || len(got.Contenders[1].Task.ImageRefs) != 1 || got.Contenders[1].Task.ImageRefs[0].ID != refs[1].ID {
		t.Fatalf("comparison after rival deletion = %+v", got.Contenders)
	}
}

// TestBakeOffCreateRefusals covers a checkout that is not a git repository,
// a repository with no commit, a server with no worktree root, and malformed
// contender lists. None of them leaves a task behind.
func TestBakeOffCreateRefusals(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()

	notGit := t.TempDir()
	_, err := o.CreateBakeOff(ctx, CreateBakeOffInput{Prompt: "x", RepoPath: notGit, Contenders: twoContenders()})
	if !errors.Is(err, worktree.ErrNotRepository) || !strings.Contains(err.Error(), "not inside a git repository") {
		t.Fatalf("non-git repo error = %v, want ErrNotRepository", err)
	}

	empty := t.TempDir()
	gitRun(t, empty, "init", "-b", "main")
	if _, err := o.CreateBakeOff(ctx, CreateBakeOffInput{Prompt: "x", RepoPath: empty, Contenders: twoContenders()}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("repo without a commit error = %v, want ErrInvalid", err)
	}

	cases := map[string]CreateBakeOffInput{
		"one contender": {Prompt: "x", RepoPath: repo, Contenders: twoContenders()[:1]},
		"four contenders": {Prompt: "x", RepoPath: repo, Contenders: []BakeOffContenderInput{
			{AgentKind: "claude", AgentModel: ptr("a")}, {AgentKind: "claude", AgentModel: ptr("b")},
			{AgentKind: "claude", AgentModel: ptr("c")}, {AgentKind: "claude", AgentModel: ptr("d")},
		}},
		"identical": {Prompt: "x", RepoPath: repo, Contenders: []BakeOffContenderInput{
			{AgentKind: "claude", AgentModel: ptr("opus")}, {AgentKind: "claude", AgentModel: ptr("opus")},
		}},
		"no prompt":     {RepoPath: repo, Contenders: twoContenders()},
		"missing image": {Prompt: "x", RepoPath: repo, ImageIDs: []string{"img_1"}, Contenders: twoContenders()},
		"bad effort": {Prompt: "x", RepoPath: repo, Contenders: []BakeOffContenderInput{
			{AgentKind: "claude"}, {AgentKind: "claude", AgentEffort: ptr("turbo")},
		}},
	}
	for name, in := range cases {
		if _, err := o.CreateBakeOff(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: error = %v, want ErrInvalid", name, err)
		}
	}

	tasks, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("refused bake-offs left %d task(s), %v", len(tasks), err)
	}
	if list, _ := o.ListBakeOffs(ctx, "", 0); len(list) != 0 {
		t.Fatalf("refused bake-offs left %d bake-off(s)", len(list))
	}

	// Without a worktree root there is nowhere to put the contenders.
	bare, _, _ := newPhase3Test(t, nil)
	if _, err := bare.CreateBakeOff(ctx, CreateBakeOffInput{Prompt: "x", RepoPath: repo, Contenders: twoContenders()}); !errors.Is(err, ErrConflict) {
		t.Fatalf("no worktree root error = %v, want ErrConflict", err)
	}
}

// TestBakeOffContendersQueueIndependently: both contenders count against
// max_per_repo of their shared repository, and each is admitted on its own.
func TestBakeOffContendersQueueIndependently(t *testing.T) {
	o, st, fake, repo, _ := newBakeOffTest(t, func(c *config.Config) {
		c.Queue.MaxPerRepo = 1
	})
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	a, b := contenderIDs(view)

	if _, err := o.StartTask(ctx, a); err != nil {
		t.Fatalf("StartTask A: %v", err)
	}
	waitTaskStatus(t, st, a, model.TaskReview)
	holdRunning(t, o, st, fake, a)

	// Contender A holds the repository's only slot, worktree or not.
	_, err := o.StartTask(ctx, b)
	var full *QueueFullError
	if !errors.As(err, &full) {
		t.Fatalf("StartTask B error = %v, want QueueFullError", err)
	}
	enableAutostart(t, st, b)
	wakeQueue(o)
	if task, _ := st.GetTask(ctx, b); task.Status != model.TaskQueued {
		t.Fatalf("contender B = %s while A holds the slot, want queued", task.Status)
	}

	// A's turn settles into review, which frees the slot, and the scheduler
	// admits B without any bake-off coupling.
	settleReview(t, o, st, fake, a)
	wakeQueue(o)
	waitTaskStatus(t, st, b, model.TaskReview)

	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got.Contenders {
		if c.Task.Status != model.TaskReview || c.Durations.WallSeconds < 0 {
			t.Fatalf("contender %s = %s %+v", c.TaskID, c.Task.Status, c.Durations)
		}
		if c.Task.Status == model.TaskDone {
			t.Fatalf("contender %s was marked done", c.TaskID)
		}
	}
}

// TestBakeOffUsageHoldHoldsOneContender: the limit-aware queue holds the
// contender on an exhausted account and runs the other; a contender never
// fails over onto its rival's account.
func TestBakeOffUsageHoldHoldsOneContender(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	usage := &fakeUsage{}
	o.SetUsageSource(usage)
	ctx := context.Background()
	account, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateClaudeAccount: %v", err)
	}
	resets := time.Now().Add(time.Hour)
	usage.set(claudeUsage("default", fullWindow(resets)),
		claudeUsage(account.ID, limits.Window{Key: "session", Percent: 20, ResetsAt: &resets}))

	view, err := o.CreateBakeOff(ctx, CreateBakeOffInput{
		Prompt: "Fix the parser bug", RepoPath: repo, Autostart: ptr(true),
		Contenders: []BakeOffContenderInput{
			{AgentKind: "claude"},
			{AgentKind: "claude", AgentAccount: strp(account.ID)},
		},
	})
	if err != nil {
		t.Fatalf("CreateBakeOff: %v", err)
	}
	held, runs := contenderIDs(view)
	waitTaskStatus(t, st, runs, model.TaskReview)
	wakeQueue(o)

	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := got.Contenders[0]
	if h.TaskID != held || h.Task.Status != model.TaskQueued || h.Task.QueueHold == nil {
		t.Fatalf("held contender = %s hold %+v", h.Task.Status, h.Task.QueueHold)
	}
	if h.Task.AgentAccount != "" {
		t.Fatalf("held contender failed over to %q", h.Task.AgentAccount)
	}
	if r := got.Contenders[1]; r.Label != "claude · default model · Work" || r.Task.AgentAccount != account.ID {
		t.Fatalf("running contender label %q account %q", r.Label, r.Task.AgentAccount)
	}
}

// TestBakeOffKeepMergesWinnerAndDiscardsRival: keep merges the winner's
// committed work, stops the rival and removes its worktree (keeping its
// branch), records the decision on the bake-off and both timelines, and
// marks nothing done.
func TestBakeOffKeepMergesWinnerAndDiscardsRival(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	win, lose := contenderIDs(view)
	for _, id := range []string{win, lose} {
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
	}
	winRun, _ := st.LatestRun(ctx, win)
	loseRun, _ := st.LatestRun(ctx, lose)
	if err := os.WriteFile(filepath.Join(winRun.WorktreePath, "winner.txt"), []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, winRun.WorktreePath, "add", "winner.txt")
	gitRun(t, winRun.WorktreePath, "commit", "-m", "winner")
	if err := os.WriteFile(filepath.Join(loseRun.WorktreePath, "loser.txt"), []byte("lost\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: "tsk_stranger", Merge: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("keep of a non-contender = %v, want ErrInvalid", err)
	}
	if _, err := o.KeepBakeOff(ctx, "bko_missing", KeepBakeOffInput{TaskID: win}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("keep of a missing bake-off = %v, want ErrNotFound", err)
	}

	got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: win, Merge: true})
	if err != nil {
		t.Fatalf("KeepBakeOff: %v", err)
	}
	if got.KeptTaskID != win || got.KeptAt == nil || got.Decision == nil || !got.Decision.Merged {
		t.Fatalf("decision = %+v", got.BakeOff)
	}
	if got.Decision.DecidedAt == nil || !got.Decision.DecidedAt.Equal(*got.KeptAt) {
		t.Fatalf("decision time = %v, kept_at = %v", got.Decision.DecidedAt, got.KeptAt)
	}
	if got.Decision.Branch != winRun.Branch || got.Decision.BaseBranch != "main" {
		t.Fatalf("decision branch %q base %q", got.Decision.Branch, got.Decision.BaseBranch)
	}
	if len(got.Decision.Discarded) != 1 {
		t.Fatalf("discarded = %+v", got.Decision.Discarded)
	}
	d := got.Decision.Discarded[0]
	if d.TaskID != lose || d.PriorStatus != model.TaskReview || !d.Stopped || !d.WorktreeRemoved ||
		d.WorktreePath != loseRun.WorktreePath || d.Branch != loseRun.Branch || d.Error != "" {
		t.Fatalf("discard = %+v", d)
	}

	// The winner's commit is on main; the loser's folder is gone, its branch
	// is not.
	if data, err := os.ReadFile(filepath.Join(repo, "winner.txt")); err != nil || string(data) != "kept\n" {
		t.Fatalf("winner.txt in the base checkout = %q, %v", data, err)
	}
	if worktreeExists(loseRun.WorktreePath) {
		t.Fatalf("loser worktree %s still exists", loseRun.WorktreePath)
	}
	if !gitOK(repo, "rev-parse", "--verify", "refs/heads/"+loseRun.Branch) {
		t.Fatalf("loser branch %s was deleted", loseRun.Branch)
	}
	if !worktreeExists(winRun.WorktreePath) {
		t.Fatalf("winner worktree %s was removed", winRun.WorktreePath)
	}

	winner, _ := st.GetTask(ctx, win)
	loser, _ := st.GetTask(ctx, lose)
	if winner.Status != model.TaskReview {
		t.Fatalf("winner status = %s, want review (never auto-done)", winner.Status)
	}
	if loser.Status != model.TaskStopped {
		t.Fatalf("loser status = %s, want stopped", loser.Status)
	}
	kept := eventPayload(t, st, win, eventBakeOffKept)
	if kept["bake_off"] != view.ID || kept["merged"] != true || kept["branch"] != winRun.Branch {
		t.Fatalf("bake_off.kept payload = %v", kept)
	}
	if ids, _ := kept["discarded"].([]any); len(ids) != 1 || ids[0] != lose {
		t.Fatalf("bake_off.kept discarded = %v", kept["discarded"])
	}
	disc := eventPayload(t, st, lose, eventBakeOffDiscarded)
	if disc["kept"] != win || disc["prior_status"] != "review" || disc["worktree_removed"] != true ||
		disc["worktree_path"] != loseRun.WorktreePath {
		t.Fatalf("bake_off.discarded payload = %v", disc)
	}
	if eventTypes(t, st, win)["worktree.merged"] != 1 || eventTypes(t, st, lose)["worktree.removed"] != 1 {
		t.Fatalf("merge/removal not on the timelines: %v / %v", eventTypes(t, st, win), eventTypes(t, st, lose))
	}

	// The decision is made once.
	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: lose}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second keep = %v, want ErrConflict", err)
	}
	stored, err := st.GetBakeOff(ctx, view.ID)
	if err != nil || stored.KeptTaskID != win {
		t.Fatalf("stored decision = %+v, %v", stored, err)
	}
}

func TestBakeOffKeepClearsMissingDiscardRegistration(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	win, lose := contenderIDs(view)
	for _, id := range []string{win, lose} {
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
	}
	loseRun, err := st.LatestRun(ctx, lose)
	if err != nil || loseRun == nil {
		t.Fatalf("LatestRun %s: %+v, %v", lose, loseRun, err)
	}
	if err := os.RemoveAll(loseRun.WorktreePath); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: win})
	if err != nil {
		t.Fatalf("KeepBakeOff: %v", err)
	}
	if got.Decision == nil || len(got.Decision.Discarded) != 1 {
		t.Fatalf("decision = %+v", got.Decision)
	}
	d := got.Decision.Discarded[0]
	if d.TaskID != lose || !d.WorktreeRemoved || d.Error != "" {
		t.Fatalf("discard = %+v, want missing registration removed", d)
	}
	if eventTypes(t, st, lose)["worktree.removed"] != 1 {
		t.Fatalf("discard timeline = %v", eventTypes(t, st, lose))
	}
	gitRun(t, repo, "checkout", loseRun.Branch)
	gitRun(t, repo, "checkout", "main")
}

// TestBakeOffKeepWithoutMergeStopsQueuedRival keeps the winner's worktree
// for later and stops a rival that never started (nothing to remove). A
// contender that never started cannot be kept.
func TestBakeOffKeepWithoutMergeStopsQueuedRival(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	win, queued := contenderIDs(view)
	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: win}); !errors.Is(err, ErrConflict) {
		t.Fatalf("keep of an unstarted contender = %v, want ErrConflict", err)
	}
	if _, err := o.StartTask(ctx, win); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, win, model.TaskReview)
	winRun, _ := st.LatestRun(ctx, win)

	got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: win})
	if err != nil {
		t.Fatalf("KeepBakeOff: %v", err)
	}
	if got.Decision == nil || got.Decision.Merged || got.Decision.Branch != winRun.Branch {
		t.Fatalf("decision = %+v", got.Decision)
	}
	d := got.Decision.Discarded
	if len(d) != 1 || d[0].TaskID != queued || d[0].PriorStatus != model.TaskQueued || !d[0].Stopped ||
		d[0].WorktreePath != "" || d[0].WorktreeRemoved {
		t.Fatalf("discarded = %+v", d)
	}
	if task, _ := st.GetTask(ctx, queued); task.Status != model.TaskStopped {
		t.Fatalf("queued rival = %s, want stopped", task.Status)
	}
	if !worktreeExists(winRun.WorktreePath) {
		t.Fatalf("kept worktree %s was removed", winRun.WorktreePath)
	}
	if _, err := os.Stat(filepath.Join(repo, "winner.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("keep without merge touched the base checkout: %v", err)
	}
}

// TestBakeOffCloseDiscardsEveryContender: an explicit close discards every
// contender without a winner, stops live contenders, force-removes every
// worktree while keeping branches, and records the close on every contender's
// timeline. Missing or ambiguous keep input changes nothing.
func TestBakeOffCloseDiscardsEveryContender(t *testing.T) {
	o, st, fake, _, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, newGitRepo(t), false)
	a, b := contenderIDs(view)
	runs := map[string]model.Run{}
	for _, id := range []string{a, b} {
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
		run, err := st.LatestRun(ctx, id)
		if err != nil || run == nil {
			t.Fatalf("LatestRun %s: %+v, %v", id, run, err)
		}
		runs[id] = *run
		if err := os.WriteFile(filepath.Join(run.WorktreePath, "unusable.txt"), []byte("draft\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	holdRunning(t, o, st, fake, a, b)

	invalid := []struct {
		name  string
		input KeepBakeOffInput
	}{
		{"empty input", KeepBakeOffInput{}},
		{"whitespace task id", KeepBakeOffInput{TaskID: " \t"}},
		{"merge without task", KeepBakeOffInput{Merge: true}},
		{"close with task", KeepBakeOffInput{Close: true, TaskID: a}},
		{"close with whitespace task", KeepBakeOffInput{Close: true, TaskID: " \t"}},
		{"close with merge", KeepBakeOffInput{Close: true, Merge: true}},
	}
	for _, tc := range invalid {
		if _, err := o.KeepBakeOff(ctx, view.ID, tc.input); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s = %v, want ErrInvalid", tc.name, err)
		}
		stored, err := st.GetBakeOff(ctx, view.ID)
		if err != nil || stored.Decision != nil {
			t.Fatalf("%s changed the decision: %+v, %v", tc.name, stored, err)
		}
		for _, id := range []string{a, b} {
			task, err := st.GetTask(ctx, id)
			if err != nil || task.Status != model.TaskRunning {
				t.Fatalf("%s changed contender %s: %+v, %v", tc.name, id, task, err)
			}
			if !worktreeExists(runs[id].WorktreePath) {
				t.Fatalf("%s removed contender %s worktree", tc.name, id)
			}
			if data, err := os.ReadFile(filepath.Join(runs[id].WorktreePath, "unusable.txt")); err != nil || string(data) != "draft\n" {
				t.Fatalf("%s changed contender %s draft: %q, %v", tc.name, id, data, err)
			}
		}
	}
	got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{Close: true})
	if err != nil {
		t.Fatalf("KeepBakeOff close: %v", err)
	}
	if got.KeptTaskID != "" || got.KeptAt != nil || got.Decision == nil || !got.Decision.Closed ||
		got.Decision.TaskID != "" || got.Decision.Merged || got.Decision.DecidedAt == nil {
		t.Fatalf("closed decision = %+v", got.BakeOff)
	}
	if len(got.Decision.Discarded) != 2 {
		t.Fatalf("discarded = %+v", got.Decision.Discarded)
	}
	for i, d := range got.Decision.Discarded {
		id := []string{a, b}[i]
		run := runs[id]
		if d.TaskID != id || d.PriorStatus != model.TaskRunning || !d.Stopped || !d.WorktreeRemoved ||
			d.WorktreePath != run.WorktreePath || d.Branch != run.Branch || d.Error != "" {
			t.Fatalf("discard %s = %+v", id, d)
		}
		task, err := st.GetTask(ctx, id)
		if err != nil || task.Status != model.TaskStopped {
			t.Fatalf("contender %s after close = %+v, %v", id, task, err)
		}
		if worktreeExists(run.WorktreePath) {
			t.Fatalf("contender %s worktree %s still exists", id, run.WorktreePath)
		}
		if !gitOK(view.RepoPath, "rev-parse", "--verify", "refs/heads/"+run.Branch) {
			t.Fatalf("contender %s branch %s was deleted", id, run.Branch)
		}
		closed := eventPayload(t, st, id, eventBakeOffClosed)
		if closed["bake_off"] != view.ID || closed["closed"] != true || closed["prior_status"] != "running" ||
			closed["stopped"] != true || closed["worktree_removed"] != true {
			t.Fatalf("bake_off.closed payload for %s = %v", id, closed)
		}
		if _, kept := closed["kept"]; kept {
			t.Fatalf("close named a winner for %s: %v", id, closed)
		}
		if eventTypes(t, st, id)[eventBakeOffClosed] != 1 || eventTypes(t, st, id)["worktree.removed"] != 1 {
			t.Fatalf("close timeline for %s = %v", id, eventTypes(t, st, id))
		}
	}

	// Neither a second close nor a later keep can replace the decision.
	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{Close: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second close = %v, want ErrConflict", err)
	}
	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: a}); !errors.Is(err, ErrConflict) {
		t.Fatalf("keep after close = %v, want ErrConflict", err)
	}
	stored, err := st.GetBakeOff(ctx, view.ID)
	if err != nil || stored.Decision == nil || !stored.Decision.Closed || stored.KeptTaskID != "" || stored.KeptAt != nil {
		t.Fatalf("stored close = %+v, %v", stored, err)
	}
}

// TestBakeOffConcurrentDecisionsPickOneOutcome: keep and close share the same
// per-bake-off decision lock and once-only store guard. Exactly one wins.
func TestBakeOffConcurrentDecisionsPickOneOutcome(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	keep, queued := contenderIDs(view)
	if _, err := o.StartTask(ctx, keep); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, keep, model.TaskReview)

	type result struct {
		view *model.BakeOffView
		err  error
	}
	results := make(chan result, 2)
	go func() {
		got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{Close: true})
		results <- result{got, err}
	}()
	go func() {
		got, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: keep})
		results <- result{got, err}
	}()

	successes := 0
	var winner result
	for range 2 {
		got := <-results
		if got.err == nil {
			successes++
			winner = got
		} else if !errors.Is(got.err, ErrConflict) {
			t.Fatalf("concurrent decision error = %v, want ErrConflict", got.err)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent decisions succeeded %d times, want 1", successes)
	}
	stored, err := st.GetBakeOff(ctx, view.ID)
	if err != nil || stored.Decision == nil {
		t.Fatalf("stored decision = %+v, %v", stored, err)
	}
	if winner.view == nil || winner.view.Decision == nil || winner.view.Decision.Closed != stored.Decision.Closed ||
		winner.view.Decision.TaskID != stored.Decision.TaskID {
		t.Fatalf("winner %+v does not match stored %+v", winner.view, stored)
	}
	if stored.Decision.Closed {
		if stored.KeptTaskID != "" || stored.KeptAt != nil {
			t.Fatalf("close stored a winner: %+v", stored)
		}
		for _, id := range []string{keep, queued} {
			if task, _ := st.GetTask(ctx, id); task.Status != model.TaskStopped {
				t.Fatalf("closed contender %s = %s, want stopped", id, task.Status)
			}
		}
	} else {
		if stored.KeptTaskID != keep || stored.KeptAt == nil {
			t.Fatalf("keep stored = %+v", stored)
		}
		if task, _ := st.GetTask(ctx, keep); task.Status != model.TaskReview {
			t.Fatalf("kept contender = %s, want review", task.Status)
		}
		if task, _ := st.GetTask(ctx, queued); task.Status != model.TaskStopped {
			t.Fatalf("discarded queued contender = %s, want stopped", task.Status)
		}
	}
}

// TestBakeOffEditAndDeleteContender: the shared brief is fixed and a
// contender cannot drop its worktree; deleting a contender is noted on the
// others, and the bake-off goes with its last contender.
func TestBakeOffEditAndDeleteContender(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	a, b := contenderIDs(view)

	if _, err := o.EditTask(ctx, a, EditTaskInput{Prompt: ptr("Something else")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("edit of the brief = %v, want ErrConflict", err)
	}
	if _, err := o.EditTask(ctx, a, EditTaskInput{Worktree: ptr(false)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("worktree off = %v, want ErrInvalid", err)
	}
	if edited, err := o.EditTask(ctx, a, EditTaskInput{AgentEffort: ptr("low")}); err != nil || edited.AgentEffort != "low" {
		t.Fatalf("edit of the effort = %+v, %v", edited, err)
	}

	if _, err := o.DeleteTask(ctx, a); err != nil {
		t.Fatalf("DeleteTask A: %v", err)
	}
	if payload := eventPayload(t, st, b, eventBakeOffContenderDeleted); payload["task"] != a {
		t.Fatalf("contender_deleted payload = %v", payload)
	}
	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatalf("GetBakeOff after one delete: %v", err)
	}
	if !got.Contenders[0].Deleted || got.Contenders[0].Task != nil || got.Contenders[1].Deleted {
		t.Fatalf("columns after delete = %+v", got.Contenders)
	}
	if _, err := o.KeepBakeOff(ctx, view.ID, KeepBakeOffInput{TaskID: a}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("keep of a deleted contender = %v, want ErrInvalid", err)
	}

	if _, err := o.DeleteTask(ctx, b); err != nil {
		t.Fatalf("DeleteTask B: %v", err)
	}
	if _, err := o.GetBakeOff(ctx, view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bake-off after its last contender = %v, want ErrNotFound", err)
	}
}

// TestBakeOffContendersShareTheIssue: a linked issue goes to every
// contender, and linking or unlinking one contender moves them all.
func TestBakeOffContendersShareTheIssue(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Delta Agent", repo)
	iss := createTestIssue(t, o, project.ID, "Parser bug", IssueInput{})

	view, err := o.CreateBakeOff(ctx, CreateBakeOffInput{
		Prompt: "Fix the parser bug", ProjectID: project.ID, IssueID: iss.ID,
		Autostart: ptr(false), Contenders: twoContenders(),
	})
	if err != nil {
		t.Fatalf("CreateBakeOff: %v", err)
	}
	if view.IssueID != iss.ID || view.ProjectID != project.ID {
		t.Fatalf("bake-off issue %q project %q", view.IssueID, view.ProjectID)
	}
	a, b := contenderIDs(view)
	for _, id := range []string{a, b} {
		if task, _ := st.GetTask(ctx, id); task.IssueID != iss.ID {
			t.Fatalf("contender %s issue = %q", id, task.IssueID)
		}
	}

	if _, err := o.UnlinkIssueTask(ctx, project.ID, iss.ID, a); err != nil {
		t.Fatalf("UnlinkIssueTask: %v", err)
	}
	for _, id := range []string{a, b} {
		if task, _ := st.GetTask(ctx, id); task.IssueID != "" {
			t.Fatalf("contender %s still on issue %q", id, task.IssueID)
		}
	}
	other := createTestIssue(t, o, project.ID, "Other", IssueInput{})
	if _, err := o.LinkIssueTask(ctx, project.ID, other.ID, b); err != nil {
		t.Fatalf("LinkIssueTask: %v", err)
	}
	for _, id := range []string{a, b} {
		if task, _ := st.GetTask(ctx, id); task.IssueID != other.ID {
			t.Fatalf("contender %s issue = %q, want %q", id, task.IssueID, other.ID)
		}
	}
	if stored, _ := st.GetBakeOff(ctx, view.ID); stored.IssueID != other.ID {
		t.Fatalf("bake-off issue = %q", stored.IssueID)
	}
}

// The contender's label reads as before, and carries its message.
func TestContenderLabelMessage(t *testing.T) {
	cases := []struct {
		task    model.Task
		account string
		want    string
	}{
		{model.Task{AgentKind: "claude", AgentModel: "opus", AgentEffort: "high", AgentAccount: "acct_1"}, "Work account", "claude · opus · high · Work account"},
		{model.Task{AgentKind: "claude", AgentAccount: "acct_1"}, "", "claude · default model · acct_1"},
		{model.Task{AgentKind: "codex", AgentEffort: "low"}, "", "codex · default model · low"},
	}
	for _, c := range cases {
		if got := contenderLabel(c.task, c.account); got != c.want {
			t.Errorf("contenderLabel = %q, want %q", got, c.want)
		}
		if got := i18n.Render(msgContenderLabel.Msg(contenderArgs(c.task, c.account))); got != c.want {
			t.Errorf("rendered message = %q, want %q", got, c.want)
		}
	}
}
