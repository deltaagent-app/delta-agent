//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func statusLineInput(five, week, apiMS int) string {
	reset := time.Now().Add(time.Hour).Unix()
	return fmt.Sprintf(`{"session_name":"it's \\n $HOME","cost":{"total_api_duration_ms":%d},"rate_limits":{`+
		`"five_hour":{"used_percentage":%d,"resets_at":%d},"seven_day":{"used_percentage":%d,"resets_at":%d}}}`, apiMS, five, reset, week, reset)
}

func holdClaudeToken(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	if _, err := st.SetAgentLogin(context.Background(), store.AgentLoginRecord{
		Kind: "claude", Account: DefaultClaudeAccountID, Method: model.LoginOAuthToken, Sealed: "sealed", UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
}

func writeSettings(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The status line of a run on a held token saves its input and still shows
// what the user configured, with their options.
func TestClaudeStatusLineKeepsTheUsersOwn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := t.TempDir()
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	task := model.Task{ID: "tsk_line", AgentKind: "claude", RepoPath: repo}
	run := model.Run{ID: "run_line", AgentKind: "claude"}
	held := &runLogin{method: model.LoginOAuthToken}
	// Built once: a second call may fall in the next second and differ.
	input := statusLineInput(1, 2, 3)
	show := func(setting map[string]any) string {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", setting["command"].(string))
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	setting := o.claudeStatusLineSetting(ctx, o.localHost(), task, run, held)
	if setting == nil || show(setting) != "" {
		t.Fatalf("without a status line = %v", setting)
	}
	dir, err := o.toolCallsDir(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, statusLineRecord)
	if raw, err := os.ReadFile(record); err != nil || string(raw) != input {
		t.Fatalf("record = %q, %v", raw, err)
	}
	if info, err := os.Stat(record); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record = %v, %v; want owner-only", info, err)
	}

	writeSettings(t, filepath.Join(home, ".claude", "settings.json"), `{"statusLine":{"type":"command","command":"printf 'user: '; cat","padding":2}}`)
	setting = o.claudeStatusLineSetting(ctx, o.localHost(), task, run, held)
	if setting["padding"] != float64(2) || show(setting) != "user: "+input {
		t.Fatalf("the user's status line = %v, %q", setting, show(setting))
	}
	writeSettings(t, filepath.Join(repo, ".claude", "settings.json"), `{"statusLine":{"type":"command","command":"echo project"}}`)
	if got := show(o.claudeStatusLineSetting(ctx, o.localHost(), task, run, held)); got != "project\n" {
		t.Fatalf("the project's status line = %q", got)
	}
	// A pipe instead of a settings file must not hold the start.
	if err := syscall.Mkfifo(filepath.Join(repo, ".claude", "settings.local.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := show(o.claudeStatusLineSetting(ctx, o.localHost(), task, run, held)); got != "project\n" {
		t.Fatalf("beside a pipe = %q", got)
	}

	// A record it cannot save leaves the status line as it is.
	if err := os.RemoveAll(record); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := show(setting); got != "project\n" {
		t.Fatalf("without a record = %q", got)
	}

	// A run on the machine's own sign-in saves to a file of its own.
	if got := show(o.claudeStatusLineSetting(ctx, o.localHost(), task, run, nil)); got != "project\n" {
		t.Fatalf("on the machine's own sign-in = %q", got)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, statusLineOwnRecord)); err != nil || string(raw) != input {
		t.Fatalf("own record = %q, %v", raw, err)
	}
	if got := o.claudeStatusLineSetting(ctx, o.localHost(), task, run, &runLogin{method: model.LoginAPIKey}); got != nil {
		t.Errorf("an API key = %v; want none", got)
	}
	if got := o.claudeStatusLineSetting(ctx, o.localHost(), task, model.Run{ID: "run_x", AgentKind: "opencode"}, held); got != nil {
		t.Errorf("another agent = %v; want none", got)
	}
}

// The hook's settings file also holds the run's other settings: Claude Code
// reads only the last --settings it is given.
func TestToolHookFileHoldsOtherSettings(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	extra := map[string]any{"apiKeyHelper": "h", "statusLine": map[string]any{"type": "command", "command": "c"}}
	args := o.claudeToolHookArgsOn(context.Background(), o.localHost(),
		model.Run{ID: "run_extra", AgentKind: "claude", PermissionMode: model.PermissionAsk}, extra)
	if len(args) != 1 {
		t.Fatalf("args = %v", args)
	}
	raw, err := os.ReadFile(strings.TrimPrefix(args[0], "--settings="))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc["apiKeyHelper"] != "h" || doc["statusLine"] == nil || doc["hooks"] == nil {
		t.Fatalf("settings = %s, %v", raw, err)
	}
	if _, ok := extra["hooks"]; ok {
		t.Fatal("the caller's settings changed")
	}
}

// Every start on a held token passes one --settings with the status line.
func TestStartOnSetupTokenReportsUsage(t *testing.T) {
	for _, mode := range []string{model.PermissionAsk, model.PermissionReadOnly, model.PermissionFull} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			repo := newGitRepo(t)
			o, _, fake := newPhase3Test(t, nil)
			ctx := context.Background()
			if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
				t.Fatal(err)
			}
			createModeTask(t, o, "tsk_usage", repo, "claude", mode)
			view, err := o.StartTask(ctx, "tsk_usage")
			if err != nil || view.Task.Status == model.TaskFailed {
				t.Fatalf("StartTask = %+v, %v", view.Task, err)
			}
			// The fake runtime leaves the hook's --settings= out of its log.
			var docs []string
			args := fake.startArgs()[0]
			for i, a := range args {
				if a == "--settings" {
					docs = append(docs, args[i+1])
				}
			}
			runs, err := o.st.ListRuns(ctx, "tsk_usage")
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs = %v, %v", runs, err)
			}
			dir, err := o.toolCallsDir(runs[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, toolHookSettings)); err == nil {
				docs = append(docs, string(raw))
			}
			if len(docs) != 1 || !strings.Contains(docs[0], statusLineScript) {
				t.Fatalf("settings = %q in %q; want one with the status line", docs, args)
			}
		})
	}
}

