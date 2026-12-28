//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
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

	for name, login := range map[string]*runLogin{"no held sign-in": nil, "an API key": {method: model.LoginAPIKey}} {
		if got := o.claudeStatusLineSetting(ctx, o.localHost(), task, run, login); got != nil {
			t.Errorf("%s = %v; want none", name, got)
		}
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
		got, ok := o.ClaudeRunReports(ctx)[DefaultClaudeAccountID]
		if !ok || len(got.Windows) != 2 || got.Windows[0].Percent != five || !got.At.Equal(at) {
			t.Fatalf("report = %+v, %v; want %v%% at %v", got, ok, five, at)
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
	if got := o.ClaudeRunReports(ctx); len(got) != 0 {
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
