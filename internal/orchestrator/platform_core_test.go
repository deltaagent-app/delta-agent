package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/subtasks"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestPlatformCoreSplitsTheContext: a task created with the core keeps its own
// text (role, roster, model menu) in context and every protocol in the core,
// and the core of two tasks with the same parts is the same text.
func TestPlatformCoreSplitsTheContext(t *testing.T) {
	o, project, _, reviewer := newSubtaskTest(t)
	ctx := context.Background()

	classic, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "review the change", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask classic: %v", err)
	}
	if classic.PlatformCore != "" {
		t.Fatalf("a task without the core has one:\n%s", classic.PlatformCore)
	}
	if !strings.Contains(classic.Context, "## Replies") ||
		!strings.Contains(classic.Context, "Prefer visuals (charts, diagrams, tables)") {
		t.Fatalf("a task without the core lacks the reply guide:\n%s", classic.Context)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "review the change", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID),
		PlatformCore: boolp(true), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask core: %v", err)
	}
	for _, want := range []string{
		"## Agent role",
		"You are Reviewer, Reviews diffs.",
		"  agent: is always codex, and the brief gives the subtask its role.",
		"## Subtasks\nYou may delegate with a delta-agent:subtask block",
		"  Models: any codex model id. Efforts: minimal, low, medium, high, xhigh.",
		"  expensive than yours unless the work needs it; if it does, ask the human first and",
		"  wait for their answer before starting. A line you leave out uses your own.",
	} {
		if !strings.Contains(view.Context, want) {
			t.Fatalf("context lacks %q:\n%s", want, view.Context)
		}
	}
	for _, gone := range []string{"## Replies", subtasks.Fence, "## Delta Agent API", "### Delta Agent artifacts", "````delta-agent:artifact"} {
		if strings.Contains(view.Context, gone) {
			t.Fatalf("context still has %q:\n%s", gone, view.Context)
		}
	}
	for _, want := range []string{
		"# Delta Agent", "## Replies", "**What was wrong**", "**What changed**",
		"**What is left**", "triage issue", "commit and/or merge",
		"summary of at most 10 lines", "first line is bold", "done and can be closed",
		"up to nine", "Use only as many lines as are useful",
		"Prefer visuals (charts, diagrams, tables) over text",
		"Mermaid", "fenced mermaid diagram",
		subtasks.Fence, "agent: <your agent kind>\nkey: export-endpoint",
		"## Delta Agent API", "## Artifacts", "````delta-agent:artifact",
		"- Do not start a subtask on a model more expensive than yours unless the work\n" +
			"  needs it; if it does, ask the human first and wait for their answer before\n" +
			"  starting.",
	} {
		if !strings.Contains(view.PlatformCore, want) {
			t.Fatalf("core lacks %q:\n%s", want, view.PlatformCore)
		}
	}
	if strings.Contains(view.PlatformCore, "Reviewer") || strings.Contains(view.PlatformCore, "named agent") {
		t.Fatalf("the core names an agent:\n%s", view.PlatformCore)
	}
	if len(view.Context) >= len(classic.Context) {
		t.Fatalf("context with the core is %d bytes, without %d", len(view.Context), len(classic.Context))
	}

	// Another task gets the same core byte for byte: the system prompt then
	// caches across tasks.
	other, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "something else", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID),
		PlatformCore: boolp(true), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask other: %v", err)
	}
	if other.PlatformCore != view.PlatformCore {
		t.Fatalf("two tasks with the same parts got different cores")
	}

	// A follow-up keeps the core; an edit of the queued task renders it again.
	follow, err := o.FollowUp(ctx, view.ID, FollowupInput{Prompt: "and then"})
	if err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	if follow.PlatformCore == "" || strings.Contains(follow.Context, subtasks.Fence) {
		t.Fatalf("follow-up lost the core:\ncore=%q\ncontext=%s", follow.PlatformCore, follow.Context)
	}
	edited, err := o.EditTask(ctx, view.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatalf("EditTask kind: %v", err)
	}
	if edited.PlatformCore == "" || strings.Contains(edited.Context, subtasks.Fence) ||
		!strings.Contains(edited.Context, "- Every subtask runs on claude under your Claude account") {
		t.Fatalf("edit lost the core:\ncore=%q\ncontext=%s", edited.PlatformCore, edited.Context)
	}

	// The config default turns it on for tasks that do not ask.
	setConfig(o, func(c *config.Config) { c.Agents.PlatformCore = true })
	def, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "plain", ProjectID: project.ID, Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask default: %v", err)
	}
	if def.PlatformCore == "" {
		t.Fatal("[agents] platform_core did not apply")
	}
	off, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "plain", ProjectID: project.ID, PlatformCore: boolp(false), Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask off: %v", err)
	}
	if off.PlatformCore != "" || !strings.Contains(off.Context, subtasks.Fence) {
		t.Fatalf("an explicit false kept the core:\n%s", off.Context)
	}
}

