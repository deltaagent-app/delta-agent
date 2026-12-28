package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func TestRubricContextAndTaskSnapshot(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()

	rubric, err := o.CreateRubric(ctx, "", RubricInput{
		Name:        strp("Release ready"),
		Description: strp("Ship checklist"),
		Criteria:    &[]string{"Tests pass", "Docs updated"},
	})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	profile := createTestProfile(t, o, "Shipper", "Release engineer", "Be careful.", nil)
	setAgent(t, o, profile.ID, func(p *model.AgentProfile) { p.RubricID = rubric.ID })

	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{kept: keptOf(t, o, profile.ID)}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if !strings.Contains(text, "## Definition of done") ||
		!strings.Contains(text, "- [ ] Tests pass") ||
		!strings.Contains(text, "- [ ] Docs updated") {
		t.Fatalf("rubric section missing: %q", text)
	}
	if !strings.Contains(text, "## Learning capture") || !strings.Contains(text, "delta-agent:learnings") {
		t.Fatalf("learning capture instruction missing: %q", text)
	}

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "ship it", kept: keptOf(t, o, profile.ID), RepoPath: repo,
		AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.RubricID != rubric.ID || len(task.Rubric) != 2 || task.Rubric[1] != "Docs updated" {
		t.Fatalf("task rubric snapshot = %+v", task.Task)
	}

	// An explicit request rubric wins over the kept one.
	other, err := o.CreateRubric(ctx, "", RubricInput{
		Name: strp("Hotfix"), Criteria: &[]string{"Rollback plan exists"},
	})
	if err != nil {
		t.Fatalf("CreateRubric other: %v", err)
	}
	explicit, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "hotfix", kept: keptOf(t, o, profile.ID), RepoPath: repo,
		AgentKind: "claude", Autostart: boolp(false), RubricID: other.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask explicit: %v", err)
	}
	if explicit.RubricID != other.ID || len(explicit.Rubric) != 1 ||
		explicit.Rubric[0] != "Rollback plan exists" {
		t.Fatalf("explicit rubric = %+v", explicit.Task)
	}
}