// The sweep keeps an account's newest reading, also of a run that just ended,
// and only for the token it ran on.
func TestSweepCollectsClaudeRunUsage(t *testing.T) {
	o, st := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	const id = "tsk_run_usage"
	newRuleProject(t, o, id)
	holdClaudeToken(t, st, time.Now().Add(-time.Hour))
	runID := liveWebhookRun(t, o, id)
	dir, err := o.toolCallsDir(runID)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, statusLineRecord)
	at := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
	report := func(five, apiMS int, at time.Time) {
		t.Helper()
		writeSettings(t, record, statusLineInput(five, 40, apiMS))
		if err := os.Chtimes(record, at, at); err != nil {
			t.Fatal(err)
		}
		o.sweepToolCalls(ctx)
	}
	want := func(five float64, at time.Time) {
		t.Helper()
		got := o.ClaudeUsageRows(ctx)[0]
		if got.Status != limits.StatusOK || len(got.Windows) != 2 || got.Windows[0].Percent != five || !got.UpdatedAt.Equal(at) {
			t.Fatalf("row = %+v; want %v%% at %v", got, five, at)
		}
	}
	report(15, 100, at)
	want(15, at)
	report(16, 200, at.Add(time.Minute))
	want(16, at.Add(time.Minute))
	// The line is redrawn without an answer: the reading is as old as it was.
	report(16, 200, at.Add(5*time.Minute))
	want(16, at.Add(time.Minute))

	// The run ends; its folder goes, its last reading stays.
	writeSettings(t, record, statusLineInput(20, 41, 300))
	if err := os.Chtimes(record, at.Add(6*time.Minute), at.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.Status, run.EndedAt = model.RunEnded, &now
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	delete(o.active, id)
	o.mu.Unlock()
	o.sweepToolCalls(ctx)
	if dirExists(dir) {
		t.Fatal("the ended run's folder was kept")
	}
	want(20, at.Add(6*time.Minute))

	// Another token was stored since: the reading may be another account's.
	holdClaudeToken(t, st, time.Now().Add(time.Minute))
	if got := o.ClaudeUsageRows(ctx)[0]; got.Status == limits.StatusOK {
		t.Fatalf("after the token was replaced = %+v", got)
	}
}

