package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The Delta Agent core is the static part of Delta Agent's instructions: how to
// shape the reply the human reads, the reply blocks Delta Agent reads (subtasks,
// issues, learnings, artifacts) and the API pointer. A task created with the
// core on keeps it beside its context instead of inside it, and the context
// then holds only the task's own text (role, agents, issue, skills, memories).
// The point is where the core goes:
//
//   - A Claude run gets it with --append-system-prompt-file, and with
//     --exclude-dynamic-system-prompt-sections, so the system prompt is the
//     same for every task of the same core and caches across them. A system
//     prompt survives compaction; the first user message is summarised with
//     the rest, which is how agents came to write blocks Delta Agent cannot read
//     after a compaction (three backticks, invented fields).
//   - A Codex run gets it with -c developer_instructions=<text>, quoted as a
//     TOML string so the single argument stays safe on the command line the
//     runtime types into the shell.
//   - An OpenCode run gets it through instructions in its inline config,
//     pointing at the same file.
//
// Custom agents still get the core at the head of the brief, which is where
// the same text sat before.
//
// The core is rendered once at creation, like the context, and stored on the
// task, so a retry delivers what the first run had. Its wording is generic
// (no project's agent handles), so tasks with the same parts share it byte
// for byte.

// platformCoreFile is where a run's core is written for Claude and OpenCode,
// relative to its working directory: in the folder Delta Agent keeps there,
// which git ignores and which every isolation mode (container, agent user,
// runner) can read.
const platformCoreFile = artifactspkg.WorkDir + "/delta-agent-core.md"

// coreParts says which optional protocol parts a task's core carries. The
// same conditions decide whether the classic context would carry the text.
type coreParts struct {
	subtasks  bool
	issues    bool
	learnings bool
	api       bool
	// artifacts is the project's delta-agent-artifacts skill, nil without one.
	artifacts *model.Skill
}

// renderRepliesGuide is how the agent shapes the reply the human reads: short
// chapters for what was wrong, what changed and what is left, then a summary
// of at most 10 lines with a bold verdict. It is in the Delta Agent core and,
// while the core is off, in the task's context.
func renderRepliesGuide() string {
	return skillText(
		"## Replies",
		"Write the reply the human reads in short chapters:",
		"",
		"- **What was wrong** — brief: the problem in one or two sentences. Omit it",
		"  when nothing was wrong.",
		"- **What changed** — concise: focus on the core important changes, not a",
		"  full list of edits.",
		"- **What is left** — follow-ups only. For each, say whether it is filed as a",
		"  triage issue (name its identifier), needs additional input or approval,",
		"  needs a commit and/or merge, or needs something else (say what).",
		"",
		"Always end the reply the human reads with a summary of at most 10 lines:",
		"no heading and no blank lines between them. The first line is bold and says",
		"whether the task is done and can be closed (for example **Done — can be",
		"closed.** or **Not done — needs approval.**). The lines after it, up to nine,",
		"hold the most important things: result, verification, risks, follow-ups and",
		"what the human must do next. Use only as many lines as are useful. Put any",
		"delta-agent:* blocks after the summary; Delta Agent strips them before the human",
		"reads the reply.",
		"",
		"Prefer visuals (charts, diagrams, tables) over text when they explain better.",
		"Replies render full Markdown and Mermaid: use a fenced mermaid diagram",
		"(flowchart, sequenceDiagram, stateDiagram-v2, …), a chart or a table in place",
		"of long prose.",
	)
}

