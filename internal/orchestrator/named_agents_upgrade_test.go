package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// lastAgentSchema is the newest schema whose code still ran named agents.
const lastAgentSchema = 115

// agentWorldGolden is what the last build with named agents made of
// seedAgentWorld in runAgentWorld. That build recorded it, so it cannot be
// recorded again: a change to either function needs the change here by hand.
const agentWorldGolden = "testdata/named_agents_0115.json"

// agentWorldDirs are the folders of one seeded install.
type agentWorldDirs struct{ repo, other, account, home string }

// writeAgentSchema writes an empty database as that build left it.
func writeAgentSchema(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	db.SetMaxOpenConns(1)
	files, err := filepath.Glob("../store/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations: %v", err)
	}
	sort.Strings(files)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("schema_migrations: %v", err)
	}
	for _, file := range files {
		version, err := strconv.Atoi(strings.SplitN(filepath.Base(file), "_", 2)[0])
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if version > lastAgentSchema {
			continue
		}
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
		if _, err := db.Exec(`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (?, 1)`, version); err != nil {
			t.Fatalf("record %s: %v", file, err)
		}
	}
	return db
}

// agentWorldModes are the permission modes an agent can store, "" for one that
// inherits the project's.
var agentWorldModes = append([]string{""}, model.PermissionModes...)

func modeName(mode string) string {
	if mode == "" {
		return "inherit"
	}
	return mode
}