// What a run's side writes is never waited for or trusted beyond its size.
func TestClaudeRunUsageIgnoresOddFiles(t *testing.T) {
	o, st := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	dir := t.TempDir()
	run := model.Run{ID: "run_odd", AgentKind: "claude", StartedAt: time.Now()}
	record := filepath.Join(dir, statusLineRecord)
	for name, write := range map[string]func() error{
		"pipe":    func() error { return syscall.Mkfifo(record, 0o600) },
		"link":    func() error { return os.Symlink("/dev/zero", record) },
		"garbage": func() error { return os.WriteFile(record, []byte("{"), 0o600) },
		"huge": func() error {
			return os.WriteFile(record, []byte(statusLineInput(1, 1, 1)+strings.Repeat(" ", statusLineRecordMax)), 0o600)
		},
	} {
		if err := write(); err != nil {
			t.Fatal(err)
		}
		o.collectClaudeRunUsage(ctx, o.localHost(), dir, run)
		if list, err := st.ListClaudeRunUsage(ctx); err != nil || len(list) != 0 {
			t.Errorf("%s = %+v, %v; want nothing stored", name, list, err)
		}
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
	}
}

// A reading of the machine's own sign-in shows while the config directory is
// signed in to the account it was made on, and no longer.
func TestOwnSignInShowsRunUsage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, st := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	signIn := func(account string) {
		t.Helper()
		writeSettings(t, filepath.Join(home, ".claude.json"), fmt.Sprintf(
			`{"oauthAccount":{"accountUuid":%q,"organizationUuid":"org","organizationType":"claude_max"}}`, account))
	}
	signIn("a")
	const id = "tsk_own_usage"
	newRuleProject(t, o, id)
	dir, err := o.toolCallsDir(liveWebhookRun(t, o, id))
	if err != nil {
		t.Fatal(err)
	}
	writeSettings(t, filepath.Join(dir, statusLineOwnRecord), statusLineInput(15, 40, 100))
	o.sweepToolCalls(ctx)
	row := func() limits.Provider { t.Helper(); return o.ClaudeUsageRows(ctx)[0] }
	if got := row(); got.Status != limits.StatusOK || got.Plan != "Max" || got.Windows[0].Percent != 15 {
		t.Fatalf("row = %+v; want the run's reading", got)
	}
	signIn("b")
	if got := row(); got.Status == limits.StatusOK {
		t.Fatalf("signed in to another account = %+v; want no reading", got)
	}
	signIn("a")
	if got := row(); got.Status != limits.StatusOK {
		t.Fatalf("signed in again = %+v", got)
	}
	holdClaudeToken(t, st, time.Now())
	if got := row(); got.Status == limits.StatusOK {
		t.Fatalf("with a held token = %+v; want no reading of the own sign-in", got)
	}
}

