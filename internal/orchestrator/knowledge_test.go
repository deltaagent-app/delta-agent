package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func strp(s string) *string { return &s }

func boolp(v bool) *bool { return &v }

func int64p(v int64) *int64 { return &v }

func createTestProfile(t *testing.T, o *Orchestrator, name, role, instructions string, skillIDs *[]string) *model.AgentProfile {
	t.Helper()
	var skills []string
	if skillIDs != nil {
		skills = *skillIDs
	}
	return testAgent(t, o, "", model.AgentProfile{
		Name: name, Role: role, Instructions: instructions, AgentKind: "claude",
	}, skills...)
}

func createTestSkill(t *testing.T, o *Orchestrator, name, when, instructions string, tags []string) *model.Skill {
	t.Helper()
	skill, err := o.CreateSkill(context.Background(), "", SkillInput{
		Name: strp(name), WhenToUse: strp(when), Instructions: strp(instructions),
		Tags: &tags,
	})
	if err != nil {
		t.Fatalf("CreateSkill %s: %v", name, err)
	}
	return skill
}

func createTestMemory(t *testing.T, o *Orchestrator, m model.Memory) *model.Memory {
	t.Helper()
	in := MemoryInput{
		Content: strp(m.Content), Importance: &m.Importance, Scope: &m.Scope,
		Pinned: &m.Pinned,
	}
	if m.Category != "" {
		in.Category = strp(m.Category)
	}
	if m.Tags != nil {
		in.Tags = &m.Tags
	}
	if m.WhenToUse != "" {
		in.WhenToUse = strp(m.WhenToUse)
	}
	if m.ProfileID != "" {
		in.ProfileID = strp(m.ProfileID)
	}
	if m.RepoPath != "" {
		in.RepoPath = strp(m.RepoPath)
	}
	created, err := o.CreateMemory(context.Background(), "", in)
	if err != nil {
		t.Fatalf("CreateMemory %q: %v", m.Content, err)
	}
	return created
}