// seedAgentWorld fills db with named agents in use everywhere: schedules,
// triggers, templates, tasks, issues, memories, learnings, rubrics, skills,
// an account pin, every permission mode, and agents that are archived, gone
// or of another project. The project's own modes are the widest there are, so
// a mode that is resolved without its agent shows.
func seedAgentWorld(t *testing.T, db *sql.DB, d agentWorldDirs) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}
	exec(`INSERT INTO project (id, name, path, permission_mode, unattended_permission_mode, created_at, updated_at)
		VALUES ('prj_atlas', 'Atlas', ?, 'full', 'full', 1, 1), ('prj_borealis', 'Borealis', ?, 'cli', 'sandbox', 1, 1)`, d.repo, d.other)
	exec(`INSERT INTO claude_account (id, label, config_dir, created_at) VALUES ('cacct_work', 'Work', ?, 1)`, d.account)
	exec(`INSERT INTO rubric (id, project_id, name, criteria, created_at, updated_at)
		VALUES ('rbc_ship', 'prj_atlas', 'Ship', '["Tests pass","Docs updated"]', 1, 1)`)
	exec(`INSERT INTO skill (id, project_id, name, when_to_use, instructions, archived, created_at, updated_at) VALUES
		('skl_ship', 'prj_atlas', 'Ship it', 'before a release', 'Run the release checks.', 0, 1, 1),
		('skl_go', 'prj_atlas', 'Go style', 'when writing Go', 'Keep functions small.', 0, 1, 1),
		('skl_old', 'prj_atlas', 'Old way', '', 'Do it the old way.', 1, 1, 1)`)
	exec(`INSERT INTO memory (id, project_id, content, importance, pinned, scope, profile_id, archived, created_at, updated_at) VALUES
		('mem_low', 'prj_atlas', 'The changelog is written by hand.', 1, 0, 'profile', 'prf_full', 0, 1, 1),
		('mem_pin', 'prj_atlas', 'Never tag on a Friday.', 3, 1, 'profile', 'prf_full', 0, 1, 1),
		('mem_archived', 'prj_atlas', 'Tags are signed by nobody.', 3, 1, 'profile', 'prf_full', 1, 1, 1),
		('mem_elsewhere', 'prj_borealis', 'Borealis ships on Mondays.', 5, 1, 'profile', 'prf_full', 0, 1, 1),
		('mem_project', 'prj_atlas', 'Atlas is a Go project.', 5, 1, 'global', NULL, 0, 1, 1)`)

	agent := `INSERT INTO agent_profile (id, project_id, name, role, instructions, agent_kind, agent_model, agent_effort,
		agent_account, repo_path, worktree, archived, rubric_id, permission_mode, platform_core, autocompact_tokens, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULL, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, 1, 1)`
	exec(agent, "prf_full", "prj_atlas", "Release engineer", "Ships Atlas", "Cut releases from main.\nNever skip the checks.",
		"claude", "claude-opus,newest", "high", "cacct_work", 0, 0, "rbc_ship", "ask", 0, 150000)
	exec(agent, "prf_core", "prj_atlas", "Core user", "Uses the core", "Work from the core.", "claude", "", "", "default", 1, 0, "", "edit", 1, 0)
	exec(agent, "prf_codex", "prj_atlas", "Reviewer", "Reviews diffs", "", "codex", "gpt-6.1-sol", "low", "", 1, 0, "", "read_only", 0, 0)
	exec(agent, "prf_min", "prj_atlas", "Minimal", "", "", "", "", "", "", 0, 0, "", "", 0, 0)
	exec(agent, "prf_archived", "prj_atlas", "Retired", "Was here", "Old text.", "claude", "", "", "", 0, 1, "", "ask", 0, 0)
	exec(agent, "prf_borealis", "prj_borealis", "Neighbour", "Of Borealis", "Borealis text.", "claude", "", "", "", 0, 0, "", "ask", 0, 0)
	exec(`INSERT INTO profile_skill (profile_id, skill_id) VALUES
		('prf_full', 'skl_ship'), ('prf_full', 'skl_go'), ('prf_full', 'skl_old'), ('prf_archived', 'skl_go')`)
	for _, mode := range agentWorldModes {
		exec(agent, "prf_mode_"+modeName(mode), "prj_atlas", "Mode "+modeName(mode), "Runs "+modeName(mode), "", "claude", "", "", "", 0, 0, "", mode, 0, 0)
	}
	exec(`INSERT INTO template (id, project_id, name, prompt, agent_kind, agent_model, permission_mode, worktree, created_at, updated_at) VALUES
		('tpl_codex', 'prj_atlas', 'On codex', 'template brief', 'codex', 'gpt-6-luna', 'sandbox', 1, 1, 1),
		('tpl_plain', 'prj_atlas', 'Plain', 'template brief', NULL, NULL, NULL, 0, 1, 1)`)

	// The same jobs as a schedule and as a trigger.
	type job struct{ id, profile, template, kind, model, effort, mode string }
	jobs := []job{
		{id: "full", profile: "prf_full"},
		{id: "stored", profile: "prf_full", kind: "claude", model: "claude-opus,newest", effort: "high", mode: "read_only"},
		{id: "other_kind", profile: "prf_full", kind: "codex", mode: "edit"},
		{id: "template", profile: "prf_full", template: "tpl_codex"},
		{id: "template_plain", profile: "prf_full", template: "tpl_plain"},
		{id: "core", profile: "prf_core"},
		{id: "codex", profile: "prf_codex"},
		{id: "minimal", profile: "prf_min"},
		{id: "archived", profile: "prf_archived", mode: "read_only"},
		{id: "missing", profile: "prf_gone", mode: "read_only"},
		{id: "elsewhere", profile: "prf_borealis", mode: "read_only"},
		{id: "plain"},
	}
	for _, mode := range agentWorldModes {
		jobs = append(jobs, job{id: "mode_" + modeName(mode), profile: "prf_mode_" + modeName(mode)})
	}
	for i, j := range jobs {
		exec(`INSERT INTO schedule (id, project_id, name, prompt, profile_id, template_id, agent_kind, agent_model, agent_effort,
			permission_mode, interval_minutes, enabled, next_run_at, created_at, updated_at)
			VALUES (?, 'prj_atlas', ?, 'do the nightly work', NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, 1440, 1, 4102444800000, ?, 1)`,
			"sch_"+j.id, "Nightly "+j.id, j.profile, j.template, j.kind, j.model, j.effort, j.mode, i+1)
		exec(`INSERT INTO task_trigger (id, project_id, name, prompt, profile_id, template_id, agent_kind, agent_model, agent_effort,
			permission_mode, enabled, secret_hash, created_at, updated_at)
			VALUES (?, 'prj_atlas', ?, 'do the hooked work', NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, 1, 'x', ?, 1)`,
			"trg_"+j.id, "Hook "+j.id, j.profile, j.template, j.kind, j.model, j.effort, j.mode, i+1)
	}
	exec(`INSERT INTO task_trigger (id, project_id, name, prompt, profile_id, action, permission_mode, enabled, secret_hash, created_at, updated_at)
		VALUES ('trg_issue', 'prj_atlas', 'Files issues', 'an issue', 'prf_archived', 'issue', 'cli', 1, 'x', 99, 1)`)

	task := `INSERT INTO task (id, project_id, title, prompt, repo_path, agent_kind, agent_model, agent_effort, agent_account, agent_config_dir,
		status, profile_id, context, context_inputs, permission_mode, auto_start, worktree, rubric_id, rubric, autocompact_tokens, created_at, updated_at)
		VALUES (?, 'prj_atlas', ?, 'the brief', ?, 'claude', 'claude-opus,newest', 'high', 'cacct_work', ?, ?, ?, ?, ?, 'ask', 0, 0, ?, ?, 150000, 5, 5)`
	inputs := `{"skill_ids":["skl_go"],"memory_ids":[]}`
	criteria := `["Tests pass","Docs updated"]`
	for _, status := range []string{"queued", "failed", "done"} {
		exec(task, "tsk_"+status, "Old "+status, d.repo, d.account, status, "prf_full", agentWorldContext, inputs, "rbc_ship", criteria)
	}
	exec(task, "tsk_archived", "Old retired", d.repo, d.account, "queued", "prf_archived", agentWorldContext, inputs, nil, nil)
	exec(task, "tsk_gone", "Old gone", d.repo, d.account, "queued", "prf_gone", agentWorldContext, inputs, nil, nil)
	exec(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, last_activity_at, permission_mode)
		VALUES ('run_failed', 'tsk_failed', 1, 'test', 'claude', 'ended', 5, 'ask'), ('run_done', 'tsk_done', 1, 'test', 'claude', 'ended', 5, 'ask')`)
	exec(`INSERT INTO issue (id, project_id, number, title, status, assignee, created_at, updated_at) VALUES
		('iss_full', 'prj_atlas', 1, 'Of an agent', 'todo', 'prf_full', 7, 7),
		('iss_archived', 'prj_atlas', 2, 'Of a retired agent', 'todo', 'prf_archived', 7, 7),
		('iss_gone', 'prj_atlas', 3, 'Of a deleted agent', 'todo', 'prf_gone', 7, 7),
		('iss_me', 'prj_atlas', 4, 'Mine', 'todo', 'me', 7, 7),
		('iss_user', 'prj_atlas', 5, 'Of a person', 'todo', 'usr_ada', 7, 7),
		('iss_nobody', 'prj_atlas', 6, 'Of nobody', 'todo', '', 7, 7)`)
	exec(`INSERT INTO issue_project (project_id, prefix, last_number) VALUES ('prj_atlas', 'ATL', 6)`)
	exec(`INSERT INTO learning (id, project_id, task_id, run_id, profile_id, kind, content, category, fingerprint, created_at, updated_at)
		VALUES ('lrn_full', 'prj_atlas', 'tsk_done', 'run_done', 'prf_full', 'memory', 'Tags are annotated.', 'convention', 'fp', 6, 6)`)
	exec(`INSERT INTO agent_setup (id, project_id, task_id, status, proposals, created_at, updated_at)
		VALUES ('set_open', 'prj_atlas', 'tsk_done', 'proposed', '[{"key":"qa","name":"QA","instructions":"Test it."}]', 6, 6)`)
}

const agentWorldContext = "## Agent role\nYou are Release engineer, Ships Atlas.\n\nThe context as it was rendered then."

// agentRun is what decides how a task runs, and what it is told.
type agentRun struct {
	Refused           string   `json:"refused,omitempty"`
	AgentKind         string   `json:"agent_kind,omitempty"`
	AgentModel        string   `json:"agent_model,omitempty"`
	AgentEffort       string   `json:"agent_effort,omitempty"`
	AgentAccount      string   `json:"agent_account,omitempty"`
	AgentConfigDir    string   `json:"agent_config_dir,omitempty"`
	RepoPath          string   `json:"repo_path,omitempty"`
	Worktree          bool     `json:"worktree"`
	PermissionMode    string   `json:"permission_mode,omitempty"`
	AutocompactTokens int64    `json:"autocompact_tokens,omitempty"`
	RubricID          string   `json:"rubric_id,omitempty"`
	Rubric            []string `json:"rubric,omitempty"`
	// Context and Core are sections, without the ones that changed on purpose; of
	// the texts that are the same for every task only the heading.
	Context []string `json:"context,omitempty"`
	Core    []string `json:"core,omitempty"`
}

var markdownSection = regexp.MustCompile(`(?m)^## `)