// TestPlatformCoreRepliesGuide: the reply format is in the core even when no
// protocol part is enabled, and in a classic task's context while the core is
// off.
func TestPlatformCoreRepliesGuide(t *testing.T) {
	core := renderPlatformCore(coreParts{})
	if !strings.HasPrefix(core, "# Delta Agent\n") || !strings.Contains(core, "## Replies\n") {
		t.Fatalf("the empty core lacks the reply guide:\n%s", core)
	}
	if withProtocol := renderPlatformCore(coreParts{subtasks: true}); strings.Index(withProtocol, "## Replies") > strings.Index(withProtocol, "## Subtasks") {
		t.Fatalf("the reply guide follows a protocol:\n%s", withProtocol)
	}
	for _, want := range []string{
		"**What was wrong** — brief:",
		"**What changed** — concise:",
		"**What is left** — follow-ups only.",
		"filed as a\n  triage issue",
		"needs additional input or approval",
		"needs a commit and/or merge",
		"or needs something else",
		"summary of at most 10 lines",
		"no heading and no blank lines between them",
		"first line is bold",
		"done and can be closed",
		"The lines after it, up to nine,\nhold the most important things",
		"Use only as many lines as are useful",
		"Prefer visuals (charts, diagrams, tables) over text",
		"full Markdown and Mermaid",
		"fenced mermaid diagram",
		"delta-agent:* blocks after the summary",
	} {
		if !strings.Contains(core, want) {
			t.Errorf("the reply guide lacks %q:\n%s", want, core)
		}
	}
}

// TestPlatformCoreDelivery: Claude, Codex and OpenCode runs take the core in
// their system prompt or instructions and are sent only the context and brief;
// a custom agent still gets the core first.
func TestPlatformCoreDelivery(t *testing.T) {
	task := model.Task{Prompt: "do it", Context: "## Agent role\nYou are X.", PlatformCore: "# Delta Agent\ncore"}
	for _, kind := range []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode} {
		delivered := runDeliveryPrompt(task, model.Run{AgentKind: kind})
		if strings.Contains(delivered, "# Delta Agent") || !strings.HasPrefix(delivered, "## Agent role") {
			t.Fatalf("%s delivery:\n%s", kind, delivered)
		}
	}
	custom := runDeliveryPrompt(task, model.Run{AgentKind: "aider"})
	if !strings.HasPrefix(custom, "# Delta Agent\ncore\n\n## Agent role") || !strings.HasSuffix(custom, "## Task\ndo it") {
		t.Fatalf("custom delivery:\n%s", custom)
	}
	plain := runDeliveryPrompt(model.Task{Prompt: "do it", Context: "ctx"}, model.Run{AgentKind: transcript.AgentCodex})
	if plain != "ctx"+taskPromptSeparator+"do it" {
		t.Fatalf("a task without the core changed: %q", plain)
	}
}