func TestResolveTaskContextProfileAndSkills(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()

	one := createTestSkill(t, o, "Skill One", "when one", "step one", []string{"go"})
	two := createTestSkill(t, o, "Skill Two", "when two", "step two", nil)
	attached := createTestSkill(t, o, "Attached Skill", "when attached", "step attached", nil)
	profile := createTestProfile(t, o, "Ops", "Backend engineer", "Keep it simple.", &[]string{attached.ID})

	gotProfile, text, err := o.resolveTaskContext(ctx, CreateTaskInput{
		kept:     keptOf(t, o, profile.ID),
		SkillIDs: []string{two.ID, one.ID, attached.ID},
	}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if gotProfile == nil || gotProfile.Name != "Ops" || gotProfile.ID != "" {
		t.Fatalf("kept settings = %+v", gotProfile)
	}
	if !strings.HasPrefix(text, "## Agent role\nYou are Ops, Backend engineer.") {
		t.Fatalf("context prefix = %q", text)
	}
	if !strings.Contains(text, "Keep it simple.") {
		t.Fatalf("context missing instructions: %q", text)
	}
	if strings.Contains(text, "## Memories") {
		t.Fatalf("context has an empty memories section: %q", text)
	}
	if !strings.Contains(text, "When to use: when one") ||
		!strings.Contains(text, "Tags: go") || !strings.Contains(text, "step one") {
		t.Fatalf("skill rendering = %q", text)
	}
	iTwo := strings.Index(text, "### Skill Two")
	iOne := strings.Index(text, "### Skill One")
	iAttached := strings.Index(text, "### Attached Skill")
	if iTwo < 0 || iOne < 0 || iAttached < 0 {
		t.Fatalf("skill headings missing: %q", text)
	}
	if !(iTwo < iOne && iOne < iAttached) {
		t.Fatalf("skill order = %d, %d, %d; want explicit order then attached", iTwo, iOne, iAttached)
	}
	if strings.Count(text, "### Attached Skill") != 1 {
		t.Fatalf("attached skill was duplicated: %q", text)
	}

	// Without explicit skill ids the profile's attached skill is still used.
	_, text, err = o.resolveTaskContext(ctx, CreateTaskInput{kept: keptOf(t, o, profile.ID)}, repo, "claude")
	if err != nil {
		t.Fatalf("resolve attached only: %v", err)
	}
	if strings.Contains(text, "### Skill One") || !strings.Contains(text, "### Attached Skill") {
		t.Fatalf("attached-only context = %q", text)
	}
}

func TestResolveTaskContextMemoryOrderAndScoping(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	otherRepo := t.TempDir()
	profile := createTestProfile(t, o, "Memory agent", "Reviewer", "", nil)

	createTestMemory(t, o, model.Memory{
		Content: "Global pinned", Importance: 1, Pinned: true,
		Scope: model.MemoryScopeGlobal,
	})
	createTestMemory(t, o, model.Memory{
		Content: "Global high", Category: "architecture", Importance: 4,
		Scope: model.MemoryScopeGlobal,
	})
	low := createTestMemory(t, o, model.Memory{
		Content: "Global low", Importance: 2, Scope: model.MemoryScopeGlobal,
	})
	agentMemory(t, o, profile, model.Memory{Content: "Profile note", Category: "preference", Importance: 3})
	createTestMemory(t, o, model.Memory{
		Content: "Repo convention", Category: "convention", Importance: 3,
		Scope: model.MemoryScopeRepo, RepoPath: repo,
	})
	otherMemory := createTestMemory(t, o, model.Memory{
		Content: "Other repo note", Importance: 5,
		Scope: model.MemoryScopeRepo, RepoPath: otherRepo,
	})

	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{
		kept:      keptOf(t, o, profile.ID),
		MemoryIDs: []string{low.ID},
	}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if !strings.Contains(text, "## Memories") {
		t.Fatalf("memories section missing: %q", text)
	}
	order := []string{
		"- [project] Global low",
		"- [project] Global pinned",
		"- [architecture] Global high",
		"- [preference] Profile note",
		"- [convention] Repo convention",
	}
	last := -1
	for _, needle := range order {
		idx := strings.Index(text, needle)
		if idx < 0 {
			t.Fatalf("memory %q missing from %q", needle, text)
		}
		if idx <= last {
			t.Fatalf("memory %q is out of order in %q", needle, text)
		}
		last = idx
	}
	if strings.Count(text, "- [project] Global low") != 1 {
		t.Fatalf("explicit memory duplicated: %q", text)
	}
	if strings.Contains(text, otherMemory.Content) {
		t.Fatalf("memory for another repo leaked in: %q", text)
	}

	// Even without a profile, explicit/global/repo memories apply.
	_, text, err = o.resolveTaskContext(ctx, CreateTaskInput{MemoryIDs: []string{low.ID}}, repo, "claude")
	if err != nil {
		t.Fatalf("resolve without profile: %v", err)
	}
	if strings.Contains(text, "- [preference] Profile note") {
		t.Fatalf("profile memory leaked without a profile: %q", text)
	}
	if !strings.Contains(text, "- [convention] Repo convention") {
		t.Fatalf("repo memory missing without a profile: %q", text)
	}
}

func TestResolveTaskContextArchivedAndUnknownIDs(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()

	skill := createTestSkill(t, o, "Temporary skill", "", "instructions", nil)
	profile := createTestProfile(t, o, "Scoped", "", "", &[]string{skill.ID})
	if _, err := o.UpdateSkill(ctx, skill.ID, SkillInput{Archived: boolp(true)}); err != nil {
		t.Fatalf("archive skill: %v", err)
	}
	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{kept: keptOf(t, o, profile.ID)}, repo, "claude")
	if err != nil {
		t.Fatalf("resolve with archived attached skill: %v", err)
	}
	if strings.Contains(text, "## Skills") {
		t.Fatalf("archived attached skill was rendered: %q", text)
	}

	memory := createTestMemory(t, o, model.Memory{
		Content: "Retired pinned fact", Importance: 5, Pinned: true,
		Scope: model.MemoryScopeGlobal,
	})
	if _, err := o.UpdateMemory(ctx, memory.ID, MemoryInput{Archived: boolp(true)}); err != nil {
		t.Fatalf("archive memory: %v", err)
	}
	_, text, err = o.resolveTaskContext(ctx, CreateTaskInput{}, repo, "claude")
	if err != nil {
		t.Fatalf("resolve with archived memory: %v", err)
	}
	if strings.Contains(text, "Retired pinned fact") {
		t.Fatalf("archived memory was rendered: %q", text)
	}

	if _, _, err := o.resolveTaskContext(ctx, CreateTaskInput{SkillIDs: []string{skill.ID}}, repo, "claude"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("explicit archived skill = %v, want ErrInvalid", err)
	}
	if _, _, err := o.resolveTaskContext(ctx, CreateTaskInput{MemoryIDs: []string{memory.ID}}, repo, "claude"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("explicit archived memory = %v, want ErrInvalid", err)
	}
	if _, _, err := o.resolveTaskContext(ctx, CreateTaskInput{SkillIDs: []string{"skl_missing"}}, repo, "claude"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown skill = %v, want ErrInvalid", err)
	}
	if _, _, err := o.resolveTaskContext(ctx, CreateTaskInput{MemoryIDs: []string{"mem_missing"}}, repo, "claude"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown memory = %v, want ErrInvalid", err)
	}

	// New work never starts with a named agent, whoever asks.
	for _, id := range []string{profile.ID, "prf_missing"} {
		if _, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "x", RepoPath: repo, AgentKind: "claude", ProfileID: id,
		}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "named agents were archived") {
			t.Fatalf("CreateTask with agent %s = %v, want a refusal", id, err)
		}
	}
}