// renderPlatformCore is the core text for parts: the reply guide, then the
// protocols the parts enable.
func renderPlatformCore(p coreParts) string {
	sections := []string{
		skillText(
			"# Delta Agent",
			"You work on a task in Delta Agent, which runs coding agents for a human who briefs,",
			"watches and reviews them. The task's own context (role, subtasks, issue, skills,",
			"memories) and its brief are in the conversation. Delta Agent reads the fenced blocks",
			"below from your replies, acts on them and removes them before the human reads",
			"the reply. A block that is not exactly in this form is ignored, so keep the fence,",
			"the header lines and the line with only --- as shown, also late in a long task.",
		),
		renderRepliesGuide(),
	}
	if p.subtasks {
		sections = append(sections, skillText(
			"## Subtasks",
			"Hand part of the task to a subtask when independent parts can run in parallel, or",
			"when a part is better done in a run of its own. End your reply with one block per",
			"subtask (four backticks):",
			"",
			"````delta-agent:subtask",
			"agent: <your agent kind>",
			"key: export-endpoint",
			"title: Add the export endpoint",
			"---",
			"The complete brief: the role to take, the goal, the files and decisions that",
			"matter, how to verify the work and what to report back.",
			"````",
			"",
			"- agent: your own agent kind, as the task's context names it.",
			"  key: a short slug; repeating a key never starts a second subtask.",
			"- Optional lines before ---: title; model and effort, from the task's menu (a",
			"  line you leave out uses your own); after: <key> holds the subtask until that",
			"  sibling is marked done; worktree: yes gives it its own git worktree, the",
			"  default when you have one.",
			"- Do not start a subtask on a model more expensive than yours unless the work",
			"  needs it; if it does, ask the human first and wait for their answer before",
			"  starting.",
			"- The subtask starts fresh through the queue and does not see this conversation.",
			"  In its own worktree it starts from your branch's last commit and merges back",
			"  into your branch, not the default one, so commit what it needs first. Without",
			"  one it runs in the project checkout, not in your worktree. Each subtask ends in review; its outcome arrives later as a",
			"  message headed \"Subtask outcome: <key>\". Do not wait or poll for it; finish",
			"  your turn.",
			"- Delegate real, separable work, not what you are about to do yourself.",
		))
	}
	if p.issues {
		sections = append(sections, skillText(
			"## Issues",
			"Work you find but should not do in this task belongs in the project backlog.",
			"First check that no open issue already covers it: GET /api/issues with",
			"status=triage,deferred,backlog,todo,in_progress,in_review and q=<one short",
			"term>, a few times. When one does, name its identifier in your reply instead of filing.",
			"Otherwise end your reply with (four backticks):",
			"",
			"````delta-agent:issue",
			"title: Retry test is flaky under -race",
			"priority: high",
			"labels: tests, flaky",
			"---",
			"Markdown description: what is wrong, where, and what done looks like.",
			"````",
			"",
			"title is required; priority (urgent, high, medium or low), labels",
			"(comma-separated) and parent (an issue identifier) are optional.",
			"Delta Agent files it in triage for the human. Read",
			workTrackingGuidePath()+" before filing, grooming or",
			"starting issues through the API.",
		))
	}
	if p.learnings {
		sections = append(sections, skillText(
			"## Learnings",
			"If the task taught you something durable about this project, its conventions,",
			"or how you should work here, end your final reply with exactly one block (three",
			"backticks, a JSON body; a skill's optional group is the library heading it is",
			"filed under):",
			"",
			"```delta-agent:learnings",
			`{"memories":[{"content":"…","category":"organization","importance":4,"when_to_use":"…"}],"skills":[{"name":"…","description":"…","when_to_use":"…","instructions":"…","group":"…","tags":["…"]}]}`,
			"```",
			"",
			"Only propose facts and methods that will help a future task, nothing the task's",
			"context already says, and omit the block when there is nothing worth keeping.",
		))
	}
	if p.api {
		sections = append(sections, skillText(
			"## Delta Agent API",
			"Delta Agent's HTTP API is open to the task. DELTA_AGENT_URL, DELTA_AGENT_PROJECT_ID,",
			"DELTA_AGENT_TASK_ID and DELTA_AGENT_TOKEN (the task's own credential) are set in the",
			"shell. When the human asks you to create, change or inspect something in",
			"Delta Agent (an automation or schedule, template, task, agent, skill, memory or",
			"rubric), read "+artifactspkg.GuidePath(automationSkillKey)+" first and follow it.",
		))
	}
	if p.artifacts != nil {
		// The core carries the guide whole, not a pointer to its file.
		sections = append(sections, "## Artifacts\n\n"+strings.TrimPrefix(renderSkillsSection([]model.Skill{*p.artifacts}, nil), "## Skills\n\n"))
	}
	core := strings.Join(sections, "\n\n")
	if len(core) > maxTaskContextBytes {
		core = cutAtRune(core, maxTaskContextBytes-len(legacyTruncatedMarker)) + legacyTruncatedMarker
	}
	return core
}

