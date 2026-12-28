package orchestrator

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

func TestAccountProjectRole(t *testing.T) {
	grants := []model.ProjectGrant{{ProjectID: "prj_a", Role: "operator"}, {ProjectID: "prj_b", Role: "viewer"}}
	for _, c := range []struct {
		name    string
		user    model.User
		project string
		role    string
		ok      bool
	}{
		{"every project", model.User{Role: "operator", AllProjects: true}, "prj_z", "operator", true},
		{"an admin, whatever the flag", model.User{Role: "admin"}, "prj_z", "admin", true},
		{"granted", model.User{Role: "operator", Projects: grants}, "prj_a", "operator", true},
		{"granted less", model.User{Role: "operator", Projects: grants}, "prj_b", "viewer", true},
		{"capped by the account", model.User{Role: "viewer", Projects: grants}, "prj_a", "viewer", true},
		{"not granted", model.User{Role: "operator", Projects: grants}, "prj_z", "", false},
		{"unfiled", model.User{Role: "operator", Projects: grants}, "", "", false},
	} {
		role, ok := AccountProjectRole(c.user, c.project)
		if role != c.role || ok != c.ok {
			t.Errorf("%s: role %q, %v; want %q, %v", c.name, role, ok, c.role, c.ok)
		}
	}
}

// A person limited to some projects is neither alerted about nor waited on
// by the work of another.
func TestLimitedPersonHearsOnlyTheirProjects(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	_, bob := twoPeople(t, o)
	atlas := createTestProject(t, o, "Atlas", t.TempDir())
	borealis := createTestProject(t, o, "Borealis", t.TempDir())

	tasks := map[string]*model.Task{}
	for _, p := range []*model.Project{atlas, borealis} {
		id := "tsk_" + p.Name
		task := model.Task{
			ID: id, Title: "Task in " + p.Name, Prompt: "do it", RepoPath: p.Path, ProjectID: p.ID,
			AgentKind: "claude", Status: model.TaskReview,
		}
		if err := o.st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := o.st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		tasks[p.ID] = &task
		bobCtx := model.WithActor(ctx, model.Actor{ID: bob.UserID, Name: "bob"})
		if _, err := o.CreateIssue(bobCtx, p.ID, IssueInput{Title: strp("Bob's issue in " + p.Name), Assignee: strp("me"), Status: issueStatusp(model.IssueTodo)}); err != nil {
			t.Fatal(err)
		}
	}
	waiting := func() (tasks, issues []string) {
		t.Helper()
		w, err := o.WaitingOn(ctx, bob, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, wt := range w.Review {
			tasks = append(tasks, wt.TaskID)
		}
		for _, wi := range w.Issues {
			issues = append(issues, wi.Title)
		}
		sort.Strings(tasks)
		sort.Strings(issues)
		return tasks, issues
	}
	reaches := func(projectID string) bool {
		t.Helper()
		person, err := o.accountPerson(ctx, bob)
		if err != nil {
			t.Fatal(err)
		}
		return o.audienceFor(ctx, config.WebhookEventReview, tasks[projectID]).reaches(person)
	}

	// With every project, Bob waits on both unowned reviews and both issues.
	if got, issues := waiting(); len(got) != 2 || len(issues) != 2 {
		t.Fatalf("bob with every project waits on %v, %v", got, issues)
	}
	if !reaches(atlas.ID) || !reaches(borealis.ID) {
		t.Fatal("bob with every project should hear about both reviews")
	}

	no := false
	grants := []model.ProjectGrant{{ProjectID: atlas.ID, Role: userauth.RoleOperator}}
	if _, err := o.UpdateUser(ctx, bob.UserID, UpdateUserInput{AllProjects: &no, Projects: &grants}); err != nil {
		t.Fatal(err)
	}
	if got, issues := waiting(); len(got) != 1 || got[0] != "tsk_Atlas" || len(issues) != 1 || issues[0] != "Bob's issue in Atlas" {
		t.Fatalf("bob limited to Atlas waits on %v, %v", got, issues)
	}
	if !reaches(atlas.ID) || reaches(borealis.ID) {
		t.Fatal("bob limited to Atlas should hear about Atlas only")
	}
	// Even an event every person hears (not a task's own transition) stays
	// in its project.
	person, _ := o.accountPerson(ctx, bob)
	if o.audienceFor(ctx, "secret_request", tasks[borealis.ID]).reaches(person) {
		t.Fatal("a Borealis event reached bob")
	}
	if !o.audienceFor(ctx, "pause", &model.Task{Title: "Paused"}).reaches(person) {
		t.Fatal("an instance-wide event should reach bob")
	}
	if o.audienceFor(ctx, "pause", &model.Task{Title: "Paused", ProjectID: borealis.ID}).reaches(person) {
		t.Fatal("Borealis's pause reached bob")
	}
}

// `delta-agent user` limits an account in the database beside the server: once
// the cached accounts are older than sessionCacheTTL, the waiting list and
// the person's devices follow it.
func TestLimitMadeBesideTheServerIsFollowed(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	_, bob := twoPeople(t, o)
	subscribeAs(t, o, bob, ps.srv.URL+"/push/bob")
	atlas := createTestProject(t, o, "Atlas", t.TempDir())
	if err := o.st.CreateTask(ctx, model.Task{
		ID: "tsk_atlas", Title: "Atlas work", Prompt: "do it", RepoPath: atlas.Path, ProjectID: atlas.ID,
		AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_atlas", TaskID: "tsk_atlas", Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	waits := func() int {
		t.Helper()
		w, err := o.WaitingOn(ctx, bob, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(w.Review)
	}
	age := func() {
		o.push.mu.Lock()
		o.push.peopleAt = time.Now().Add(-sessionCacheTTL)
		o.push.mu.Unlock()
	}
	if waits() != 1 {
		t.Fatal("bob with every project should wait on the review")
	}
	o.notifyWebhook("tsk_atlas", "run_atlas", "Atlas work", model.TaskReview, "")
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/bob"}) {
		t.Fatalf("the review reached %v", got)
	}

	no := false
	if _, err := o.st.UpdateUser(ctx, bob.UserID, store.UserChange{AllProjects: &no}); err != nil {
		t.Fatal(err)
	}
	age()
	o.notifyWebhook("tsk_atlas", "run_atlas", "Atlas work", model.TaskFailed, "boom")
	ps.none(t)
	if waits() != 0 {
		t.Fatal("bob limited to no project still waits on Atlas's review")
	}

	// The waiting list notices on its own too.
	yes := true
	if _, err := o.st.UpdateUser(ctx, bob.UserID, store.UserChange{AllProjects: &yes}); err != nil {
		t.Fatal(err)
	}
	age()
	if waits() != 1 {
		t.Fatal("bob with every project again should wait on the review")
	}
}