func TestTaskContextTrimIsUTF8Safe(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()

	huge := createTestSkill(t, o, "Huge skill", "always", strings.Repeat("é", 20000), nil)
	profile := createTestProfile(t, o, "Truncator", "Writer", "", &[]string{huge.ID})
	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{kept: keptOf(t, o, profile.ID)}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if len(text) > maxTaskContextBytes {
		t.Fatalf("context length = %d, want <= %d", len(text), maxTaskContextBytes)
	}
	// The agent's oversized skills are cut short; the replies guide gives
	// way first (it is Delta Agent's, not the agent's), and the learning
	// capture after the skills stays whole.
	if want := (contextTrim{leftOut: []string{"Replies"}, skillsCut: true}).marker(); !strings.HasSuffix(text, want) {
		t.Fatalf("missing trim marker %q at the end: %q", want, text[max(0, len(text)-120):])
	}
	if !strings.Contains(text, "## Learning capture") || !strings.Contains(text, "omit the block when there is nothing worth keeping.") {
		t.Fatalf("learning capture was cut: %q", text[max(0, len(text)-400):])
	}
	if !utf8.ValidString(text) {
		t.Fatal("truncated context is not valid UTF-8")
	}
	if !strings.HasPrefix(text, "## Agent role") {
		t.Fatalf("prefix lost: %q", text[:40])
	}
}

func TestTaskDeliveryPrompt(t *testing.T) {
	task := model.Task{Prompt: "brief", Context: "## Agent role\nYou are Ops."}
	want := "## Agent role\nYou are Ops.\n\n---\n\n## Task\nbrief"
	if got := taskDeliveryPrompt(task); got != want {
		t.Fatalf("taskDeliveryPrompt = %q, want %q", got, want)
	}
	if got := composeDelivery(task.Context, task.Prompt); got != want {
		t.Fatalf("composeDelivery = %q, want %q", got, want)
	}
	if got := taskDeliveryPrompt(model.Task{Prompt: "plain"}); got != "plain" {
		t.Fatalf("plain delivery = %q", got)
	}
	if got := taskDeliveryPrompt(model.Task{Prompt: "plain", Context: "   "}); got != "plain" {
		t.Fatalf("blank context delivery = %q", got)
	}
}