// renderSubtasksCore is the core form of the subtasks section: where subtasks
// run and the model menu. The block itself is in the core. subtasks reports
// whether the core must carry it.
func (o *Orchestrator) renderSubtasksCore(runner subtaskRunner, delegate, atDepthLimit bool) (section string, subtasks bool) {
	if !delegate {
		return o.renderSubtasksSection(runner, false, atDepthLimit), false
	}
	return "## Subtasks\nYou may delegate with a delta-agent:subtask block (its form is in the Delta Agent section of your instructions).\n" +
		strings.Join(subtaskRunnerLines(runner), "\n"), true
}

// workTrackingCore is the core form of the work tracking section: the issue
// this task works on. The filing protocol is in the core. issues reports
// whether the project tracks work at all.
func (o *Orchestrator) workTrackingCore(ctx context.Context, projectID, issueID string) (section string, issues bool, err error) {
	full, err := o.workTrackingSection(ctx, projectID, issueID)
	if err != nil || full == "" {
		return "", false, err
	}
	// The section opens with the issue's lines, then the filing protocol,
	// which starts with this sentence.
	head, _, _ := strings.Cut(full, "Work you find but should not do in this task")
	head = strings.TrimSpace(head)
	if head == "## Work tracking" {
		return "", true, nil
	}
	return head, true, nil
}

// learningsCore is the core form of the learning section: the project's skill
// groups, which vary by project. The block is in the core.
func learningsCore(groups []string) string {
	if len(groups) == 0 {
		return ""
	}
	listed := groups
	if len(listed) > maxListedSkillGroups {
		listed = append(append([]string(nil), listed[:maxListedSkillGroups]...), "…")
	}
	return "## Learning capture\nThis project's skill groups: " + strings.Join(listed, ", ") +
		". Reuse one when it fits, name a new one only when none does, or leave group out."
}

// coreInSystemPrompt reports whether a run's agent takes the task's core as
// part of its system prompt: Claude's system prompt, Codex's developer
// instructions or OpenCode's instructions files. Other kinds find it at the
// head of the brief. A custom agent never has a built-in kind's name (config
// refuses it).
func coreInSystemPrompt(task model.Task, run model.Run) bool {
	if strings.TrimSpace(task.PlatformCore) == "" {
		return false
	}
	switch run.AgentKind {
	case transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode:
		return true
	}
	return false
}

// withCore puts the task's core at the head of a brief for an agent that
// does not take it in its system prompt.
func withCore(task model.Task, run model.Run, brief string) string {
	core := strings.TrimSpace(task.PlatformCore)
	if core == "" || coreInSystemPrompt(task, run) {
		return brief
	}
	return core + "\n\n" + brief
}

// prepareCore writes a run's core into its working directory, on the machine
// the agent runs on, before the agent is typed: the file Claude's flag and
// OpenCode's instructions entry name would otherwise fail or find nothing.
// Codex takes the core inline on its command line.
func (o *Orchestrator) prepareCore(ctx context.Context, task model.Task, run model.Run) error {
	if !coreInSystemPrompt(task, run) || run.AgentKind == transcript.AgentCodex {
		return nil
	}
	cwd := workspaceCwd(task, run)
	if strings.TrimSpace(cwd) == "" {
		return fmt.Errorf("no working directory")
	}
	return o.writeWorkdir(ctx, run.RunnerID, cwd, func(dir string) error {
		return writeCoreFile(dir, task.PlatformCore)
	})
}

// coreFilePath is platformCoreFile under cwd.
func coreFilePath(cwd string) string {
	return strings.TrimRight(cwd, "/") + "/" + platformCoreFile
}

// coreArgs are the launch arguments that give a Claude run its core: the
// file prepareCore wrote, and the machine-specific prompt sections moved out
// of the system prompt so it caches across tasks.
func coreArgs(cwd string) []string {
	return []string{
		"--append-system-prompt-file", coreFilePath(cwd),
		"--exclude-dynamic-system-prompt-sections",
	}
}