// contextSections splits a context and leaves out the roster of named agents
// and the subtask protocol, which changed on purpose, and the secrets section,
// which that build left out of a project without any.
func contextSections(text string, d agentWorldDirs) []string {
	text = strings.NewReplacer(d.repo, "{repo}", d.other, "{other}", d.account, "{account}", d.home, "{home}").Replace(text)
	var out []string
	for _, section := range markdownSection.Split(text, -1) {
		section = strings.TrimSpace(section)
		heading, _, _ := strings.Cut(section, "\n")
		switch heading {
		case "", "Project agents", "Subtasks", "Secrets":
			continue
		case "# Delta Agent", "Unattended run", "Learning capture", "Learnings", "Replies":
			section = heading
		}
		out = append(out, section)
	}
	return out
}

func agentRunOf(task *model.TaskView, err error, d agentWorldDirs) agentRun {
	if err != nil {
		return agentRun{Refused: err.Error()}
	}
	home := func(s string) string {
		return strings.NewReplacer(d.repo, "{repo}", d.account, "{account}", d.home, "{home}").Replace(s)
	}
	out := agentRun{
		AgentKind: task.AgentKind, AgentModel: task.AgentModel, AgentEffort: task.AgentEffort,
		AgentAccount: task.AgentAccount, AgentConfigDir: home(task.AgentConfigDir), RepoPath: home(task.RepoPath),
		Worktree: task.Worktree, PermissionMode: task.PermissionMode, AutocompactTokens: task.AutocompactTokens,
		RubricID: task.RubricID, Context: contextSections(task.Context, d), Core: contextSections(task.PlatformCore, d),
		Rubric: task.Rubric,
	}
	return out
}