func TestCreateTaskKeptSettingsAndPrecedence(t *testing.T) {
	installFakeAgent(t, "codex")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = t.TempDir()
	})
	ctx := context.Background()
	// A worktree needs a git checkout, so the folders that expect one are.
	repoA, repoB, repoC := newGitRepo(t), t.TempDir(), newGitRepo(t)

	profile := createTestProfile(t, o, "Fleet agent", "Backend engineer", "Prefer small diffs.", nil)
	setAgent(t, o, profile.ID, func(p *model.AgentProfile) {
		p.RepoPath, p.AgentKind, p.Worktree = repoA, "codex", true
	})
	createTestMemory(t, o, model.Memory{
		Content: "Repo A convention", Category: "convention", Importance: 3,
		Scope: model.MemoryScopeRepo, RepoPath: repoA,
	})
	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Template"), Prompt: strp("template prompt"),
		RepoPath: strp(repoB), AgentKind: strp("claude"), Worktree: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}

	// Profile defaults only.
	created, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "profile brief", Autostart: boolp(false), kept: keptOf(t, o, profile.ID),
	})
	if err != nil {
		t.Fatalf("CreateTask profile: %v", err)
	}
	if created.RepoPath != repoA || created.AgentKind != "codex" || !created.Worktree {
		t.Fatalf("profile defaults = %+v", created.Task)
	}
	if created.ProfileID != "" || created.Profile != nil || created.ContextInputs == nil ||
		created.ContextInputs.Kept == nil || created.ContextInputs.Kept.Name != "Fleet agent" {
		t.Fatalf("kept settings = %+v", created)
	}
	if created.Prompt != "profile brief" || !strings.Contains(created.Context, "You are Fleet agent") {
		t.Fatalf("prompt/context = %q / %q", created.Prompt, created.Context)
	}
	if !strings.Contains(created.Context, "Repo A convention") {
		t.Fatalf("profile default repo memory missing from context: %q", created.Context)
	}
	stored, err := st.GetTask(ctx, created.ID)
	if err != nil || stored.Context != created.Context || stored.ContextInputs == nil || stored.ContextInputs.Kept == nil {
		t.Fatalf("stored task = %+v, %v", stored, err)
	}

	// Template beats profile defaults (and a template-only task still works).
	fromTemplate, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "template brief", Autostart: boolp(false),
		kept: keptOf(t, o, profile.ID), TemplateID: tpl.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask template+profile: %v", err)
	}
	if fromTemplate.RepoPath != repoB || fromTemplate.AgentKind != "claude" || fromTemplate.Worktree {
		t.Fatalf("template precedence = %+v", fromTemplate.Task)
	}
	if !strings.Contains(fromTemplate.Context, "You are Fleet agent") {
		t.Fatalf("template task lost profile context: %+v", fromTemplate)
	}

	// Explicit request fields beat template and profile.
	explicit, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "explicit brief", RepoPath: repoC, AgentKind: "claude",
		Worktree: boolp(true), Autostart: boolp(false),
		kept: keptOf(t, o, profile.ID), TemplateID: tpl.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask explicit: %v", err)
	}
	if explicit.RepoPath != repoC || explicit.AgentKind != "claude" || !explicit.Worktree {
		t.Fatalf("explicit precedence = %+v", explicit.Task)
	}

	// Configuration default applies when no profile/template/explicit value.
	plain, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "plain brief", RepoPath: repoC, Autostart: boolp(false),
		ScheduleID: "sch_reserved",
	})
	if err != nil {
		t.Fatalf("CreateTask plain: %v", err)
	}
	if plain.ScheduleID != "sch_reserved" {
		t.Fatalf("schedule id = %q, want sch_reserved", plain.ScheduleID)
	}
	if plain.ProfileID != "" || plain.Profile != nil || plain.Context != renderRepliesGuide() {
		t.Fatalf("plain task gained profile context: %+v", plain)
	}
	if !plain.Worktree {
		t.Fatalf("global worktree default not applied: %+v", plain.Task)
	}

	// Explicit ids still compose a context without a profile.
	skill := createTestSkill(t, o, "Solo skill", "", "solo instructions", nil)
	withSkill, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "skill brief", RepoPath: repoC, AgentKind: "claude",
		Autostart: boolp(false), SkillIDs: []string{skill.ID},
	})
	if err != nil {
		t.Fatalf("CreateTask explicit skill: %v", err)
	}
	if !strings.Contains(withSkill.Context, "### Solo skill") {
		t.Fatalf("explicit skill context = %q", withSkill.Context)
	}

	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "x", RepoPath: repoC, AgentKind: "claude", ProfileID: "prf_missing",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown profile = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "x", RepoPath: repoC, AgentKind: "claude", SkillIDs: []string{"skl_missing"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown skill = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "x", RepoPath: repoC, AgentKind: "claude", MemoryIDs: []string{"mem_missing"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown memory = %v, want ErrInvalid", err)
	}
}

