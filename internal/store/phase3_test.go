package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// openSchema writes the suite's database at schema version max to path and
// opens it raw, the starting point of the upgrade tests: they add legacy rows
// and close it, then Open (or migrateSchema) applies the later migrations.
// Each raw statement commits on its own, so the connection turns fsync off
// (synchronous(OFF)); Open sets its own when the test hands the file over.
func openSchema(t *testing.T, path string, max int) *sql.DB {
	t.Helper()
	writeTestSchema(t, path, max)
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	return db
}

// migrateSchema opens the database at path without Open and applies the
// migrations up to version target only, for an upgrade test that checks the
// schema one migration adds: the later migrations cost seconds under -race.
// A test that reads through the Store API needs every column, so it calls
// Open instead.
func migrateSchema(t *testing.T, path string, target int) *Store {
	t.Helper()
	ctx := context.Background()
	st, err := openDB(ctx, path)
	if err != nil {
		t.Fatalf("open %d: %v", target, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.migrateTo(ctx, target); err != nil {
		t.Fatalf("migrate to %d: %v", target, err)
	}
	var version int
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("max schema version: %v", err)
	}
	if version != target {
		t.Fatalf("schema version = %d, want %d", version, target)
	}
	return st
}

func TestSearchTasksAndMessages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	login := model.Task{
		ID: "tsk_login", Title: "Fix the login bug",
		Prompt: "The authentication flow is broken", RepoPath: "/repo/a",
		AgentKind: "claude", Status: model.TaskQueued, CreatedAt: testBase, UpdatedAt: testBase,
	}
	if err := st.CreateTask(ctx, login); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_login", TaskID: "tsk_login", Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunRunning, StartedAt: testBase, LastActivityAt: testBase,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_login", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "The flaky authentication test needs a retry", SourceKey: "msg:k1", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	// The same transcript line re-read must not duplicate its search hit.
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_login", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "The flaky authentication test needs a retry", SourceKey: "msg:k1", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage dedupe: %v", err)
	}

	// Title match.
	hits, err := st.Search(ctx, "", "login", 10)
	if err != nil {
		t.Fatalf("Search login: %v", err)
	}
	if len(hits.Tasks) != 1 || hits.Tasks[0].Task.ID != "tsk_login" {
		t.Fatalf("title hits = %+v", hits.Tasks)
	}

	// Prefix match on the prompt.
	hits, err = st.Search(ctx, "", "auth", 10)
	if err != nil {
		t.Fatalf("Search auth: %v", err)
	}
	if len(hits.Tasks) != 1 {
		t.Fatalf("prefix hits = %+v", hits.Tasks)
	}

	// Message match with a snippet and owning ids.
	hits, err = st.Search(ctx, "", "flaky", 10)
	if err != nil {
		t.Fatalf("Search flaky: %v", err)
	}
	if len(hits.Messages) != 1 {
		t.Fatalf("message hits = %+v", hits.Messages)
	}
	m := hits.Messages[0]
	if m.TaskID != "tsk_login" || m.RunID != "run_login" || m.MessageID == "" {
		t.Fatalf("message hit = %+v", m)
	}
	if m.Snippet == "" || !strings.Contains(strings.ToLower(m.Snippet), "flaky") {
		t.Fatalf("snippet = %q", m.Snippet)
	}

	// Blank queries return empty, non-nil slices.
	hits, err = st.Search(ctx, "", "   ", 10)
	if err != nil {
		t.Fatalf("Search blank: %v", err)
	}
	if hits.Tasks == nil || hits.Messages == nil || len(hits.Tasks)+len(hits.Messages) != 0 {
		t.Fatalf("blank search = %+v", hits)
	}

	// No match is not an error.
	hits, err = st.Search(ctx, "", "zzzznotfound", 10)
	if err != nil || len(hits.Tasks)+len(hits.Messages) != 0 {
		t.Fatalf("no-match search = %+v, %v", hits, err)
	}

	// FTS operators in user input are quoted literally, never evaluated.
	if _, err := st.Search(ctx, "", `" OR 1=1 -- MATCH`, 10); err != nil {
		t.Fatalf("operator-like query returned an error: %v", err)
	}
}

