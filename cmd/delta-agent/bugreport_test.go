package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// bugReportInstall is an installation in a temporary folder: a config.toml,
// and a database holding one task with an event. PATH holds nothing, so the
// checks ask no agent CLI and no forge for anything.
func bugReportInstall(t *testing.T, configText string) (cfgPath, dataDir string) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("DELTA_AGENT_LOG", "")
	dataDir = t.TempDir()
	cfgPath = filepath.Join(t.TempDir(), "config.toml")
	text := strings.ReplaceAll(configText, "DATA", dataDir)
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, dataDir
}

func TestCollectBugReport(t *testing.T) {
	cfgPath, dataDir := bugReportInstall(t, "[server]\ntoken = \"secret-operator-token\"\n[storage]\ndata_dir = \"DATA\"\n"+
		"[runtime]\nbackend = \"direct\"\nhost_socket = \"DATA/host.sock\"\n[support]\nissue_url = \"https://gitlab.example.com/g/p/-/issues\"\n")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	repo := filepath.Join(dataDir, "acme-secret-project")
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_bugreport1", Title: "Ship the Acme launch", Prompt: "Ship it",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, PermissionMode: "default", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{TaskID: "tsk_bugreport1", Type: "task.created",
		Payload: map[string]any{"title": "Ship the Acme launch", "agent": "claude"}}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if err := os.WriteFile(filepath.Join(dataDir, "server.log"),
		[]byte("level=INFO msg=started task=tsk_bugreport1 cwd="+repo+"\nlevel=INFO msg=other\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	b, effective, err := collectBugReport(ctx, cfgPath, "bugreport1", false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if b.Task == nil || b.Task.Task.ID != "tsk_bugreport1" || b.Doctor == nil || b.Config == nil {
		t.Fatalf("bundle = task %v, doctor %v, config %v; problems %v", b.Task, b.Doctor, b.Config, b.Problems)
	}
	if b.Environment.Source != "cli" || b.Environment.Backend != config.BackendDirect {
		t.Errorf("environment = %+v", b.Environment)
	}
	b.Generated, b.LogLines = now, 100
	var buf bytes.Buffer
	if err := bugreport.Write(&buf, b); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range z.File {
		rc, _ := f.Open()
		body, _ := io.ReadAll(rc)
		_ = rc.Close()
		_, name, _ := strings.Cut(f.Name, "/")
		files[name] = string(body)
	}
	for name, body := range files {
		for _, leak := range []string{"secret-operator-token", "Acme", "acme-secret-project", "gitlab.example.com"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s holds %q:\n%s", name, leak, body)
			}
		}
	}
	if !strings.Contains(files["logs/server.task.log"], "task=tsk_bugreport1") || files["task/events.jsonl"] == "" {
		t.Errorf("files = %v", files)
	}

	done := bugReportDone("/tmp/x.zip", int64(buf.Len()), b, effective, "")
	if !strings.Contains(done, "https://gitlab.example.com/g/p/-/issues/new?issue%5Bdescription%5D=") ||
		!strings.Contains(done, "task tsk_bugreport1 (its runs and timeline)") {
		t.Errorf("bug-report says:\n%s", done)
	}
	if strings.Contains(done, "will be public") {
		t.Errorf("a tracker of one's own is called public:\n%s", done)
	}
	effective.Support.IssueURL = config.PublicIssueURL
	done = bugReportDone("/tmp/x.zip", int64(buf.Len()), b, effective, "")
	notice, form := strings.Index(done, "The issue will be public"), strings.Index(done, config.PublicIssueURL+"/new?body=")
	if notice < 0 || form < notice {
		t.Errorf("the public tracker's form needs the notice before it:\n%s", done)
	}
	long := strings.Repeat("tasks hang ", 1000)
	done = bugReportDone("/tmp/x.zip", int64(buf.Len()), b, effective, long)
	if !strings.Contains(done, config.PublicIssueURL+"/new?body=&title=\n") || !strings.Contains(done, long+"\n\n**What happened**") ||
		!strings.Contains(done, "**Environment**") || !strings.Contains(done, "will be public") {
		t.Errorf("a title too long for the link must be printed to paste:\n%s", done)
	}
	effective.Support.IssueURL = ""
	if done = bugReportDone("/tmp/x.zip", int64(buf.Len()), b, effective, ""); !strings.Contains(done, "Paste this") || strings.Contains(done, "will be public") {
		t.Errorf("without a tracker, bug-report says:\n%s", done)
	}

	if _, _, err := collectBugReport(ctx, cfgPath, "tsk_nope", false, io.Discard); !errors.Is(err, bugreport.ErrTaskNotFound) {
		t.Errorf("a missing task: err = %v", err)
	}
}

func TestCollectBugReportBrokenConfig(t *testing.T) {
	cfgPath, _ := bugReportInstall(t, "[runtime]\nbackend = \"tmux\"\n[server]\ntoken = \"secret-operator-token\"\n")
	b, _, err := collectBugReport(context.Background(), cfgPath, "", false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if b.ConfigError == "" || !strings.Contains(b.ConfigText, "tmux") || b.Config != nil || b.Doctor == nil ||
		len(b.Doctor.Checks) != 1 || b.Doctor.Checks[0].ID != "server.config" {
		t.Fatalf("bundle = config error %q, checks %+v", b.ConfigError, b.Doctor)
	}
	var names []string
	for _, l := range b.Logs {
		names = append(names, l.Name)
	}
	if !strings.Contains(strings.Join(names, " "), "host.log") {
		t.Errorf("logs = %v, want the terminal host's among them", names)
	}
}