func TestFollowUpInheritsKeptSettingsAndContext(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	skill := createTestSkill(t, o, "Follow skill", "after a bug", "keep the thread", nil)
	profile := createTestProfile(t, o, "Follow agent", "Reviewer", "Stay in scope.", &[]string{skill.ID})

	parent, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "parent brief", RepoPath: repo, AgentKind: "claude",
		Autostart: boolp(false), kept: keptOf(t, o, profile.ID),
	})
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}
	child, err := o.FollowUp(ctx, parent.ID, FollowupInput{Prompt: "follow up brief"})
	if err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	if child.ProfileID != "" || child.ContextInputs == nil || child.ContextInputs.Kept == nil {
		t.Fatalf("child kept settings = %+v", child)
	}
	if child.Prompt != "follow up brief" {
		t.Fatalf("child prompt = %q, want the follow-up brief", child.Prompt)
	}
	if !strings.Contains(child.Context, "You are Follow agent") ||
		!strings.Contains(child.Context, "### Follow skill") {
		t.Fatalf("child context = %q", child.Context)
	}
	if child.ParentID != parent.ID || child.DependsOn != parent.ID {
		t.Fatalf("child links = %+v", child.Task)
	}
}

func TestStartDeliversComposedPromptAndDoesNotDuplicateOnResume(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	profile := createTestProfile(t, o, "Delivery agent", "Backend engineer", "Read the brief.", nil)

	created, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "the user brief", RepoPath: repo, AgentKind: "claude",
		Autostart: boolp(false), kept: keptOf(t, o, profile.ID),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if created.Context == "" {
		t.Fatal("task context is empty")
	}
	want := taskDeliveryPrompt(created.Task)
	if !strings.HasSuffix(want, "## Task\nthe user brief") {
		t.Fatalf("delivery prompt = %q", want)
	}

	if _, err := o.StartTask(ctx, created.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	prompts := fake.promptsCopy()
	if len(prompts) != 1 || prompts[0] != want {
		t.Fatalf("delivered prompts = %q, want %q", prompts, want)
	}

	msgs, _, err := o.Conversation(ctx, created.ID, 0, 20)
	if err != nil {
		t.Fatalf("Conversation: %v", err)
	}
	userText := 0
	for _, msg := range msgs {
		if msg.Role == model.RoleUser && msg.Kind == model.KindText {
			userText++
			if msg.Content != want {
				t.Fatalf("recorded user text = %q, want the composed prompt", msg.Content)
			}
		}
	}
	if userText != 1 {
		t.Fatalf("user messages = %d, want 1", userText)
	}

	if _, err := o.StopTask(ctx, created.ID); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if _, err := o.RetryTask(ctx, created.ID); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, created.ID, model.TaskReview)
	if got := fake.promptCount(); got != 1 {
		t.Fatalf("prompts after resume = %d, want 1 (no context duplication)", got)
	}
	task, err := st.GetTask(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetTask after resume: %v", err)
	}
	if task.Prompt != "the user brief" || task.Context != created.Context {
		t.Fatalf("resume changed the durable brief/context: %+v", task)
	}
}

// promptsCopy returns the recorded prompts under the fake's lock.
func (f *resumeFakeHerdr) promptsCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prompts...)
}