// runAgentWorld runs every schedule and trigger once, follows up on a task of
// one, and follows up on and edits the tasks that were there.
func runAgentWorld(t *testing.T, o *Orchestrator, d agentWorldDirs) map[string]agentRun {
	t.Helper()
	ctx := context.Background()
	out := map[string]agentRun{}
	schedules, err := o.st.ListSchedules(ctx, "prj_atlas")
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	for _, s := range schedules {
		_, task, err := o.RunScheduleNow(ctx, s.ID)
		out[s.ID] = agentRunOf(task, err, d)
		if err != nil {
			continue
		}
		child, err := o.FollowUp(ctx, task.ID, FollowupInput{Prompt: "and then this"})
		out[s.ID+" follow-up"] = agentRunOf(child, err, d)
	}
	triggers, err := o.st.ListTriggers(ctx, "prj_atlas")
	if err != nil {
		t.Fatalf("ListTriggers: %v", err)
	}
	for _, trg := range triggers {
		_, res, task, err := o.RunTriggerNow(ctx, trg.ID, TriggerFire{})
		if err == nil && res.Status != TriggerFireCreated {
			err = fmt.Errorf("%s: %s", res.Status, res.Reason)
		}
		if err == nil && res.IssueID != "" {
			out[trg.ID] = agentRun{}
			continue
		}
		out[trg.ID] = agentRunOf(task, err, d)
	}
	child, err := o.FollowUp(ctx, "tsk_done", FollowupInput{Prompt: "and then this"})
	out["tsk_done follow-up"] = agentRunOf(child, err, d)
	edited, err := o.EditTask(ctx, "tsk_queued", EditTaskInput{SkillIDs: &[]string{"skl_ship"}})
	out["tsk_queued other skill"] = agentRunOf(edited, err, d)
	edited, err = o.EditTask(ctx, "tsk_queued", EditTaskInput{AgentKind: strp("codex")})
	out["tsk_queued on codex"] = agentRunOf(edited, err, d)
	edited, err = o.EditTask(ctx, "tsk_queued", EditTaskInput{AgentKind: strp("claude")})
	out["tsk_queued back on claude"] = agentRunOf(edited, err, d)
	return out
}