func TestSearchLimitAndUpdate(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	for _, id := range []string{"tsk_g1", "tsk_g2", "tsk_g3"} {
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: "Gadget " + id, Prompt: "gadget prompt", RepoPath: "/repo",
			AgentKind: "claude", Status: model.TaskQueued, CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := st.Search(ctx, "", "gadget", 1)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits.Tasks) != 1 {
		t.Fatalf("limit ignored: %+v", hits.Tasks)
	}

	task, err := st.GetTask(ctx, "tsk_g1")
	if err != nil {
		t.Fatal(err)
	}
	task.Title = "Renamed widget"
	task.Prompt = "different body"
	task.UpdatedAt = testBase.Add(time.Minute)
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	hits, err = st.Search(ctx, "", "gadget", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits.Tasks) != 2 {
		t.Fatalf("stale FTS row after update: %+v", hits.Tasks)
	}
	hits, err = st.Search(ctx, "", "renamed", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits.Tasks) != 1 || hits.Tasks[0].Task.ID != "tsk_g1" {
		t.Fatalf("updated title not searchable: %+v", hits.Tasks)
	}
}

func TestTemplateCRUD(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	b, err := st.CreateTemplate(ctx, model.Template{Name: "Beta", Prompt: "do beta"})
	if err != nil {
		t.Fatalf("CreateTemplate Beta: %v", err)
	}
	a, err := st.CreateTemplate(ctx, model.Template{
		Name: "Alpha", Prompt: "do alpha", RepoPath: "/repo", AgentKind: "claude", Worktree: true,
	})
	if err != nil {
		t.Fatalf("CreateTemplate Alpha: %v", err)
	}
	if a.ID == "" || a.Worktree != true || a.AgentKind != "claude" {
		t.Fatalf("created template = %+v", a)
	}

	got, err := st.GetTemplate(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetTemplate: %v", err)
	}
	if got.Name != "Alpha" || got.Prompt != "do alpha" || got.RepoPath != "/repo" || !got.Worktree {
		t.Fatalf("template = %+v", got)
	}

	list, err := st.ListTemplates(ctx, "")
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if len(list) != 2 || list[0].Name != "Alpha" || list[1].ID != b.ID {
		t.Fatalf("list = %+v", list)
	}

	got.Name = "Alpha renamed"
	got.Prompt = "do renamed"
	got.Worktree = false
	updated, err := st.UpdateTemplate(ctx, *got)
	if err != nil {
		t.Fatalf("UpdateTemplate: %v", err)
	}
	if updated.Name != "Alpha renamed" || updated.Prompt != "do renamed" || updated.Worktree {
		t.Fatalf("updated = %+v", updated)
	}
	if !updated.CreatedAt.Equal(got.CreatedAt) {
		t.Fatalf("created_at changed: %s -> %s", got.CreatedAt, updated.CreatedAt)
	}

	if err := st.DeleteTemplate(ctx, a.ID); err != nil {
		t.Fatalf("DeleteTemplate: %v", err)
	}
	if _, err := st.GetTemplate(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTemplate after delete = %v, want ErrNotFound", err)
	}
	if err := st.DeleteTemplate(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestQueueAndDependencyQueries(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	base := testBase
	create := func(id string, created time.Time, parent, dep string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
			Status: model.TaskQueued, ParentID: parent, DependsOn: dep,
			CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
	}
	create("tsk_second", base.Add(time.Minute), "", "")
	create("tsk_first", base, "", "")
	create("tsk_child", base.Add(2*time.Minute), "tsk_first", "tsk_first")

	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatalf("QueuedTasks: %v", err)
	}
	if len(queued) != 3 || queued[0].ID != "tsk_first" || queued[1].ID != "tsk_second" || queued[2].ID != "tsk_child" {
		t.Fatalf("queued order = %+v", queued)
	}
	positions, err := st.QueuePositions(ctx)
	if err != nil {
		t.Fatalf("QueuePositions: %v", err)
	}
	if positions["tsk_first"] != 1 || positions["tsk_child"] != 3 {
		t.Fatalf("positions = %+v", positions)
	}
	pos, err := st.QueuePosition(ctx, "tsk_second")
	if err != nil || pos != 2 {
		t.Fatalf("QueuePosition = %d, %v", pos, err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_first", model.TaskDone, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	if pos, err := st.QueuePosition(ctx, "tsk_first"); err != nil || pos != 0 {
		t.Fatalf("done QueuePosition = %d, %v; want 0", pos, err)
	}

	dep, found, err := st.DependencyStatus(ctx, "tsk_first")
	if err != nil || !found || dep != model.TaskDone {
		t.Fatalf("DependencyStatus = %q, %v, %v", dep, found, err)
	}
	if _, found, err := st.DependencyStatus(ctx, "tsk_missing"); err != nil || found {
		t.Fatalf("missing DependencyStatus found=%v err=%v", found, err)
	}

	children, err := st.ChildTaskIDs(ctx, "tsk_first")
	if err != nil || len(children) != 1 || children[0] != "tsk_child" {
		t.Fatalf("ChildTaskIDs = %v, %v", children, err)
	}
}

func TestRunWorktreeRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_wt", "/repo", model.TaskQueued, testBase)

	run := model.Run{
		ID: "run_wt", TaskID: "tsk_wt", Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunStarting,
		StartedAt: testBase, LastActivityAt: testBase,
		WorktreePath: "/wt/tsk_wt", Branch: "platform/fix-abc123",
		BaseCommit: "abc123", BaseBranch: "main",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.WorktreePath != run.WorktreePath || got.Branch != run.Branch ||
		got.BaseCommit != run.BaseCommit || got.BaseBranch != run.BaseBranch {
		t.Fatalf("worktree fields = %+v", got)
	}

	if err := st.SetRunWorktree(ctx, run.ID, model.WorktreeRef{
		Path: "/wt/other", Branch: "platform/other-def456", BaseCommit: "def456", BaseBranch: "develop",
	}); err != nil {
		t.Fatalf("SetRunWorktree: %v", err)
	}
	got, err = st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorktreePath != "/wt/other" || got.Branch != "platform/other-def456" ||
		got.BaseCommit != "def456" || got.BaseBranch != "develop" {
		t.Fatalf("updated worktree fields = %+v", got)
	}
	latest, err := st.LatestRun(ctx, "tsk_wt")
	if err != nil || latest == nil || latest.WorktreePath != "/wt/other" {
		t.Fatalf("LatestRun = %+v, %v", latest, err)
	}
}

func TestSearchMessagesScopedToLatestRun(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	const taskID = "tsk_search_runs"

	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "Search runs", Prompt: "prompt",
		RepoPath: "/repo/search", AgentKind: "claude", Status: model.TaskRunning,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	oldStart := testBase
	newStart := testBase.Add(time.Minute)
	for _, run := range []model.Run{
		{
			ID: "run_search_old", TaskID: taskID, Attempt: 1, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunEnded, StartedAt: oldStart, LastActivityAt: oldStart,
		},
		{
			ID: "run_search_new", TaskID: taskID, Attempt: 2, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunRunning, StartedAt: newStart, LastActivityAt: newStart,
		},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", run.ID, err)
		}
	}
	for _, msg := range []model.Message{
		{
			RunID: "run_search_old", Role: model.RoleAssistant, Kind: model.KindText,
			Content: "retiredword from the previous attempt", CreatedAt: oldStart,
		},
		{
			RunID: "run_search_new", Role: model.RoleAssistant, Kind: model.KindText,
			Content: "freshword from the latest attempt", CreatedAt: newStart,
		},
	} {
		if _, err := st.AppendMessage(ctx, msg); err != nil {
			t.Fatalf("AppendMessage(%s): %v", msg.RunID, err)
		}
	}

	hits, err := st.Search(ctx, "", "retiredword", 10)
	if err != nil {
		t.Fatalf("Search old: %v", err)
	}
	if len(hits.Messages) != 0 {
		t.Fatalf("old-run message was returned: %+v", hits.Messages)
	}
	hits, err = st.Search(ctx, "", "freshword", 10)
	if err != nil {
		t.Fatalf("Search new: %v", err)
	}
	if len(hits.Messages) != 1 || hits.Messages[0].RunID != "run_search_new" {
		t.Fatalf("latest-run hits = %+v, want run_search_new", hits.Messages)
	}
}

// A host that steps its wall clock backwards (WSL2 does every 30 s) can give a
// retry an earlier started_at than the run it replaced. The latest run is the
// highest attempt regardless.
func TestLatestRunFollowsAttemptWhenClockStepsBack(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	const taskID = "tsk_clock_step"
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "Clock step", Prompt: "prompt",
		RepoPath: "/repo/clock", AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	firstStart := testBase
	retryStart := testBase.Add(-250 * time.Millisecond)
	for _, run := range []model.Run{
		{
			ID: "run_clock_first", TaskID: taskID, Attempt: 1, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunEnded, StartedAt: firstStart, LastActivityAt: firstStart,
		},
		{
			ID: "run_clock_retry", TaskID: taskID, Attempt: 2, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunRunning, StartedAt: retryStart, LastActivityAt: retryStart,
		},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", run.ID, err)
		}
	}
	latest, err := st.LatestRun(ctx, taskID)
	if err != nil {
		t.Fatalf("LatestRun: %v", err)
	}
	if latest == nil || latest.ID != "run_clock_retry" {
		t.Fatalf("LatestRun = %+v, want run_clock_retry", latest)
	}

	for _, msg := range []model.Message{
		{RunID: "run_clock_first", Role: model.RoleAssistant, Kind: model.KindText, Content: "stalewordclock", CreatedAt: firstStart},
		{RunID: "run_clock_retry", Role: model.RoleAssistant, Kind: model.KindText, Content: "currentwordclock", CreatedAt: retryStart},
	} {
		if _, err := st.AppendMessage(ctx, msg); err != nil {
			t.Fatalf("AppendMessage(%s): %v", msg.RunID, err)
		}
	}
	hits, err := st.Search(ctx, "", "currentwordclock", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits.Messages) != 1 || hits.Messages[0].RunID != "run_clock_retry" {
		t.Fatalf("search hits = %+v, want the retry's message", hits.Messages)
	}
	if hits, err = st.Search(ctx, "", "stalewordclock", 10); err != nil || len(hits.Messages) != 0 {
		t.Fatalf("stale search hits = %+v, %v; want none", hits.Messages, err)
	}
}

