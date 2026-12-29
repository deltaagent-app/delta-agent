package bugreport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeTasks is a TaskReader over one task.
type fakeTasks struct {
	task     model.Task
	runs     []model.Run
	events   []model.TimelineEvent
	messages map[string][]model.Message
}

func (f *fakeTasks) GetTask(_ context.Context, id string) (*model.Task, error) {
	if id != f.task.ID {
		return nil, errors.New("store: get task: not found")
	}
	t := f.task
	return &t, nil
}

func (f *fakeTasks) ListRuns(context.Context, string) ([]model.Run, error) { return f.runs, nil }

func (f *fakeTasks) ListEvents(_ context.Context, _ string, limit int) ([]model.TimelineEvent, error) {
	if limit > 0 && len(f.events) > limit {
		return f.events[len(f.events)-limit:], nil
	}
	return f.events, nil
}

func (f *fakeTasks) ListMessages(_ context.Context, runID string, after int64, limit int) ([]model.Message, int64, error) {
	var out []model.Message
	for _, m := range f.messages[runID] {
		if m.Seq > after && len(out) < limit {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, after, nil
	}
	return out, out[len(out)-1].Seq, nil
}

func sampleTasks() *fakeTasks {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return &fakeTasks{
		task: model.Task{
			ID: "tsk_abc", Title: "Fix the Globex login", Prompt: "The login at globex breaks with my key",
			RepoPath: "/srv/clients/globex", AgentKind: "claude", Status: model.TaskReview,
			PermissionMode: "auto", Worktree: true, CreatedAt: at, UpdatedAt: at,
			Error: "agent exited: see /home/alice/.claude/log",
		},
		runs: []model.Run{{ID: "run_1", TaskID: "tsk_abc", Attempt: 1, AgentKind: "claude", AgentVersion: "2.1.3",
			Status: "ended", StartedAt: at, Branch: "platform/fix-the-globex-login", WorktreePath: "/w/tsk_abc",
			Usage: &model.Usage{Input: 100, Output: 20, Model: "opus"}}},
		events: []model.TimelineEvent{
			{ID: 1, TaskID: "tsk_abc", RunID: "run_1", Type: "task.created", CreatedAt: at, ActorID: "usr_1", ActorName: "Alice Smith",
				Payload: map[string]any{"title": "Fix the Globex login", "agent": "claude"}},
			{ID: 2, TaskID: "tsk_abc", RunID: "run_1", Type: "dialog.answered", CreatedAt: at,
				Payload: map[string]any{"question": "Run rm -rf build?", "answer": "yes", "kind": "permission"}},
			{ID: 3, TaskID: "tsk_abc", RunID: "run_1", Type: "run.failed", CreatedAt: at,
				Payload: map[string]any{"reason": "agent exited with status 1 in /home/alice/work/acme-app", "token": "abc123",
					"branch": "platform/fix-the-globex-login", "nested": map[string]any{"note": "a sentence with words"}}},
		},
		messages: map[string][]model.Message{"run_1": {
			{ID: "m1", RunID: "run_1", Seq: 1, Role: "user", Content: "Use ghp_secretsecret to push", CreatedAt: at},
			{ID: "m2", RunID: "run_1", Seq: 2, Role: "assistant", Content: "Pushed.", CreatedAt: at},
		}},
	}
}

// unzip reads a bundle into its files' names (without the top folder) and
// contents.
func unzip(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		_, name, ok := strings.Cut(f.Name, "/")
		if !ok || !strings.HasPrefix(f.Name, "delta-agent-bug-report-") {
			t.Fatalf("file %q is not in the bundle's folder", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[name] = string(body)
	}
	return out
}

func writeBundle(t *testing.T, b Bundle) map[string]string {
	t.Helper()
	var buf bytes.Buffer
	if err := Write(&buf, b); err != nil {
		t.Fatal(err)
	}
	return unzip(t, buf.Bytes())
}

func sampleBundle(t *testing.T, text bool) Bundle {
	t.Helper()
	dir := t.TempDir()
	server := filepath.Join(dir, "server.log")
	var log strings.Builder
	for i := range 30 {
		fmt.Fprintf(&log, "time=t%d level=INFO msg=http path=/api/dashboard\n", i)
	}
	log.WriteString(`level=INFO msg="agent started" run=run_1 agent=fix-the-globex-x3ok cwd=/srv/clients/globex` + "\n")
	log.WriteString("level=WARN msg=webhook url=https://hooks.slack.com/services/T/B/C\n")
	if err := os.WriteFile(server, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	task, err := ReadTask(context.Background(), sampleTasks(), "abc", text, maskShapes)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Server.Token = "hunter22hunter22"
	rep := health.Report{GeneratedAt: time.Now(), Facts: []health.Fact{{Label: "data", Value: "/home/alice/.local/share/delta-agent"}},
		Checks: []health.Check{{ID: "x", Status: health.Warn, Summary: "alice can become root", Detail: "see https://example.com/x"}}}
	rep.Summary = health.Summarize(rep.Checks)
	return Bundle{
		Generated: time.Date(2026, 12, 17, 15, 4, 5, 0, time.Local),
		Environment: Environment{Platform: "v1.2.3", Go: "go1.27", OS: "linux", Arch: "amd64", Backend: "direct",
			Agents: []Agent{{Kind: "claude", Version: "2.1.3", Compatibility: "ok"}, {Kind: "codex", Note: "not installed"}}},
		Doctor: &rep, Config: &cfg, Overrides: []string{"queue.max_concurrent"},
		Logs:     []LogFile{{Name: "server.log", Path: server}, {Name: "host.log", Path: filepath.Join(dir, "missing.log")}},
		LogLines: 10, Task: task, Redactor: testRedactor(),
	}
}

func TestWriteBundle(t *testing.T) {
	files := writeBundle(t, sampleBundle(t, false))
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	want := []string{"README.txt", "config.toml", "doctor.json", "doctor.txt", "environment.json", "logs/server.log",
		"logs/server.task.log", "report.md", "settings.txt", "task/events.jsonl", "task/task.json"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("files = %v, want %v", names, want)
	}
	all := strings.Join(func() []string {
		var out []string
		for _, body := range files {
			out = append(out, body)
		}
		return out
	}(), "\n")
	// Nothing private survives anywhere in the bundle.
	for _, leak := range []string{"hunter22", "Globex", "globex", "/home/alice", "alice", "ghp_secretsecret",
		"Alice Smith", "rm -rf", "hooks.slack.com", "example.com", "abc123", "fix-the-globex", "my key"} {
		if strings.Contains(all, leak) {
			t.Errorf("bundle holds %q", leak)
		}
	}
	// The log: its last lines, and those naming the task's run.
	if n := strings.Count(files["logs/server.log"], "\n"); n != 10 {
		t.Errorf("server.log has %d lines, want 10", n)
	}
	if !strings.Contains(files["logs/server.task.log"], "agent=[withheld] cwd=[project 2]") {
		t.Errorf("task log:\n%s", files["logs/server.task.log"])
	}
	// The task: settings kept, words withheld.
	var rec map[string]any
	if err := json.Unmarshal([]byte(files["task/task.json"]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["title"] != nil || rec["prompt"] != nil || rec["project"] != "[project 2]" || rec["permission_mode"] != "auto" ||
		rec["error"] != "agent exited: see ~/.claude/log" {
		t.Errorf("task.json = %s", files["task/task.json"])
	}
	events := strings.Split(strings.TrimSpace(files["task/events.jsonl"]), "\n")
	if len(events) != 3 {
		t.Fatalf("events = %v", events)
	}
	for i, want := range []string{
		`"by_person":true,"payload":{"agent":"claude","title":"[withheld: 20 characters]"}`,
		`"payload":{"answer":"[withheld: 3 characters]","kind":"permission","question":"[withheld: 17 characters]"}`,
		`"payload":{"branch":"[withheld: 29 characters]","nested":{"note":"[withheld: 21 characters]"},"reason":"agent exited with status 1 in [project 1]","token":"[redacted]"}`,
	} {
		if !strings.Contains(events[i], want) {
			t.Errorf("event %d = %s\nwant it to hold %s", i, events[i], want)
		}
	}
	if !strings.Contains(files["README.txt"], "[withheld: N characters]") ||
		!strings.Contains(files["report.md"], "Agents: claude 2.1.3, codex (not installed)") ||
		!strings.Contains(files["report.md"], "Bundle: `delta-agent-bug-report-20261217-150405.zip`") {
		t.Errorf("README:\n%s\nreport:\n%s", files["README.txt"], files["report.md"])
	}
	if !strings.Contains(files["doctor.txt"], "WARN  [user] can become root") || !strings.Contains(files["config.toml"], `token = "[redacted]"`) {
		t.Errorf("doctor:\n%s\nconfig:\n%s", files["doctor.txt"], files["config.toml"])
	}
}

// The checks of the Git sign-in name hosts, which a bundle leaves out.
func TestWriteBundleLeavesGitHostsOut(t *testing.T) {
	b := sampleBundle(t, false)
	const host = "git.globex.example"
	b.Doctor.Checks = append(b.Doctor.Checks, health.Check{
		ID: "tools.git_sign_in." + host, Status: health.Warn, Title: "Git sign-in to " + host,
		Summary:    "Git sign-in to " + host + " did not answer in time",
		SummaryMsg: &i18n.Msg{Code: "server.health.signIn.noAnswer", Params: map[string]any{"host": host}},
	})
	files := writeBundle(t, b)
	for name, body := range files {
		if strings.Contains(body, host) {
			t.Errorf("%s names the Git host", name)
		}
	}
	if !strings.Contains(files["doctor.txt"], "Git sign-in to [Git host] did not answer") {
		t.Errorf("doctor.txt: %s", files["doctor.txt"])
	}
}

func TestWriteBundleWithConversation(t *testing.T) {
	files := writeBundle(t, sampleBundle(t, true))
	msgs := files["task/messages.jsonl"]
	if !strings.Contains(msgs, `"content":"Use [token github] to push"`) || !strings.Contains(msgs, `"content":"Pushed."`) {
		t.Fatalf("messages.jsonl:\n%s", msgs)
	}
	if !strings.Contains(files["task/task.json"], `"title": "Fix the [project 2] login"`) &&
		!strings.Contains(files["task/task.json"], `"title": "Fix the Globex login"`) {
		t.Errorf("task.json lacks the title:\n%s", files["task/task.json"])
	}
	// Opted in, the timeline's text stays, still redacted.
	if !strings.Contains(files["task/events.jsonl"], `"question":"Run rm -rf build?"`) ||
		strings.Contains(files["task/events.jsonl"], "abc123") {
		t.Errorf("events:\n%s", files["task/events.jsonl"])
	}
	if !strings.Contains(files["README.txt"], "are included, as asked") {
		t.Errorf("README:\n%s", files["README.txt"])
	}
}

func TestWriteBundleWithBrokenConfig(t *testing.T) {
	b := sampleBundle(t, false)
	b.Config, b.Task, b.Doctor = nil, nil, nil
	b.ConfigText = "[runtime]\nbackend = \"tmux\"\n[server]\ntoken = \"hunter22hunter22\"\n"
	b.ConfigError = `config: runtime.backend "tmux" must be "herdr" or "direct"`
	b.DoctorNote = "The checks did not run."
	files := writeBundle(t, b)
	if !strings.Contains(files["config.toml"], "does not load") || !strings.Contains(files["config.toml"], `backend = "tmux"`) ||
		strings.Contains(files["config.toml"], "hunter22") {
		t.Errorf("config.toml:\n%s", files["config.toml"])
	}
	if files["doctor.txt"] != "The checks did not run.\n" {
		t.Errorf("doctor.txt = %q", files["doctor.txt"])
	}
	if _, ok := files["task/task.json"]; ok {
		t.Error("a bundle without a task has task.json")
	}
}

func TestReadTaskNotFound(t *testing.T) {
	_, err := ReadTask(context.Background(), sampleTasks(), "tsk_nope", false, nil)
	if !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("err = %v, want ErrTaskNotFound", err)
	}
}

func TestLogTailDropsAPartialFirstLine(t *testing.T) {
	text := strings.Repeat("x", 100) + "\nsecond\nthird\n"
	lines, err := lastLines(strings.NewReader(text), int64(len(text)), 20)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, ",") != "second,third" {
		t.Fatalf("lines = %q", lines)
	}
}

func TestLogsFrom(t *testing.T) {
	got := LogsFrom([]health.LogFile{
		{Label: "Server log", Path: "/d/server.log"},
		{Label: "Server log", Note: "stderr"},
		{Label: "Terminal host log", Path: "/d/host.log"},
		{Label: "herdr log", Path: "/x/herdr-server.log"},
		{Label: "again", Path: "/e/host.log"},
	})
	var names []string
	for _, l := range got {
		names = append(names, l.Name)
	}
	if strings.Join(names, " ") != "server.log host.log herdr-server.log host-2.log" {
		t.Fatalf("names = %v", names)
	}
}

func TestIssueFormURL(t *testing.T) {
	for _, tc := range []struct{ in, wantPath, titleKey, bodyKey string }{
		{"https://github.com/acme/platform/issues", "/acme/platform/issues/new", "title", "body"},
		{"https://github.com/acme/platform/issues/new/", "/acme/platform/issues/new", "title", "body"},
		{"https://gitlab.example.com/group/platform/-/issues", "/group/platform/-/issues/new", "issue[title]", "issue[description]"},
		{"https://codeberg.org/acme/platform/issues/new", "/acme/platform/issues/new", "title", "body"},
	} {
		raw := IssueFormURL(tc.in, "Tasks hang", "**Environment**\n- Delta Agent: v1")
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Path != tc.wantPath || q.Get(tc.titleKey) != "Tasks hang" || !strings.HasPrefix(q.Get(tc.bodyKey), "**Environment**") {
			t.Errorf("IssueFormURL(%q) = %s", tc.in, raw)
		}
	}
	for _, bad := range []string{"", "not a url", "ftp://x/issues", "/relative/issues"} {
		if got := IssueFormURL(bad, "t", "b"); got != "" {
			t.Errorf("IssueFormURL(%q) = %q, want empty", bad, got)
		}
	}
}

func TestIssueFormFits(t *testing.T) {
	const tracker = "https://github.com/acme/platform/issues"
	room := maxIssueFormLink - len(url.QueryEscape(IssueFormURL(tracker, "t", "")))
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"empty", "", true},
		{"at the limit", strings.Repeat("a", room), true},
		{"over the limit", strings.Repeat("a", room+1), false},
		// A line break is %0A in the link and %250A in the sign-in page's.
		{"encoded twice, at the limit", strings.Repeat("\n", room/5), true},
		{"encoded twice, over the limit", strings.Repeat("\n", room/5+1), false},
	} {
		if got := IssueFormFits(IssueFormURL(tracker, "t", tc.body)); got != tc.want {
			t.Errorf("%s: fits = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPublicTracker(t *testing.T) {
	for url, want := range map[string]bool{
		config.PublicIssueURL:                                       true,
		config.PublicIssueURL + "/new":                              true,
		"https://GitHub.com/DeltaAgent-app/delta-agent/issues/?a=b": true,
		"https://github.com/acme/delta-agent/issues":                false,
		"https://git.example.com/deltaagent-app/delta-agent/issues": false,
		"": false,
	} {
		if got := PublicTracker(url); got != want {
			t.Errorf("PublicTracker(%q) = %v, want %v", url, got, want)
		}
	}
}