// newAgentWorld seeds an install and opens it with this build, which upgrades
// it. client is nil for a test that starts nothing.
func newAgentWorld(t *testing.T, client *herdr.Client) (*Orchestrator, agentWorldDirs) {
	t.Helper()
	d := agentWorldDirs{repo: t.TempDir(), other: t.TempDir(), account: t.TempDir(), home: t.TempDir()}
	t.Setenv("HOME", d.home)
	t.Setenv("CODEX_HOME", filepath.Join(d.home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	installFakeAgent(t, "claude")
	installFakeAgent(t, "codex")
	path := filepath.Join(t.TempDir(), "agents.db")
	db := writeAgentSchema(t, path)
	seedAgentWorld(t, db, d)
	if err := db.Close(); err != nil {
		t.Fatalf("close seeded database: %v", err)
	}
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.UI.Notifications = false
	if client != nil {
		cfg.Herdr.Session = "test"
	}
	o := New(Deps{Config: cfg, Store: st, Bus: events.New(), Herdr: client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: d.home})})
	stubScratchpadCleanup(o)
	t.Cleanup(o.Close)
	return o, d
}

// TestUpgradeKeepsWhatAgentsRanWith runs an install where everything uses a
// named agent, upgraded, and compares every task with the one the last build
// with named agents made: same agent kind, account, model, effort, mode,
// rubric, role, instructions, skills and memories. What that build refused is
// paused with its reason.
func TestUpgradeKeepsWhatAgentsRanWith(t *testing.T) {
	raw, err := os.ReadFile(agentWorldGolden)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]agentRun
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	o, d := newAgentWorld(t, nil)
	got := runAgentWorld(t, o, d)
	if len(got) != len(want) {
		t.Errorf("%d runs, want %d", len(got), len(want))
	}
	for id, before := range want {
		after, ok := got[id]
		switch {
		case !ok:
			t.Errorf("%s did not run", id)
		case before.Refused != "":
			if after.Refused == "" {
				t.Errorf("%s runs now, but was refused before: %s", id, before.Refused)
			}
		case !reflect.DeepEqual(after, before):
			t.Errorf("%s changed\n got %+v\nwant %+v", id, after, before)
		}
	}

	// The tasks belong to no agent, and say where their settings are from.
	ctx := context.Background()
	sched, err := o.GetSchedule(ctx, "sch_full")
	if err != nil {
		t.Fatal(err)
	}
	task, err := o.st.GetTask(ctx, sched.LastTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.ProfileID != "" || task.ContextInputs == nil || task.ContextInputs.Kept == nil ||
		task.ContextInputs.Kept.Name != "Release engineer" {
		t.Errorf("task of a schedule with kept settings: agent %q, inputs %+v", task.ProfileID, task.ContextInputs)
	}
}