// The branch and pull request listings take the first row per task as its
// latest run, so a retry whose started_at stepped back behind the run it
// replaced must still come first, and the task still sorts by its newest
// start.
func TestBranchAndPullRequestRunsFollowAttemptWhenClockStepsBack(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Clock", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for _, id := range []string{"tsk_clock_new", "tsk_clock_old"} {
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: project.ID, Title: id, Prompt: "prompt",
			RepoPath: "/repo/clock", AgentKind: "claude", Status: model.TaskReview,
			CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	const pr = "https://github.com/acme/clock/pull/7"
	for _, run := range []model.Run{
		// An older task between the two attempts' clocks must not split them.
		{ID: "run_old_1", TaskID: "tsk_clock_old", Attempt: 1, StartedAt: testBase.Add(-100 * time.Millisecond),
			Status: model.RunEnded, Branch: "platform/old", PRURL: pr},
		{ID: "run_new_1", TaskID: "tsk_clock_new", Attempt: 1, StartedAt: testBase,
			Status: model.RunEnded, Branch: "platform/new", PRURL: pr},
		{ID: "run_new_2", TaskID: "tsk_clock_new", Attempt: 2, StartedAt: testBase.Add(-250 * time.Millisecond),
			Status: model.RunRunning, Branch: "platform/new", PRURL: pr},
	} {
		run.HerdrSession, run.AgentKind, run.LastActivityAt = "s", "claude", run.StartedAt
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", run.ID, err)
		}
	}
	want := []string{"run_new_2", "run_new_1", "run_old_1"}
	branchRuns, err := st.ListBranchRuns(ctx, project.ID)
	if err != nil {
		t.Fatalf("ListBranchRuns: %v", err)
	}
	prRuns, err := st.ListPullRequestRuns(ctx, project.ID)
	if err != nil {
		t.Fatalf("ListPullRequestRuns: %v", err)
	}
	for name, rows := range map[string][]BranchRun{"ListBranchRuns": branchRuns, "ListPullRequestRuns": prRuns} {
		got := make([]string, 0, len(rows))
		for _, r := range rows {
			got = append(got, r.Run.ID)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
}