// codexCoreArgs are the launch arguments that give a Codex run its core as
// developer instructions. Codex parses -c values as TOML, so the text is a
// TOML basic string with no raw newlines; termhost and herdr shell-quote the
// single argument when they type the command line.
func codexCoreArgs(core string) []string {
	return []string{"-c", "developer_instructions=" + tomlString(strings.TrimSpace(core))}
}

// writeCoreFile writes the core into the folder Delta Agent keeps in dir.
func writeCoreFile(dir, core string) error {
	if _, err := artifactspkg.EnsureWorkDir(dir); err != nil {
		return err
	}
	return homefs.WriteFile(filepath.Join(dir, filepath.FromSlash(platformCoreFile)), []byte(core+"\n"), 0o644)
}

// envClaudeCompactWindow is Claude Code's compaction window variable.
const envClaudeCompactWindow = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"

// compactionWindow is the window run's agent is held under: the task's own,
// else [agents] autocompact_tokens, never above the ceiling. 0 for a kind
// that takes none.
func (o *Orchestrator) compactionWindow(task model.Task, run model.Run) int64 {
	if !autocompactSupported(run.AgentKind) {
		return 0
	}
	if task.AutocompactTokens > 0 {
		return min(task.AutocompactTokens, config.MaxAutocompactTokens)
	}
	return o.conf().Agents.CompactionWindow()
}

// autocompactArgs are the launch arguments that hold an agent under window.
// Claude's --autocompact is a window: it compacts about 32k tokens below it.
// Codex's limit is the trigger itself, so it gets 90% of the window, the
// share Codex leaves of a model's own window (and Codex lowers it further for
// a model whose window is smaller). OpenCode takes the window in its config
// instead (opencodeWindowConfig).
func autocompactArgs(kind string, window int64) []string {
	if window <= 0 {
		return nil
	}
	switch kind {
	case transcript.AgentClaude:
		return []string{"--autocompact", fmt.Sprint(window)}
	case transcript.AgentCodex:
		return []string{"-c", fmt.Sprintf("model_auto_compact_token_limit=%d", window*9/10)}
	}
	return nil
}

// opencodeRunModel is the model run's OpenCode session runs: the task's, else
// OpenCode's default for the working directory (as createOpenCodeSession
// picks it). An older runner cannot be asked; a default that cannot be read
// is logged, and that run compacts where OpenCode would.
func (o *Orchestrator) opencodeRunModel(ctx context.Context, h *host, legacy bool, task model.Task, run model.Run) (opencodeModelRef, bool) {
	if refuseUnresolvedModel(task.AgentModel) != nil {
		return opencodeModelRef{}, false
	}
	if task.AgentModel != "" {
		provider, id, ok := splitOpenCodeModel(task.AgentModel)
		return opencodeModelRef{ProviderID: provider, ID: id}, ok
	}
	if legacy {
		return opencodeModelRef{}, false
	}
	dir := workspaceCwd(task, run)
	ref, err := o.opencodeDefaultModelOn(ctx, h, dir, dir)
	if err != nil {
		o.log.Warn("opencode compaction window: default model not read; the run compacts where OpenCode would",
			"task", task.ID, "err", err)
		return opencodeModelRef{}, false
	}
	return ref, true
}

// autocompactSupported reports whether Delta Agent can hold kind under a
// compaction window.
func autocompactSupported(kind string) bool {
	switch kind {
	case transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode:
		return true
	}
	return false
}

// opencodeCoreConfig adds the Delta Agent core file to an OpenCode run's inline
// config (cfg, the mode's, or "") as an instructions entry. Like
// opencodeWindowConfig it splices the key into Delta Agent's own JSON, keeping
// the mode's permission rules and their order.
func opencodeCoreConfig(cfg, path string) string {
	if path == "" {
		return cfg
	}
	return withOpencodeKey(cfg, "instructions", []string{path})
}