// TestPlatformCoreLaunch: the launch names the file prepareCore wrote and
// passes the compaction window in each CLI's own form.
func TestPlatformCoreLaunch(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	cwd := t.TempDir()
	task := model.Task{ID: "tsk_core", RepoPath: cwd, AgentKind: transcript.AgentClaude,
		PlatformCore: "# Delta Agent\ncore", AutocompactTokens: 200_000}
	run := model.Run{ID: "run_core", TaskID: task.ID, AgentKind: transcript.AgentClaude}

	if err := o.prepareCore(ctx, task, run); err != nil {
		t.Fatalf("prepareCore: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(platformCoreFile)))
	if err != nil || string(data) != task.PlatformCore+"\n" {
		t.Fatalf("core file: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".delta-agent-artifacts", ".gitignore")); err != nil {
		t.Fatalf("the folder is not ignored: %v", err)
	}
	args, err := o.launchArgs(ctx, task, &run)
	if err != nil {
		t.Fatalf("launchArgs: %v", err)
	}
	for _, want := range [][]string{
		{"--append-system-prompt-file", filepath.Join(cwd, filepath.FromSlash(platformCoreFile))},
		{"--exclude-dynamic-system-prompt-sections"},
		{"--autocompact", "200000"},
	} {
		if !containsSeq(args, want) {
			t.Fatalf("claude args %q lack %q", args, want)
		}
	}

	opencodeTask := task
	opencodeTask.AgentKind = transcript.AgentOpenCode
	opencodeTask.PlatformCore = "# Delta Agent\nopencode core"
	opencodeRun := model.Run{ID: "run_opencode", TaskID: task.ID, AgentKind: transcript.AgentOpenCode}
	if err := o.prepareCore(ctx, opencodeTask, opencodeRun); err != nil {
		t.Fatalf("prepareCore opencode: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(cwd, filepath.FromSlash(platformCoreFile)))
	if err != nil || string(data) != opencodeTask.PlatformCore+"\n" {
		t.Fatalf("opencode core file: %q, %v", data, err)
	}

	codexTask := task
	codexTask.AgentKind = transcript.AgentCodex
	codexTask.PlatformCore = "# Delta Agent\nit's `quoted` \"and\" \\ $HOME…"
	codexRun := model.Run{ID: "run_codex", TaskID: task.ID, AgentKind: transcript.AgentCodex}
	if err := o.prepareCore(ctx, codexTask, codexRun); err != nil {
		t.Fatalf("prepareCore codex: %v", err)
	}
	args, err = o.launchArgs(ctx, codexTask, &codexRun)
	if err != nil {
		t.Fatalf("launchArgs codex: %v", err)
	}
	// Codex's limit is its trigger: 90% of the window. The core goes inline
	// as developer instructions, TOML-quoted.
	if !containsSeq(args, []string{"-c", "model_auto_compact_token_limit=180000"}) ||
		!containsSeq(args, []string{"-c", "developer_instructions=" + tomlString(codexTask.PlatformCore)}) ||
		slices.Contains(args, "--append-system-prompt-file") {
		t.Fatalf("codex args: %q", args)
	}

	// A task that names no window still gets the default: no agent runs
	// past the ceiling. Without the core no file is named.
	plain := model.Task{ID: "tsk_plain", RepoPath: cwd, AgentKind: transcript.AgentClaude}
	plainRun := model.Run{ID: "run_plain", AgentKind: transcript.AgentClaude}
	args, err = o.launchArgs(ctx, plain, &plainRun)
	if err != nil {
		t.Fatalf("launchArgs plain: %v", err)
	}
	if !containsSeq(args, []string{"--autocompact", fmt.Sprint(config.DefaultAutocompactTokens)}) ||
		slices.Contains(args, "--append-system-prompt-file") {
		t.Fatalf("plain args: %q", args)
	}
}

// TestCodexCoreArgsQuoted: Codex's developer instructions are one TOML string
// with no raw newline, so the command line stays one shell argument and Codex
// reads the core back byte for byte.
func TestCodexCoreArgsQuoted(t *testing.T) {
	core := "# Delta Agent\n\nit's `code` \"q\" \\ $HOME; rm -rf / \x07…"
	args := codexCoreArgs(core)
	if len(args) != 2 || args[0] != "-c" || !strings.HasPrefix(args[1], "developer_instructions=") {
		t.Fatalf("args = %q", args)
	}
	value := strings.TrimPrefix(args[1], "developer_instructions=")
	if strings.ContainsAny(args[1], "\r\n") {
		t.Fatalf("the command line argument has a raw newline: %q", args[1])
	}
	var doc struct {
		DeveloperInstructions string `toml:"developer_instructions"`
	}
	if _, err := toml.Decode("developer_instructions="+value, &doc); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, value)
	}
	if doc.DeveloperInstructions != core {
		t.Fatalf("decoded %q, want %q", doc.DeveloperInstructions, core)
	}
}

// TestCompactionWindow: a run is held under the task's window, else the
// configured default, never above the ceiling; a kind Delta Agent cannot hold
// under one gets none.
func TestCompactionWindow(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	claude := model.Run{AgentKind: transcript.AgentClaude}
	for _, c := range []struct {
		name string
		task model.Task
		run  model.Run
		conf int64
		want int64
	}{
		{"default", model.Task{}, claude, 0, config.DefaultAutocompactTokens},
		{"configured", model.Task{}, claude, 250_000, 250_000},
		{"the task's own", model.Task{AutocompactTokens: 150_000}, claude, 250_000, 150_000},
		{"never above the ceiling", model.Task{AutocompactTokens: 900_000}, claude, 0, config.MaxAutocompactTokens},
		{"opencode", model.Task{}, model.Run{AgentKind: transcript.AgentOpenCode}, 0, config.DefaultAutocompactTokens},
		{"a custom kind", model.Task{}, model.Run{AgentKind: "aider"}, 0, 0},
	} {
		o.setConfigForTest(func(cfg *config.Config) { cfg.Agents.AutocompactTokens = c.conf })
		if got := o.compactionWindow(c.task, c.run); got != c.want {
			t.Errorf("%s: window = %d, want %d", c.name, got, c.want)
		}
	}
}

// TestOpenCodeWindowConfig: the window goes into OpenCode's inline config as
// the model's input limit, after the mode's permission rules, which keep
// their order.
func TestOpenCodeWindowConfig(t *testing.T) {
	block := `"provider":{"opencode-go":{"models":{"deepseek-v4.1-flash":{"limit":{"input":280000}}}}}`
	if got := opencodeWindowConfig("", "opencode-go", "deepseek-v4.1-flash", 280_000); got !=
		`{"$schema":"https://opencode.ai/config.json",`+block+`}` {
		t.Fatalf("alone: %s", got)
	}
	mode := opencodePermissionConfig(model.PermissionReadOnly)
	got := opencodeWindowConfig(mode, "opencode-go", "deepseek-v4.1-flash", 280_000)
	if got != strings.TrimSuffix(mode, "}")+","+block+"}" {
		t.Fatalf("with the mode: %s", got)
	}
	var doc struct {
		Permission map[string]any `json:"permission"`
		Provider   map[string]struct {
			Models map[string]struct {
				Limit struct {
					Input int64 `json:"input"`
				} `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, got)
	}
	if len(doc.Permission) == 0 || doc.Provider["opencode-go"].Models["deepseek-v4.1-flash"].Limit.Input != 280_000 {
		t.Fatalf("decoded: %+v", doc)
	}
	if got := opencodeWindowConfig(mode, "", "", 280_000); got != mode {
		t.Fatalf("without a model the config is unchanged: %s", got)
	}
}

// TestOpenCodeCoreConfig: the core file goes into OpenCode's inline config
// as an instructions entry, after the mode's permission rules and beside the
// compaction window.
func TestOpenCodeCoreConfig(t *testing.T) {
	path := "/work/.delta-agent-artifacts/delta-agent-core.md"
	block := `"instructions":["/work/.delta-agent-artifacts/delta-agent-core.md"]`
	if got := opencodeCoreConfig("", path); got !=
		`{"$schema":"https://opencode.ai/config.json",`+block+`}` {
		t.Fatalf("alone: %s", got)
	}
	mode := opencodePermissionConfig(model.PermissionReadOnly)
	got := opencodeCoreConfig(mode, path)
	if got != strings.TrimSuffix(mode, "}")+","+block+"}" {
		t.Fatalf("with the mode: %s", got)
	}
	got = opencodeWindowConfig(got, "opencode-go", "deepseek-v4.1-flash", 280_000)
	var doc struct {
		Permission   map[string]any `json:"permission"`
		Instructions []string       `json:"instructions"`
		Provider     map[string]struct {
			Models map[string]struct {
				Limit struct {
					Input int64 `json:"input"`
				} `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, got)
	}
	if len(doc.Permission) == 0 || !slices.Equal(doc.Instructions, []string{path}) ||
		doc.Provider["opencode-go"].Models["deepseek-v4.1-flash"].Limit.Input != 280_000 {
		t.Fatalf("decoded: %+v", doc)
	}
	if got := opencodeCoreConfig(mode, ""); got != mode {
		t.Fatalf("without a path the config is unchanged: %s", got)
	}
}

func containsSeq(args, seq []string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if slices.Equal(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func TestResolveAutocompact(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	parent := &model.Task{AgentKind: transcript.AgentClaude, AutocompactTokens: 250_000}
	for _, c := range []struct {
		name   string
		kind   string
		req    *int64
		parent *model.Task
		want   int64
		bad    bool
	}{
		{"none stored: the default applies at launch", transcript.AgentClaude, nil, nil, 0, false},
		{"explicit wins", transcript.AgentClaude, n(150_000), parent, 150_000, false},
		{"explicit zero asks for the default", transcript.AgentClaude, n(0), parent, 0, false},
		{"parent's", transcript.AgentClaude, nil, parent, 250_000, false},
		{"parent's on another kind", transcript.AgentCodex, nil, parent, 250_000, false},
		{"opencode takes one", transcript.AgentOpenCode, n(200_000), nil, 200_000, false},
		{"a custom kind refuses one", "aider", n(200_000), nil, 0, true},
		{"a custom kind inherits none", "aider", nil, parent, 0, false},
		{"too small", transcript.AgentClaude, n(50_000), nil, 0, true},
		{"above the ceiling", transcript.AgentClaude, n(300_001), nil, 0, true},
	} {
		got, err := resolveAutocompact(c.kind, c.req, nil, c.parent)
		if c.bad {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", c.name, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %d, %v; want %d", c.name, got, err, c.want)
		}
	}
}

// TestBakeOffContendersVaryTheContext: one agent configuration may run
// against itself with the core or a threshold, and the label says which.
func TestBakeOffContendersVaryTheContext(t *testing.T) {
	base := model.Task{AgentKind: transcript.AgentClaude, AgentModel: "opus"}
	core := base
	core.PlatformCore = "# Delta Agent"
	compact := core
	compact.AutocompactTokens = 200_000
	keys := map[string]bool{contenderKey(base): true, contenderKey(core): true, contenderKey(compact): true}
	if len(keys) != 3 {
		t.Fatal("contenders that differ only in their context settings share a key")
	}
	if got := contenderLabel(compact, ""); got != "claude · opus · Delta Agent core · compaction window 200k" {
		t.Fatalf("label = %q", got)
	}
	if got := contenderLabel(base, ""); got != "claude · opus" {
		t.Fatalf("label = %q", got)
	}
}

// TestKeptContextDefaults: kept settings carry their own Delta Agent core and
// compaction window, and explicit request fields win. A follow-up keeps its
// parent's settings.
func TestKeptContextDefaults(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	n64 := func(v int64) *int64 { return &v }

	profile := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Long runner", AgentKind: "claude", PlatformCore: true, AutocompactTokens: 200_000,
	})

	inherited, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "long implementation", ProjectID: project.ID, kept: keptOf(t, o, profile.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask inherited: %v", err)
	}
	if inherited.PlatformCore == "" || inherited.AutocompactTokens != 200_000 {
		t.Fatalf("kept defaults did not apply: core %q, window %d", inherited.PlatformCore, inherited.AutocompactTokens)
	}

	explicit, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "explicit", ProjectID: project.ID, kept: keptOf(t, o, profile.ID),
		PlatformCore: boolp(false), AutocompactTokens: n64(150_000), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask explicit: %v", err)
	}
	if explicit.PlatformCore != "" || explicit.AutocompactTokens != 150_000 {
		t.Fatalf("explicit fields lost: core %q, window %d", explicit.PlatformCore, explicit.AutocompactTokens)
	}
	if explicit.Context == "" || !strings.Contains(explicit.Context, "delta-agent:subtask") {
		t.Fatalf("explicit core off did not keep the protocols in context:\n%s", explicit.Context)
	}

	// 0 asks for the Delta Agent default over the kept window.
	zero, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "zero", ProjectID: project.ID, kept: keptOf(t, o, profile.ID),
		AutocompactTokens: n64(0), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask zero: %v", err)
	}
	if zero.AutocompactTokens != 0 {
		t.Fatalf("explicit 0 left the kept window %d", zero.AutocompactTokens)
	}

	// A follow-up continues its parent's settings, not the kept ones.
	follow, err := o.FollowUp(ctx, explicit.ID, FollowupInput{Prompt: "carry on"})
	if err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	if follow.PlatformCore != "" || follow.AutocompactTokens != 150_000 {
		t.Fatalf("follow-up changed its parent settings: core %q, window %d", follow.PlatformCore, follow.AutocompactTokens)
	}

	// Kept settings without an opinion defer to [agents] defaults; an explicit
	// request still wins.
	plain := testAgent(t, o, project.ID, model.AgentProfile{Name: "Plain", AgentKind: "claude"})
	setConfig(o, func(c *config.Config) {
		c.Agents.PlatformCore = true
		c.Agents.AutocompactTokens = 250_000
	})
	deferred, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "default", ProjectID: project.ID, kept: keptOf(t, o, plain.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask default: %v", err)
	}
	if deferred.PlatformCore == "" || deferred.AutocompactTokens != 0 {
		t.Fatalf("config default: core %q, window %d", deferred.PlatformCore, deferred.AutocompactTokens)
	}
	off, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "off", ProjectID: project.ID, kept: keptOf(t, o, plain.ID),
		PlatformCore: boolp(false), AutocompactTokens: n64(180_000), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask off: %v", err)
	}
	if off.PlatformCore != "" || off.AutocompactTokens != 180_000 {
		t.Fatalf("explicit beat config: core %q, window %d", off.PlatformCore, off.AutocompactTokens)
	}

	// A kind switch to a custom agent drops a stored window.
	window := int64(200_000)
	dropStaleAutocompact("aider", nil, &window)
	if window != 0 {
		t.Errorf("kind switch to custom kept window %d", window)
	}
}