// TestUpgradePausesWhatCouldNotRun: a schedule or trigger whose agent was
// archived already, is gone or belongs to another project never ran. It is
// off with the reason, only a person switches it on, and it then runs with
// what it has, in its own stored mode.
func TestUpgradePausesWhatCouldNotRun(t *testing.T) {
	o, _ := newAgentWorld(t, nil)
	ctx := context.Background()
	agent := AgentCaller("tsk_queued")
	for name, reason := range map[string]model.PausedReason{
		"archived": model.PausedAgentArchived, "missing": model.PausedAgentMissing, "elsewhere": model.PausedAgentOtherProject,
	} {
		sched, err := o.GetSchedule(ctx, "sch_"+name)
		if err != nil {
			t.Fatal(err)
		}
		if sched.Enabled || sched.PausedReason != reason || (sched.KeptSettings != nil) != (reason == model.PausedAgentArchived) {
			t.Errorf("schedule %s: enabled %v, reason %q, kept %+v", name, sched.Enabled, sched.PausedReason, sched.KeptSettings)
		}
		if _, _, err := o.RunScheduleNow(ctx, sched.ID); !errors.Is(err, ErrConflict) {
			t.Errorf("run of paused schedule %s: %v, want ErrConflict", name, err)
		}
		if _, err := o.ResumeScheduleAs(ctx, agent, sched.ID); !errors.Is(err, ErrConflict) {
			t.Errorf("agent resumes schedule %s: %v, want ErrConflict", name, err)
		}
		if sched, err = o.ResumeSchedule(ctx, sched.ID); err != nil || !sched.Enabled || sched.PausedReason != "" {
			t.Fatalf("person resumes schedule %s: %+v, %v", name, sched, err)
		}
		_, task, err := o.RunScheduleNow(ctx, sched.ID)
		if err != nil {
			t.Fatalf("run of resumed schedule %s: %v", name, err)
		}
		if task.PermissionMode != "read_only" {
			t.Errorf("resumed schedule %s runs in mode %q, want its own read_only", name, task.PermissionMode)
		}

		trg, err := o.GetTrigger(ctx, "trg_"+name)
		if err != nil {
			t.Fatal(err)
		}
		if trg.Enabled || trg.PausedReason != reason {
			t.Errorf("trigger %s: enabled %v, reason %q", name, trg.Enabled, trg.PausedReason)
		}
		_, res, _, err := o.RunTriggerNow(ctx, trg.ID, TriggerFire{})
		if err != nil || res.Reason != TriggerSkipDisabled || !strings.Contains(res.Message, pausedReasonText(reason)) {
			t.Errorf("run of paused trigger %s: %+v, %v", name, res, err)
		}
		if _, err := o.UpdateTriggerAs(ctx, agent, trg.ID, TriggerInput{Enabled: boolp(true)}); err == nil {
			t.Errorf("an agent switched trigger %s on", name)
		}
		if trg, err = o.UpdateTrigger(ctx, trg.ID, TriggerInput{Enabled: boolp(true)}); err != nil || trg.PausedReason != "" {
			t.Fatalf("person switches trigger %s on: %+v, %v", name, trg, err)
		}
		if _, res, _, err := o.RunTriggerNow(ctx, trg.ID, TriggerFire{}); err != nil || res.Status != TriggerFireCreated {
			t.Errorf("resumed trigger %s: %+v, %v", name, res, err)
		}
	}
}

// TestUpgradedTasksOfAnAgentRun: tasks from before the upgrade start, retry
// and take a new brief with the context they had, byte for byte, whether
// their agent is archived now, was already, or is gone.
func TestUpgradedTasksOfAnAgentRun(t *testing.T) {
	fake := newResumeFakeHerdr(t, false)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	o, _ := newAgentWorld(t, client)
	ctx := context.Background()
	unchanged := func(when, id string) {
		t.Helper()
		task, err := o.st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Context != agentWorldContext || !strings.HasPrefix(task.ProfileID, "prf_") || task.AgentKind != "claude" ||
			task.AgentAccount != "cacct_work" || task.AgentModel != "claude-opus,newest" || task.PermissionMode != "ask" {
			t.Errorf("%s: %s is now %+v", when, id, task)
		}
	}
	for _, id := range []string{"tsk_queued", "tsk_archived", "tsk_gone"} {
		unchanged("after the upgrade", id)
		if _, err := o.EditTask(ctx, id, EditTaskInput{Title: strp("New title"), Prompt: strp("the new brief of " + id)}); err != nil {
			t.Fatalf("edit %s: %v", id, err)
		}
		unchanged("after an edit", id)
		if _, err := o.FollowUp(ctx, id, FollowupInput{Prompt: "next"}); err != nil {
			t.Errorf("follow up on %s: %v", id, err)
		}
		if _, err := o.StartTask(ctx, id); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
		waitTaskStatus(t, o.st, id, model.TaskReview)
		unchanged("after a start", id)
	}
	if _, err := o.RetryTask(ctx, "tsk_failed"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	waitTaskStatus(t, o.st, "tsk_failed", model.TaskReview)
	unchanged("after a retry", "tsk_failed")
	view, err := o.GetTask(ctx, "tsk_failed")
	if err != nil || view.Profile == nil || view.Profile.Name != "Release engineer" {
		t.Errorf("an old task no longer names its agent: %+v, %v", view, err)
	}
	for i, prompt := range fake.promptsCopy() {
		if !strings.Contains(prompt, agentWorldContext) {
			t.Errorf("prompt %d lacks the stored context: %.200q", i, prompt)
		}
	}
}