// opencodeWindowConfig adds the compaction window to an OpenCode run's inline
// config (cfg, the mode's, or ""). OpenCode has no threshold of its own: it
// compacts at 85% of the model's usable input, min(limit.input,
// limit.context), which for a 1M model is about 850k. Lowering the model's
// limit.input to the window makes it compact at 85% of the window; the
// model's context and output limits stay. The mode's config is Delta Agent's
// own JSON, whose permission keys are in rule order, so the provider block is
// spliced in rather than the document re-encoded.
func opencodeWindowConfig(cfg, providerID, modelID string, window int64) string {
	if window <= 0 || providerID == "" || modelID == "" {
		return cfg
	}
	type limit struct {
		Input int64 `json:"input"`
	}
	type modelConfig struct {
		Limit limit `json:"limit"`
	}
	type provider struct {
		Models map[string]modelConfig `json:"models"`
	}
	return withOpencodeKey(cfg, "provider", map[string]provider{
		providerID: {Models: map[string]modelConfig{modelID: {Limit: limit{Input: window}}}},
	})
}

// withOpencodeKey adds key to an OpenCode config document of Delta Agent's own
// (cfg, or "" for a new one), after the keys it has, which keep their order.
func withOpencodeKey(cfg, key string, value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return cfg
	}
	cfg = strings.TrimSpace(cfg)
	if cfg == "" || !strings.HasSuffix(cfg, "}") {
		cfg = `{"$schema":"https://opencode.ai/config.json"}`
	}
	var b strings.Builder
	b.WriteString(strings.TrimSuffix(cfg, "}"))
	b.WriteByte(',')
	b.WriteString(jsonString(key))
	b.WriteByte(':')
	b.Write(raw)
	b.WriteByte('}')
	return b.String()
}

// resolvePlatformCore decides whether a new task is rendered with the core:
// the request, then the profile's opt-in, then the parent task (a follow-up
// or subtask continues the same work), then [agents] platform_core.
func resolvePlatformCore(req *bool, profile *model.AgentProfile, parent *model.Task, def bool) bool {
	if req != nil {
		return *req
	}
	if profile != nil && profile.PlatformCore {
		return true
	}
	if parent != nil {
		return strings.TrimSpace(parent.PlatformCore) != ""
	}
	return def
}

// resolveAutocompact decides the compaction window a new task stores: the
// request, else the profile's default, else its parent's (a follow-up or
// subtask continues the same work). 0 stores none, and every run then gets
// [agents] autocompact_tokens as it starts (compactionWindow). A window out
// of range, or one for a kind Delta Agent cannot hold under one, is invalid; an
// inherited one simply does not apply there.
func resolveAutocompact(kind string, req *int64, profile *model.AgentProfile, parent *model.Task) (int64, error) {
	if req != nil && *req != 0 {
		n := *req
		if !config.ValidAutocompact(n) {
			return 0, autocompactRangeError()
		}
		if !autocompactSupported(kind) {
			return 0, autocompactKindError()
		}
		return n, nil
	}
	if req != nil {
		return 0, nil
	}
	if profile != nil && profile.AutocompactTokens > 0 && autocompactSupported(kind) {
		return min(profile.AutocompactTokens, config.MaxAutocompactTokens), nil
	}
	if parent == nil || !autocompactSupported(kind) {
		return 0, nil
	}
	return min(parent.AutocompactTokens, config.MaxAutocompactTokens), nil
}

func autocompactRangeError() error {
	return fmt.Errorf("%w: autocompact_tokens must be 0 (Delta Agent's default) or %d to %d: no task's context may reach %d",
		ErrInvalid, config.MinAutocompactTokens, config.MaxAutocompactTokens, config.MaxAutocompactTokens)
}

func autocompactKindError() error {
	return fmt.Errorf("%w: autocompact_tokens applies to the claude, codex and opencode kinds", ErrInvalid)
}

// dropStaleAutocompact clears a stored window when an update moves the agent
// kind to one that cannot hold a window without naming a new value.
func dropStaleAutocompact(newKind string, in *int64, window *int64) {
	kind := strings.TrimSpace(newKind)
	if in == nil && kind != "" && !autocompactSupported(kind) {
		*window = 0
	}
}