// TestPlatformCoreKeepsTheIssue: a task on an issue keeps its issue lines in
// context while the filing protocol moves to the core; a task on no issue has
// no work tracking section at all.
func TestPlatformCoreKeepsTheIssue(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	iss, err := o.CreateIssue(ctx, project.ID, IssueInput{Title: strp("Cap the export size"), Status: issueStatusp(model.IssueTodo)})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	on, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "fix it", ProjectID: project.ID, IssueID: iss.ID,
		PlatformCore: boolp(true), Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask on issue: %v", err)
	}
	if !strings.Contains(on.Context, "## Work tracking\nThis task works on issue "+iss.Identifier) ||
		!strings.Contains(on.Context, "end with what was wrong, what changed and how it was verified.") ||
		strings.Contains(on.Context, "Work you find but should not do") {
		t.Fatalf("context on an issue:\n%s", on.Context)
	}
	if !strings.Contains(on.PlatformCore, "## Issues\nWork you find but should not do in this task") ||
		!strings.Contains(on.PlatformCore, "````delta-agent:issue\ntitle: ") {
		t.Fatalf("core lacks the filing protocol:\n%s", on.PlatformCore)
	}
	plain, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "fix it", ProjectID: project.ID,
		PlatformCore: boolp(true), Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if strings.Contains(plain.Context, "## Work tracking") || !strings.Contains(plain.PlatformCore, "## Issues") {
		t.Fatalf("plain task:\ncontext=%s\ncore has issues=%v", plain.Context, strings.Contains(plain.PlatformCore, "## Issues"))
	}
}