// A home of the sandbox can be signed in to another account than this machine.
// What its runs report belongs to that one, and this machine's Claude Code is
// not asked about them.
func TestSandboxHomeReportsItsOwnAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	writeSettings(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"accountUuid":"a","organizationUuid":"org"}}`)
	const id = "tsk_box_usage"
	newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	o.mu.Lock()
	ar := o.active[id]
	ar.run.Sandbox = &model.SandboxRecipe{Mounts: sandboxHome{}.mounts()}
	ar.task.Status, ar.run.LastActivityAt = model.TaskReview, time.Now()
	run := ar.run
	o.mu.Unlock()
	h := o.localHost().forRun(run)
	signIn := func(account string) {
		t.Helper()
		writeSettings(t, filepath.Join(h.home, ".claude.json"), fmt.Sprintf(`{"oauthAccount":{"accountUuid":%q,"organizationUuid":"org"}}`, account))
	}
	report := func(percent int) {
		t.Helper()
		dir, err := o.toolCallsDirOn(h, runID)
		if err != nil {
			t.Fatal(err)
		}
		writeSettings(t, filepath.Join(dir, statusLineOwnRecord), statusLineInput(percent, 40, percent))
		o.collectClaudeRunUsage(ctx, h, dir, run)
	}
	signIn("b")
	if asks := o.claudeUsageAsks(ctx, time.Now().Add(time.Hour)); len(asks) != 0 {
		t.Errorf("this machine is asked for a run in the sandbox: %v", asks)
	}
	report(15)
	if got := o.ClaudeUsageRows(ctx)[0]; got.Status == limits.StatusOK {
		t.Errorf("another account's usage shows for this machine: %+v", got)
	}
	signIn("a")
	report(16)
	if got := o.ClaudeUsageRows(ctx)[0]; got.Status != limits.StatusOK || got.Windows[0].Percent != 16 {
		t.Errorf("row = %+v; want the reading of the same account", got)
	}
}

// Claude Code is asked itself for a resting run that reported nothing, once.
func TestClaudeIsAskedWhenARunReportsNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	o.claudeUsageCommand = func(_ context.Context, runner, account string) ([]byte, error) {
		return []byte(`{"type":"assistant","usage_report":{"rate_limits":{"limits":[{"kind":"session","percent":7}]}}}`), nil
	}
	const id = "tsk_silent"
	newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	key := claudeUsageKey{"", DefaultClaudeAccountID}
	now := time.Now()
	set := func(status model.TaskStatus, active time.Time) {
		o.mu.Lock()
		o.active[id].task.Status, o.active[id].run.LastActivityAt = status, active
		o.mu.Unlock()
	}
	asks := func(what string, at time.Time, want int) {
		t.Helper()
		if got := o.claudeUsageAsks(ctx, at); len(got) != want || (want == 1 && got[0] != key) {
			t.Fatalf("%s: asks = %v, want %d", what, got, want)
		}
	}
	set(model.TaskRunning, now)
	asks("while it works", now.Add(time.Minute), 0)
	set(model.TaskReview, now)
	asks("just settled", now.Add(time.Second), 0)
	asks("at rest", now.Add(time.Minute), 1)
	if err := o.readClaudeUsage(ctx, key); err != nil {
		t.Fatal(err)
	}
	if got := o.ClaudeUsageRows(ctx)[0]; got.Status != limits.StatusOK || got.Windows[0].Percent != 7 {
		t.Fatalf("row = %+v; want what Claude Code answered", got)
	}
	asks("answered", now.Add(time.Hour), 0)
	set(model.TaskReview, now.Add(2*time.Minute))
	asks("a new turn soon after", now.Add(3*time.Minute), 0)
	asks("and later", now.Add(20*time.Minute), 1)

	// A run that ended meanwhile counts as well; one that reported does not.
	set(model.TaskRunning, now.Add(30*time.Minute))
	asks("working again", now.Add(31*time.Minute), 0)
	o.mu.Lock()
	ended := o.active[id]
	delete(o.active, id)
	o.mu.Unlock()
	asks("ended", now.Add(40*time.Minute), 1)
	o.mu.Lock()
	o.active[id] = ended
	o.mu.Unlock()
	o.runUsage.mu.Lock()
	o.runUsage.runs = map[string]claudeRunUsageSeen{runID: {reported: true}}
	o.runUsage.mu.Unlock()
	set(model.TaskReview, now.Add(time.Hour))
	asks("reported", now.Add(2*time.Hour), 0)

	// A setup token has no right to usage, so there is nothing to ask.
	o.runUsage.mu.Lock()
	o.runUsage.runs = nil
	o.runUsage.mu.Unlock()
	holdClaudeToken(t, st, now)
	asks("on a held token", now.Add(3*time.Hour), 0)
}

func TestChatUsageTap(t *testing.T) {
	tap := &chatUsageTap{}
	stream := `{"type":"system"}` + "\n" + strings.Repeat("x", 2*chatUsageLineMax) + "\n" +
		`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.25}}}}` + "\n{"
	for part := range slices.Chunk([]byte(stream), 1000) {
		if n, err := tap.Write(part); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	if len(tap.windows) != 1 || tap.windows[0].Percent != 25 {
		t.Fatalf("windows = %+v", tap.windows)
	}
}