func TestMarkDoneRubricGateAndForce(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	task := model.Task{
		ID: "tsk_gate", Title: "Gate", Prompt: "do it", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskQueued, AutoStart: false,
		RubricID: "rbc_snapshot", Rubric: []string{"Tests pass", "Docs updated"},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if _, err := o.MarkDone(ctx, task.ID); !errors.Is(err, ErrRubricIncomplete) {
		t.Fatalf("MarkDone with open criteria = %v, want ErrRubricIncomplete", err)
	}
	if got, err := o.GetTask(ctx, task.ID); err != nil || got.Status != model.TaskQueued {
		t.Fatalf("task changed after refusal: %+v, %v", got, err)
	}

	view, err := o.SetRubricCheck(ctx, task.ID, RubricCheckInput{
		Position: 0, State: model.RubricStatePass, Note: "go test ./...",
	})
	if err != nil {
		t.Fatalf("SetRubricCheck: %v", err)
	}
	if len(view.RubricChecks) != 1 || view.RubricChecks[0].State != model.RubricStatePass ||
		view.RubricChecks[0].Note != "go test ./..." {
		t.Fatalf("task checks = %+v", view.RubricChecks)
	}
	if _, err := o.MarkDone(ctx, task.ID); !errors.Is(err, ErrRubricIncomplete) {
		t.Fatalf("MarkDone with one open criterion = %v, want ErrRubricIncomplete", err)
	}

	done, err := o.MarkDoneWithOptions(ctx, task.ID, MarkDoneOptions{Force: true})
	if err != nil {
		t.Fatalf("MarkDoneWithOptions force: %v", err)
	}
	if done.Status != model.TaskDone {
		t.Fatalf("forced done status = %s", done.Status)
	}
	if _, err := o.SetRubricCheck(ctx, task.ID, RubricCheckInput{Position: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("check after done = %v, want conflict", err)
	}

	if _, err := o.SetRubricCheck(ctx, task.ID, RubricCheckInput{Position: 9}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("out-of-range check = %v, want ErrInvalid", err)
	}
}

func TestMarkDoneWithAllCriteriaConfirmed(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	task := model.Task{
		ID: "tsk_pass", Title: "Pass", Prompt: "do it", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskQueued,
		RubricID: "rbc", Rubric: []string{"First", "Second"},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := o.SetRubricCheck(ctx, task.ID, RubricCheckInput{Position: i}); err != nil {
			t.Fatalf("SetRubricCheck %d: %v", i, err)
		}
	}
	done, err := o.MarkDone(ctx, task.ID)
	if err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	if done.Status != model.TaskDone {
		t.Fatalf("status = %s", done.Status)
	}
}

func TestCaptureLearningsAcceptAndDismiss(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	profile := createTestProfile(t, o, "Learner", "Backend engineer", "", nil)
	task := model.Task{
		ID: "tsk_learn", Title: "Learn", Prompt: "do it", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview, ProfileID: profile.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	message := "Done. One thing to keep.\n" +
		"```delta-agent:learnings\n" +
		`{"memories":[{"content":"Always run the race detector","category":"convention","importance":5,"when_to_use":"touching concurrency"}],"skills":[{"name":"Check a flaky test","description":"Reproduce and isolate","when_to_use":"tests flake","instructions":"Run ten times, then isolate shared state.","tags":["testing"]}]}` +
		"\n```"
	o.captureLearnings(ctx, task.ID, "run_learn", message)
	o.captureLearnings(ctx, task.ID, "run_learn", message)

	proposed, err := o.TaskLearnings(ctx, task.ID, model.LearningStatusProposed)
	if err != nil {
		t.Fatalf("TaskLearnings: %v", err)
	}
	if len(proposed) != 2 {
		t.Fatalf("proposed = %+v", proposed)
	}
	var memoryProposal, skillProposal *model.Learning
	for i := range proposed {
		switch proposed[i].Kind {
		case model.LearningKindMemory:
			memoryProposal = &proposed[i]
		case model.LearningKindSkill:
			skillProposal = &proposed[i]
		}
	}
	if memoryProposal == nil || skillProposal == nil {
		t.Fatalf("missing kind: %+v", proposed)
	}
	if memoryProposal.ProfileID != profile.ID || memoryProposal.Importance != 5 {
		t.Fatalf("memory proposal = %+v", memoryProposal)
	}
	if d, err := o.Dashboard(ctx, ""); err != nil {
		t.Fatalf("Dashboard: %v", err)
	} else if d.ProposedLearnings != 2 {
		t.Fatalf("dashboard proposals = %d, want 2", d.ProposedLearnings)
	}

	// The agent it was learned by takes no more memories, so the person says
	// where this one goes; until then the proposal waits.
	if _, err := o.AcceptLearning(ctx, memoryProposal.ID, AcceptLearningInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accept without a scope = %v, want ErrInvalid", err)
	}
	if _, err := o.AcceptLearning(ctx, memoryProposal.ID, AcceptLearningInput{Scope: "profile"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accept for the agent = %v, want ErrInvalid", err)
	}
	if l, err := st.GetLearning(ctx, memoryProposal.ID); err != nil || l.Status != model.LearningStatusProposed {
		t.Fatalf("proposal after refusals = %+v, %v", l, err)
	}
	result, err := o.AcceptLearning(ctx, memoryProposal.ID, AcceptLearningInput{Scope: "repo"})
	if err != nil {
		t.Fatalf("AcceptLearning memory: %v", err)
	}
	if result.Memory == nil || result.Memory.Source != model.MemorySourceLearned ||
		result.Memory.Scope != model.MemoryScopeRepo || result.Memory.ProfileID != "" ||
		result.Memory.RepoPath != task.RepoPath {
		t.Fatalf("accepted memory = %+v", result.Memory)
	}
	if result.Learning.Status != model.LearningStatusAccepted ||
		result.Learning.AcceptedID != result.Memory.ID {
		t.Fatalf("accepted row = %+v", result.Learning)
	}

	skillResult, err := o.AcceptLearning(ctx, skillProposal.ID, AcceptLearningInput{})
	if err != nil {
		t.Fatalf("AcceptLearning skill: %v", err)
	}
	if skillResult.Skill == nil || skillResult.Skill.Name != "Check a flaky test" ||
		len(skillResult.Skill.Tags) != 1 {
		t.Fatalf("accepted skill = %+v", skillResult.Skill)
	}
	if _, err := o.AcceptLearning(ctx, memoryProposal.ID, AcceptLearningInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("re-accept = %v, want conflict", err)
	}

	manualSkill := createTestSkill(t, o, "Manual method", "", "run the manual steps", nil)
	linkProposal := model.Learning{
		TaskID: task.ID, RunID: "run_learn", ProfileID: profile.ID,
		Kind: model.LearningKindSkill, Title: "Manual method",
		Content: "run the manual steps", Fingerprint: "fp-link",
	}
	linked, isNew, err := st.CreateLearning(ctx, linkProposal)
	if err != nil || !isNew {
		t.Fatalf("CreateLearning link target = %+v, %v", linked, err)
	}
	linkResult, err := o.AcceptLearning(ctx, linked.ID, AcceptLearningInput{SkillID: manualSkill.ID})
	if err != nil {
		t.Fatalf("AcceptLearning linked skill: %v", err)
	}
	if linkResult.Skill == nil || linkResult.Skill.ID != manualSkill.ID {
		t.Fatalf("linked skill = %+v", linkResult.Skill)
	}
	// Skills go to the project's library; the archived agent stays as it was.
	if agent := storedAgent(t, o, profile.ID); len(agent.SkillIDs) != 0 {
		t.Fatalf("archived agent got skills: %+v", agent.SkillIDs)
	}

	extra := model.Learning{
		TaskID: task.ID, RunID: "run_learn", ProfileID: profile.ID,
		Kind: model.LearningKindMemory, Content: "Dismiss me", Fingerprint: "fp-dismiss",
	}
	dismissed, isNew, err := st.CreateLearning(ctx, extra)
	if err != nil || !isNew {
		t.Fatalf("CreateLearning dismiss target = %+v, %v", dismissed, err)
	}
	if _, err := o.DismissLearning(ctx, dismissed.ID); err != nil {
		t.Fatalf("DismissLearning: %v", err)
	}
	if _, err := o.AcceptLearning(ctx, dismissed.ID, AcceptLearningInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept dismissed = %v, want conflict", err)
	}
}

func TestLearningsDisabledByConfig(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Learnings = boolp(false)
	})
	profile := createTestProfile(t, o, "Quiet", "", "", nil)
	_, text, err := o.resolveTaskContext(context.Background(), CreateTaskInput{
		kept: keptOf(t, o, profile.ID),
	}, t.TempDir(), "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if strings.Contains(text, "## Learning capture") {
		t.Fatalf("learning capture present while disabled: %q", text)
	}
}

func TestLearnedSkillCarriesGroup(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Groups", t.TempDir())
	if _, err := o.CreateSkill(ctx, project.ID, SkillInput{
		Name: strp("Cut a release"), Instructions: strp("Tag and publish."), Group: strp("Release work"),
	}); err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	profile := testAgent(t, o, project.ID, model.AgentProfile{Name: "Grouper", AgentKind: "claude"})

	// The learning section lists the project's own groups, not the groups
	// only the seeded platform guides use.
	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{
		ProjectID: project.ID, kept: keptOf(t, o, profile.ID),
	}, project.Path, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if !strings.Contains(text, "This project's groups: Release work.") {
		t.Fatalf("learning section does not list the project's groups: %q", text)
	}
	if strings.Contains(text, "groups: Artifacts") || strings.Contains(text, ", Delta Agent") {
		t.Fatalf("learning section lists the built-in groups: %q", text)
	}

	now := time.Now().UTC()
	task := model.Task{
		ID: "tsk_group", Title: "Group", Prompt: "do it", RepoPath: project.Path,
		ProjectID: project.ID, AgentKind: "claude", Status: model.TaskReview,
		ProfileID: profile.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	message := "```delta-agent:learnings\n" +
		`{"skills":[` +
		`{"name":"Bump the changelog","instructions":"Add the entry, then tag.","group":"release  WORK"},` +
		`{"name":"Rotate a key","instructions":"Rotate, then revoke the old one.","group":"Security"},` +
		`{"name":"Plain method","instructions":"Do the plain steps."}]}` +
		"\n```"
	o.captureLearnings(ctx, task.ID, "run_group", message)
	proposed, err := o.TaskLearnings(ctx, task.ID, model.LearningStatusProposed)
	if err != nil {
		t.Fatalf("TaskLearnings: %v", err)
	}
	byTitle := map[string]model.Learning{}
	for _, l := range proposed {
		byTitle[l.Title] = l
	}
	if got := byTitle["Bump the changelog"].Group; got != "release WORK" {
		t.Fatalf("stored proposal group = %q", got)
	}

	// A case-insensitive match joins the existing group's spelling.
	res, err := o.AcceptLearning(ctx, byTitle["Bump the changelog"].ID, AcceptLearningInput{})
	if err != nil {
		t.Fatalf("accept grouped: %v", err)
	}
	if res.Skill.Group != "Release work" {
		t.Fatalf("accepted group = %q, want Release work", res.Skill.Group)
	}
	// The human's choice overrides the proposal; "" files it ungrouped.
	res, err = o.AcceptLearning(ctx, byTitle["Rotate a key"].ID, AcceptLearningInput{Group: strp("")})
	if err != nil {
		t.Fatalf("accept override: %v", err)
	}
	if res.Skill.Group != "" {
		t.Fatalf("overridden group = %q, want ungrouped", res.Skill.Group)
	}
	if _, err := o.AcceptLearning(ctx, byTitle["Plain method"].ID, AcceptLearningInput{
		Group: strp(strings.Repeat("g", 65)),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accept with a long group = %v, want invalid", err)
	}
	res, err = o.AcceptLearning(ctx, byTitle["Plain method"].ID, AcceptLearningInput{Group: strp(" New  group ")})
	if err != nil {
		t.Fatalf("accept new group: %v", err)
	}
	if res.Skill.Group != "New group" {
		t.Fatalf("new group = %q", res.Skill.Group)
	}
}