// TestStartTaskHoldsTheAgentUnderTheWindow: a started run's workspace carries
// the window as each agent reads it. Claude's variable outranks a window from
// settings; OpenCode's goes into its inline config for the session's model,
// the task's or OpenCode's default.
func TestStartTaskHoldsTheAgentUnderTheWindow(t *testing.T) {
	ctx := context.Background()
	start := func(t *testing.T, in CreateTaskInput) map[string]string {
		t.Helper()
		installFakeAgent(t, "opencode")
		o, _, fake := newPhase3Test(t, nil)
		o.opencodeAPI = (&fakeOpenCodeAPI{}).run
		repo := t.TempDir()
		project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("shop"), Path: strp(repo)})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		in.ProjectID = project.ID
		in.Prompt, in.RepoPath, in.Autostart = "do work", repo, boolp(false)
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if _, err := o.StartTask(ctx, view.ID); err != nil {
			t.Fatalf("StartTask: %v", err)
		}
		envs := fake.workspaceEnvs()
		if len(envs) != 1 {
			t.Fatalf("workspaces = %d", len(envs))
		}
		return envs[0]
	}
	limit := func(t *testing.T, cfg, provider, modelID string) int64 {
		t.Helper()
		var doc struct {
			Provider map[string]struct {
				Models map[string]struct {
					Limit struct {
						Input int64 `json:"input"`
					} `json:"limit"`
				} `json:"models"`
			} `json:"provider"`
		}
		if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
			t.Fatalf("config is not JSON: %v\n%s", err, cfg)
		}
		return doc.Provider[provider].Models[modelID].Limit.Input
	}

	t.Run("claude", func(t *testing.T) {
		env := start(t, CreateTaskInput{AgentKind: transcript.AgentClaude})
		if got := env[envClaudeCompactWindow]; got != fmt.Sprint(config.DefaultAutocompactTokens) {
			t.Fatalf("%s = %q", envClaudeCompactWindow, got)
		}
	})
	t.Run("opencode with a model, a mode and the core", func(t *testing.T) {
		n := int64(150_000)
		env := start(t, CreateTaskInput{AgentKind: transcript.AgentOpenCode, AgentModel: strp("opencode-go/glm-5.3"),
			PermissionMode: strp(model.PermissionEdit), PlatformCore: boolp(true), AutocompactTokens: &n})
		cfg := env[envOpenCodeConfigContent]
		if got := limit(t, cfg, "opencode-go", "glm-5.3"); got != n {
			t.Fatalf("limit.input = %d in %s", got, cfg)
		}
		if !strings.Contains(cfg, `"permission":`) {
			t.Fatalf("the mode's rules were lost: %s", cfg)
		}
		var doc struct {
			Instructions []string `json:"instructions"`
		}
		if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
			t.Fatalf("config is not JSON: %v\n%s", err, cfg)
		}
		if !slices.Equal(doc.Instructions, []string{platformCoreFile}) {
			t.Fatalf("instructions = %q in %s", doc.Instructions, cfg)
		}
		if _, ok := env[envClaudeCompactWindow]; ok {
			t.Fatal("an OpenCode run got Claude's variable")
		}
	})
	t.Run("opencode on its default model", func(t *testing.T) {
		env := start(t, CreateTaskInput{AgentKind: transcript.AgentOpenCode})
		if got := limit(t, env[envOpenCodeConfigContent], "opencode", "hy4-flash-free"); got != config.DefaultAutocompactTokens {
			t.Fatalf("limit.input = %d in %s", got, env[envOpenCodeConfigContent])
		}
	})
}
