package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

func sp(s string) *string { return &s }

func bp(b bool) *bool { return &b }

func mustCreateConnection(t *testing.T, o *Orchestrator, in ConnectionInput) *model.Connection {
	t.Helper()
	c, err := o.CreateConnection(context.Background(), in)
	if err != nil {
		t.Fatalf("CreateConnection(%s): %v", *in.Name, err)
	}
	return c
}

func TestConnectionValidation(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	for name, in := range map[string]ConnectionInput{
		"no kind":             {Name: sp("x"), Command: sp("srv")},
		"bad kind":            {Name: sp("x"), Kind: sp("grpc")},
		"bad name":            {Name: sp("Bad Name"), Kind: sp("api")},
		"stdio no command":    {Name: sp("x"), Kind: sp("mcp"), Transport: sp("stdio")},
		"http no url":         {Name: sp("x"), Kind: sp("mcp"), Transport: sp("http")},
		"http ftp url":        {Name: sp("x"), Kind: sp("mcp"), URL: sp("ftp://example.com")},
		"bad transport":       {Name: sp("x"), Kind: sp("mcp"), Transport: sp("ws"), URL: sp("https://x.example")},
		"headers on stdio":    {Name: sp("x"), Kind: sp("mcp"), Command: sp("srv"), Headers: map[string]*string{"A": sp("b")}},
		"env on http":         {Name: sp("x"), Kind: sp("mcp"), URL: sp("https://x.example"), Env: map[string]*string{"A": sp("b")}},
		"headers on api":      {Name: sp("x"), Kind: sp("api"), Headers: map[string]*string{"A": sp("b")}},
		"reserved env":        {Name: sp("x"), Kind: sp("api"), Env: map[string]*string{"DELTA_AGENT_TOKEN": sp("b")}},
		"reserved path":       {Name: sp("x"), Kind: sp("api"), Env: map[string]*string{"path": sp("b")}},
		"bad env name":        {Name: sp("x"), Kind: sp("api"), Env: map[string]*string{"1A": sp("b")}},
		"bad header name":     {Name: sp("x"), Kind: sp("mcp"), URL: sp("https://x.example"), Headers: map[string]*string{"A B": sp("b")}},
		"multiline header":    {Name: sp("x"), Kind: sp("mcp"), URL: sp("https://x.example"), Headers: map[string]*string{"A": sp("b\nc")}},
		"multiline command":   {Name: sp("x"), Kind: sp("mcp"), Command: sp("srv\nrm")},
		"api bad url scheme":  {Name: sp("x"), Kind: sp("api"), URL: sp("file:///etc")},
		"auto-approve on api": {Name: sp("x"), Kind: sp("api"), AutoApproveTools: bp(true)},
	} {
		if _, err := o.CreateConnection(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	// The transport is inferred, and a duplicate name is its own error.
	c := mustCreateConnection(t, o, ConnectionInput{Name: sp("files"), Kind: sp("mcp"), Command: sp("files-mcp")})
	if c.Transport != model.TransportStdio || !c.Enabled || c.Args == nil {
		t.Fatalf("inferred = %+v", c)
	}
	var dup *DuplicateNameError
	if _, err := o.CreateConnection(ctx, ConnectionInput{Name: sp("files"), Kind: sp("api")}); !errors.As(err, &dup) {
		t.Fatalf("duplicate err = %v", err)
	}

	// Two API connections cannot set the same variable.
	mustCreateConnection(t, o, ConnectionInput{Name: sp("stripe"), Kind: sp("api"), Env: map[string]*string{"API_KEY": sp("a")}})
	if _, err := o.CreateConnection(ctx, ConnectionInput{
		Name: sp("other"), Kind: sp("api"), Env: map[string]*string{"API_KEY": sp("b")},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("api env clash err = %v", err)
	}
}

func TestConnectionValuesAreSealedAndWriteOnly(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const token, header = "ghp-very-secret-token", "Bearer hdr-very-secret"
	c := mustCreateConnection(t, o, ConnectionInput{
		Name: sp("github"), Description: sp("GitHub issues"), Kind: sp("mcp"),
		Command: sp("github-mcp"), Args: &[]string{"stdio"},
		Env: map[string]*string{"GITHUB_TOKEN": sp(token), "GH_HOST": sp("github.com")},
	})
	if got := strings.Join(c.EnvKeys, ","); got != "GH_HOST,GITHUB_TOKEN" {
		t.Fatalf("env keys = %s", got)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatalf("connection JSON carries the value: %s", raw)
	}
	rec, err := st.GetConnection(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.SealedEnv, "v1:") || strings.Contains(rec.SealedEnv, token) {
		t.Fatalf("stored env is not sealed: %q", rec.SealedEnv)
	}
	keyPath := filepath.Join(o.stateDir(), secretbox.KeyFile)
	if fi, err := os.Stat(keyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file %s: %v, %v", keyPath, fi, err)
	}

	// PATCH merges: a string sets, null removes, absent keeps.
	updated, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{
		Env: map[string]*string{"GH_HOST": nil, "EXTRA": sp("1")},
	})
	if err != nil {
		t.Fatalf("UpdateConnection: %v", err)
	}
	if got := strings.Join(updated.EnvKeys, ","); got != "EXTRA,GITHUB_TOKEN" {
		t.Fatalf("merged env keys = %s", got)
	}
	if updated.Env["GITHUB_TOKEN"] != token {
		t.Fatal("an untouched value was lost")
	}

	// Switching to http drops env and takes headers.
	updated, err = o.UpdateConnection(ctx, c.ID, ConnectionInput{
		Transport: sp("http"), URL: sp("https://api.githubcopilot.com/mcp/"),
		Headers: map[string]*string{"Authorization": sp(header)},
	})
	if err != nil {
		t.Fatalf("switch to http: %v", err)
	}
	if len(updated.EnvKeys) != 0 || updated.Command != "" || len(updated.HeaderKeys) != 1 {
		t.Fatalf("after switch = %+v", updated)
	}

	// The audit trail names keys, never values.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range events {
		if e.Type != "connection.changed" {
			continue
		}
		seen++
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), token) || strings.Contains(string(b), header) {
			t.Fatalf("timeline carries a value: %s", b)
		}
	}
	if seen != 3 {
		t.Fatalf("connection.changed events = %d, want 3", seen)
	}
}

func TestConnectionUnreadableWithAnotherKey(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	c := mustCreateConnection(t, o, ConnectionInput{
		Name: sp("api1"), Kind: sp("api"), Env: map[string]*string{"K": sp("v")},
	})
	// Another instance key cannot open the stored values.
	key := make([]byte, 32)
	key[0] = 1
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	o.vault.mu.Lock()
	o.vault.box = box
	o.vault.mu.Unlock()
	got, err := o.GetConnection(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Unreadable || len(got.EnvKeys) != 0 {
		t.Fatalf("connection under another key = %+v", got)
	}
	// An edit that leaves env alone keeps the sealed blob.
	before, _ := st.GetConnection(ctx, c.ID)
	if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Description: sp("still here")}); err != nil {
		t.Fatal(err)
	}
	after, _ := st.GetConnection(ctx, c.ID)
	if after.SealedEnv != before.SealedEnv {
		t.Fatal("an unreadable value was erased by an unrelated edit")
	}
}

func TestProjectConnectionOptOut(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	c := mustCreateConnection(t, o, ConnectionInput{
		Name: sp("linear"), Description: sp("Issue tracker"), Kind: sp("api"),
		URL: sp("https://api.linear.app"), Env: map[string]*string{"LINEAR_API_KEY": sp("lin_123")},
	})

	section, err := o.connectionsSection(ctx, p.ID, transcript.AgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Connections", "linear (API: https://api.linear.app; credentials in $LINEAR_API_KEY): Issue tracker"} {
		if !strings.Contains(section, want) {
			t.Fatalf("section lacks %q:\n%s", want, section)
		}
	}
	if strings.Contains(section, "lin_123") {
		t.Fatal("the context carries a credential value")
	}

	got, err := o.SetProjectConnection(ctx, p.ID, c.ID, false)
	if err != nil {
		t.Fatalf("opt out: %v", err)
	}
	if len(got.DisabledProjects) != 1 || got.DisabledProjects[0] != p.ID {
		t.Fatalf("disabled projects = %v", got.DisabledProjects)
	}
	if section, err = o.connectionsSection(ctx, p.ID, transcript.AgentClaude); err != nil || section != "" {
		t.Fatalf("opted-out section = %q, %v", section, err)
	}
	if _, err := o.SetProjectConnection(ctx, "prj_missing", c.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project err = %v", err)
	}
	if _, err := o.SetProjectConnection(ctx, p.ID, "con_missing", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown connection err = %v", err)
	}
	if got, err = o.SetProjectConnection(ctx, p.ID, c.ID, true); err != nil || len(got.DisabledProjects) != 0 {
		t.Fatalf("opt back in = %+v, %v", got, err)
	}

	// A connection switched off instance-wide is gone from every project.
	if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Enabled: new(bool)}); err != nil {
		t.Fatal(err)
	}
	if section, err = o.connectionsSection(ctx, p.ID, transcript.AgentClaude); err != nil || section != "" {
		t.Fatalf("disabled section = %q, %v", section, err)
	}
}

// launchFixture is a project with one connection of every shape.
func launchFixture(t *testing.T) (*Orchestrator, *model.Project) {
	t.Helper()
	o, _ := newTestOrchestrator(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("files"), Kind: sp("mcp"), Command: sp("files-mcp"), Args: &[]string{"--root", "/srv"},
		Env: map[string]*string{"FILES_TOKEN": sp("stdio-secret")},
	})
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("remote"), Kind: sp("mcp"), URL: sp("https://mcp.example.com/mcp"),
		Headers: map[string]*string{"Authorization": sp("Bearer header-secret")},
	})
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("legacy"), Kind: sp("mcp"), Transport: sp("sse"), URL: sp("https://old.example.com/sse"),
	})
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("stripe"), Kind: sp("api"), Env: map[string]*string{"STRIPE_KEY": sp("sk-api-secret")},
	})
	return o, p
}

func launchRun(kind string) model.Run {
	return model.Run{ID: "run_" + kind, TaskID: "tsk_" + kind, AgentKind: kind}
}

func assertPrivateFile(t *testing.T, path string) map[string]any {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode = %v, want 0600", path, fi.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc
}

func TestPrepareConnectionsClaude(t *testing.T) {
	o, p := launchFixture(t)
	ctx := context.Background()
	task := model.Task{ID: "tsk_claude", ProjectID: p.ID, AgentKind: transcript.AgentClaude}
	rc := o.prepareConnections(ctx, task, launchRun(transcript.AgentClaude))
	if len(rc.args) != 1 || !strings.HasPrefix(rc.args[0], "--mcp-config=") {
		t.Fatalf("args = %v", rc.args)
	}
	path := strings.TrimPrefix(rc.args[0], "--mcp-config=")
	doc := assertPrivateFile(t, path)
	servers := doc["mcpServers"].(map[string]any)
	if len(servers) != 3 {
		t.Fatalf("servers = %v", servers)
	}
	files := servers["files"].(map[string]any)
	if files["type"] != "stdio" || files["command"] != "files-mcp" || files["env"].(map[string]any)["FILES_TOKEN"] != "stdio-secret" {
		t.Fatalf("files = %v", files)
	}
	remote := servers["remote"].(map[string]any)
	if remote["type"] != "http" || remote["headers"].(map[string]any)["Authorization"] != "Bearer header-secret" {
		t.Fatalf("remote = %v", remote)
	}
	if rc.env["STRIPE_KEY"] != "sk-api-secret" {
		t.Fatalf("api env = %v", rc.env)
	}
	if got := strings.Join(rc.loaded, ","); got != "stripe,files,legacy,remote" {
		t.Fatalf("loaded = %s", got)
	}

	// With nothing left to load the file is emptied and no flag is passed.
	conns, err := o.ListConnections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conns {
		if err := o.DeleteConnection(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	rc = o.prepareConnections(ctx, task, launchRun(transcript.AgentClaude))
	if len(rc.args) != 0 || len(rc.env) != 0 {
		t.Fatalf("empty run = %+v", rc)
	}
	doc = assertPrivateFile(t, path)
	if servers := doc["mcpServers"].(map[string]any); len(servers) != 0 {
		t.Fatalf("emptied file still lists %v", servers)
	}
}

func TestPrepareConnectionsOpenCode(t *testing.T) {
	o, p := launchFixture(t)
	task := model.Task{ID: "tsk_oc", ProjectID: p.ID, AgentKind: transcript.AgentOpenCode}
	rc := o.prepareConnections(context.Background(), task, launchRun(transcript.AgentOpenCode))
	if len(rc.args) != 0 {
		t.Fatalf("args = %v", rc.args)
	}
	path := rc.env["OPENCODE_CONFIG"]
	if path == "" {
		t.Fatalf("env = %v", rc.env)
	}
	doc := assertPrivateFile(t, path)
	servers := doc["mcp"].(map[string]any)
	files := servers["files"].(map[string]any)
	cmd, _ := json.Marshal(files["command"])
	if files["type"] != "local" || string(cmd) != `["files-mcp","--root","/srv"]` ||
		files["environment"].(map[string]any)["FILES_TOKEN"] != "stdio-secret" {
		t.Fatalf("files = %v", files)
	}
	if servers["remote"].(map[string]any)["type"] != "remote" || servers["legacy"] == nil {
		t.Fatalf("servers = %v", servers)
	}
}

func TestPrepareConnectionsCodexKeepsValuesOutOfArgv(t *testing.T) {
	o, p := launchFixture(t)
	task := model.Task{ID: "tsk_codex", ProjectID: p.ID, AgentKind: transcript.AgentCodex}
	rc := o.prepareConnections(context.Background(), task, launchRun(transcript.AgentCodex))
	argv := strings.Join(rc.args, " ")
	for _, secret := range []string{"stdio-secret", "header-secret", "sk-api-secret"} {
		if strings.Contains(argv, secret) {
			t.Fatalf("argv carries %s: %s", secret, argv)
		}
	}
	for _, want := range []string{
		`mcp_servers.files.command="files-mcp"`,
		`mcp_servers.files.args=["--root","/srv"]`,
		`mcp_servers.files.env_vars=["FILES_TOKEN"]`,
		`mcp_servers.remote.url="https://mcp.example.com/mcp"`,
		`mcp_servers.remote.env_http_headers={"Authorization"="DELTA_AGENT_MCP_REMOTE_H0"}`,
	} {
		if !strings.Contains(argv, want) {
			t.Fatalf("argv lacks %s: %s", want, argv)
		}
	}
	if strings.Contains(argv, "legacy") {
		t.Fatalf("codex was given the sse server: %s", argv)
	}
	if rc.env["FILES_TOKEN"] != "stdio-secret" || rc.env["DELTA_AGENT_MCP_REMOTE_H0"] != "Bearer header-secret" ||
		rc.env["STRIPE_KEY"] != "sk-api-secret" {
		t.Fatalf("env = %v", rc.env)
	}
	if len(rc.skipped) != 1 || rc.skipped[0]["name"] != "legacy" {
		t.Fatalf("skipped = %v", rc.skipped)
	}
}

func TestPrepareConnectionsCustomAgentGetsAPIOnly(t *testing.T) {
	o, p := launchFixture(t)
	setConfig(o, func(c *config.Config) { c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "aider")} })
	task := model.Task{ID: "tsk_aider", ProjectID: p.ID, AgentKind: "aider"}
	rc := o.prepareConnections(context.Background(), task, launchRun("aider"))
	if len(rc.args) != 0 || len(rc.env) != 1 || rc.env["STRIPE_KEY"] == "" || len(rc.skipped) != 3 {
		t.Fatalf("custom agent run = %+v", rc)
	}
	section, err := o.connectionsSection(context.Background(), p.ID, "aider")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(section, "stripe") || strings.Contains(section, "files") {
		t.Fatalf("custom agent section:\n%s", section)
	}
}

func TestPrepareConnectionsAutoApproveTools(t *testing.T) {
	o, p := launchFixture(t)
	ctx := context.Background()
	conns, err := o.ListConnections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conns {
		if c.AutoApproveTools {
			t.Fatalf("%s is auto-approved by default", c.Name)
		}
		if c.Name == "files" || c.Name == "legacy" {
			if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{AutoApproveTools: bp(true)}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Claude: one --allowedTools flag naming each approved server.
	rc := o.prepareConnections(ctx, model.Task{ID: "tsk_claude", ProjectID: p.ID}, launchRun(transcript.AgentClaude))
	if len(rc.args) != 2 || rc.args[1] != "--allowedTools=mcp__files,mcp__legacy" {
		t.Fatalf("claude args = %v", rc.args)
	}
	if got := strings.Join(rc.autoApproved, ","); got != "files,legacy" {
		t.Fatalf("claude auto-approved = %s", got)
	}

	// OpenCode: a permission rule per approved server in the merged config.
	rc = o.prepareConnections(ctx, model.Task{ID: "tsk_oc", ProjectID: p.ID}, launchRun(transcript.AgentOpenCode))
	doc := assertPrivateFile(t, rc.env["OPENCODE_CONFIG"])
	perm, _ := json.Marshal(doc["permission"])
	if string(perm) != `{"files_*":"allow","legacy_*":"allow"}` {
		t.Fatalf("opencode permission = %s", perm)
	}

	// Codex: the server's approval mode, and none for the others. Codex has
	// no sse transport, so legacy is skipped and not reported as approved.
	rc = o.prepareConnections(ctx, model.Task{ID: "tsk_codex", ProjectID: p.ID}, launchRun(transcript.AgentCodex))
	argv := strings.Join(rc.args, " ")
	if !strings.Contains(argv, `mcp_servers.files.default_tools_approval_mode="approve"`) ||
		strings.Contains(argv, "mcp_servers.remote.default_tools_approval_mode") {
		t.Fatalf("codex argv = %s", argv)
	}
	if got := strings.Join(rc.autoApproved, ","); got != "files" {
		t.Fatalf("codex auto-approved = %s", got)
	}
	events, err := o.st.ListEvents(ctx, "tsk_codex", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "connections.loaded" {
			got, _ := json.Marshal(ev.Payload["auto_approved"])
			found = string(got) == `["files"]`
		}
	}
	if !found {
		t.Fatalf("no connections.loaded event with auto_approved: %+v", events)
	}
	if got := autoApprovedStatus([]string{"files", "legacy"}).text; got !=
		"Started with auto-approved tools from MCP connections files, legacy: the agent calls them without asking." {
		t.Fatalf("status = %q", got)
	}

	// Switching it off again drops the flag; turning an mcp connection into
	// an api one clears it.
	for _, c := range conns {
		switch c.Name {
		case "files":
			if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{AutoApproveTools: bp(false)}); err != nil {
				t.Fatal(err)
			}
		case "legacy":
			got, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Kind: sp("api"), URL: sp("")})
			if err != nil {
				t.Fatal(err)
			}
			if got.AutoApproveTools {
				t.Fatalf("api connection kept auto_approve_tools: %+v", got)
			}
		}
	}
	rc = o.prepareConnections(ctx, model.Task{ID: "tsk_claude2", ProjectID: p.ID}, launchRun(transcript.AgentClaude))
	if len(rc.args) != 1 || len(rc.autoApproved) != 0 {
		t.Fatalf("after switching off: args = %v, approved = %v", rc.args, rc.autoApproved)
	}
}

func TestTOMLString(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:      `"plain"`,
		`a"b\c`:      `"a\"b\\c"`,
		"tab\there":  `"tab\there"`,
		"bell\a":     `"bell\u0007"`,
		"line\nnext": `"line\nnext"`,
	} {
		if got := tomlString(in); got != want {
			t.Errorf("tomlString(%q) = %s, want %s", in, got, want)
		}
	}
}

// --- secrets -----------------------------------------------------------------

func secretTask(t *testing.T, o *Orchestrator, st *store.Store, projectID, id string, status model.TaskStatus) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, ProjectID: projectID, Title: "t " + id, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: transcript.AgentClaude, Status: status,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecretCRUD(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	const value = "sk_live_very_secret"

	for name, in := range map[string]SecretInput{
		"bad name":   {Name: sp("1KEY"), Value: sp("v")},
		"space":      {Name: sp("MY KEY"), Value: sp("v")},
		"no value":   {Name: sp("KEY")},
		"empty":      {Name: sp("KEY"), Value: sp("")},
		"too large":  {Name: sp("KEY"), Value: sp(strings.Repeat("x", maxSecretValue+1))},
		"long descr": {Name: sp("KEY"), Value: sp("v"), Description: sp(strings.Repeat("d", maxSecretDescription+1))},
	} {
		if _, err := o.CreateSecret(ctx, p.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := o.CreateSecret(ctx, "", SecretInput{Name: sp("KEY"), Value: sp("v")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no project err = %v", err)
	}
	if _, err := o.CreateSecret(ctx, "prj_missing", SecretInput{Name: sp("KEY"), Value: sp("v")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project err = %v", err)
	}

	s, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("STRIPE_KEY"), Description: sp("Live payments"), Value: sp(value)})
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), value) || s.Unreadable {
		t.Fatalf("secret view = %s", raw)
	}
	rec, err := st.GetSecret(ctx, s.ID)
	if err != nil || strings.Contains(rec.SealedValue, value) || !strings.HasPrefix(rec.SealedValue, "v1:") {
		t.Fatalf("stored value is not sealed: %q, %v", rec.SealedValue, err)
	}
	var dup *DuplicateNameError
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("stripe_key"), Value: sp("v")}); !errors.As(err, &dup) {
		t.Fatalf("duplicate err = %v", err)
	}

	// Updating without a value keeps it; with one replaces it.
	updated, err := o.UpdateSecret(ctx, s.ID, SecretInput{AlwaysAsk: new(bool), Description: sp("Test mode")})
	if err != nil || updated.Description != "Test mode" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if after, _ := st.GetSecret(ctx, s.ID); after.SealedValue != rec.SealedValue {
		t.Fatal("an update without a value changed it")
	}
	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Value: sp("")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty value update err = %v", err)
	}
	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Value: sp("rotated")}); err != nil {
		t.Fatal(err)
	}
	if after, _ := st.GetSecret(ctx, s.ID); after.SealedValue == rec.SealedValue {
		t.Fatal("a new value was not stored")
	}

	list, err := o.ListSecrets(ctx, p.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListSecrets = %+v, %v", list, err)
	}
	if err := o.DeleteSecret(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.GetSecret(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted err = %v", err)
	}
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), value) || strings.Contains(string(b), "rotated") {
			t.Fatalf("timeline carries a value: %s %s", e.Type, b)
		}
	}
}

func TestSecretConsentFlow(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("OPEN_KEY"), Value: sp("open-value")}); err != nil {
		t.Fatal(err)
	}
	ask := true
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("PROD_DB"), Value: sp("prod-value"), AlwaysAsk: &ask}); err != nil {
		t.Fatal(err)
	}
	const taskID = "tsk_consent"
	secretTask(t, o, st, p.ID, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_consent", TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	consentCode := func(err error) string {
		var ce *ConsentError
		if errors.As(err, &ce) {
			return ce.Code
		}
		return ""
	}

	// A secret that does not ask is readable at once, by any case of its name.
	if v, err := o.ReadTaskSecret(ctx, Human, taskID, "open_key"); err != nil || v != "open-value" {
		t.Fatalf("open read = %q, %v", v, err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, taskID, "NOPE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown secret err = %v", err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, taskID, "PROD_DB"); consentCode(err) != ConsentRequired {
		t.Fatalf("unasked read err = %v", err)
	}
	if access, created, err := o.RequestTaskSecret(ctx, taskID, "OPEN_KEY", "why not"); err != nil || created || access.Access != model.SecretAvailable {
		t.Fatalf("request for an open secret = %+v, %v, %v", access, created, err)
	}
	if _, _, err := o.RequestTaskSecret(ctx, taskID, "PROD_DB", "  "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank reason err = %v", err)
	}

	access, created, err := o.RequestTaskSecret(ctx, taskID, "PROD_DB", "run the migration check")
	if err != nil || !created || access.Access != model.SecretPending || access.Request == nil {
		t.Fatalf("request = %+v, %v, %v", access, created, err)
	}
	reqID := access.Request.ID
	if again, created, err := o.RequestTaskSecret(ctx, taskID, "PROD_DB", "again"); err != nil || created || again.Request.ID != reqID {
		t.Fatalf("second request = %+v, %v, %v", again, created, err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, taskID, "PROD_DB"); consentCode(err) != ConsentPending {
		t.Fatalf("pending read err = %v", err)
	}
	view, err := o.GetTask(ctx, taskID)
	if err != nil || view.PendingSecretRequests != 1 || len(view.SecretRequests) != 1 {
		t.Fatalf("task view = %d pending, %d requests, %v", view.PendingSecretRequests, len(view.SecretRequests), err)
	}
	list, err := o.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		if v.ID == taskID && v.PendingSecretRequests != 1 {
			t.Fatalf("list view pending = %d", v.PendingSecretRequests)
		}
	}
	dash, err := o.Dashboard(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash.Active) != 1 || dash.Active[0].TaskID != taskID || dash.Active[0].PendingSecretRequests != 1 {
		t.Fatalf("dashboard active = %+v", dash.Active)
	}

	// Approve. No live agent here, so it is not told.
	decision, err := o.DecideSecretRequest(ctx, reqID, DecisionApprove)
	if err != nil || decision.Request.Status != model.SecretRequestApproved || decision.Notified {
		t.Fatalf("approve = %+v, %v", decision, err)
	}
	if _, err := o.DecideSecretRequest(ctx, reqID, DecisionDeny); !errors.Is(err, ErrConflict) {
		t.Fatalf("deny after approve err = %v", err)
	}
	for i := 0; i < 3; i++ {
		if v, err := o.ReadTaskSecret(ctx, Human, taskID, "PROD_DB"); err != nil || v != "prod-value" {
			t.Fatalf("approved read = %q, %v", v, err)
		}
	}
	accesses, err := o.TaskSecrets(ctx, taskID)
	if err != nil || len(accesses) != 2 || accesses[1].Name != "PROD_DB" || accesses[1].Access != model.SecretApproved {
		t.Fatalf("task secrets = %+v, %v", accesses, err)
	}

	// Approval does not reach another task of the project.
	secretTask(t, o, st, p.ID, "tsk_other", model.TaskRunning)
	if _, err := o.ReadTaskSecret(ctx, Human, "tsk_other", "PROD_DB"); consentCode(err) != ConsentRequired {
		t.Fatalf("other task read err = %v", err)
	}

	// Revoke, then a fresh request that is denied.
	if _, err := o.DecideSecretRequest(ctx, reqID, DecisionRevoke); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, taskID, "PROD_DB"); consentCode(err) != ConsentRequired {
		t.Fatalf("revoked read err = %v", err)
	}
	access, _, err = o.RequestTaskSecret(ctx, taskID, "PROD_DB", "one more time")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DecideSecretRequest(ctx, access.Request.ID, DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, taskID, "PROD_DB"); consentCode(err) != ConsentDenied {
		t.Fatalf("denied read err = %v", err)
	}
	if _, err := o.DecideSecretRequest(ctx, access.Request.ID, "maybe"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad decision err = %v", err)
	}

	// The timeline names secrets, records one use per run and secret, and
	// never carries a value.
	events, err := st.ListEvents(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range events {
		counts[e.Type]++
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), "prod-value") || strings.Contains(string(b), "open-value") {
			t.Fatalf("timeline carries a value: %s %s", e.Type, b)
		}
	}
	for typ, want := range map[string]int{
		"secret.used": 2, "secret.requested": 2, "secret.approved": 1, "secret.revoked": 1, "secret.denied": 1,
	} {
		if counts[typ] != want {
			t.Errorf("%s events = %d, want %d (all: %v)", typ, counts[typ], want, counts)
		}
	}

	// A task without a working agent gets nothing.
	secretTask(t, o, st, p.ID, "tsk_done", model.TaskDone)
	if _, err := o.ReadTaskSecret(ctx, Human, "tsk_done", "OPEN_KEY"); !errors.Is(err, ErrTaskNotLive) {
		t.Fatalf("done task read err = %v", err)
	}
	if _, _, err := o.RequestTaskSecret(ctx, "tsk_done", "PROD_DB", "late"); !errors.Is(err, ErrTaskNotLive) {
		t.Fatalf("done task request err = %v", err)
	}
}

func TestDeleteSecretRevokesItsRequests(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	ask := true
	s, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("TOKEN"), Value: sp("v"), AlwaysAsk: &ask})
	if err != nil {
		t.Fatal(err)
	}
	secretTask(t, o, st, p.ID, "tsk_del", model.TaskRunning)
	access, _, err := o.RequestTaskSecret(ctx, "tsk_del", "TOKEN", "need it")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteSecret(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	req, err := st.GetSecretRequest(ctx, access.Request.ID)
	if err != nil || req.Status != model.SecretRequestRevoked {
		t.Fatalf("request after delete = %+v, %v", req, err)
	}
	if _, err := o.DecideSecretRequest(ctx, req.ID, DecisionApprove); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve after delete err = %v", err)
	}
}

func TestSecretsSectionListsNamesNotValues(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	// Without a secret the agent still learns where a credential belongs, and
	// how to read one that is added while it works.
	const noAsking = "read it without asking"
	empty, err := o.secretsSection(ctx, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Secrets", "None is stored for this task yet", "/secrets/NAME",
		"the project's Connections page", "Never suggest a project file",
	} {
		if !strings.Contains(empty, want) {
			t.Fatalf("section without secrets lacks %q:\n%s", want, empty)
		}
	}
	for _, not := range []string{noAsking, "ask first", "/request", "Your account"} {
		if strings.Contains(empty, not) {
			t.Fatalf("section without secrets has %q:\n%s", not, empty)
		}
	}
	if owned, err := o.secretsSection(ctx, p.ID, "usr_ada"); err != nil || !strings.Contains(owned, "Settings → Your account") {
		t.Fatalf("section of a person's task = %q, %v", owned, err)
	}
	ask := true
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("NPM_TOKEN"), Description: sp("Publish to npm"), Value: sp("npm-value")}); err != nil {
		t.Fatal(err)
	}
	if free, err := o.secretsSection(ctx, p.ID, ""); err != nil || !strings.Contains(free, noAsking) || strings.Contains(free, "/request") {
		t.Fatalf("section without an ask-first secret = %q, %v", free, err)
	}
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("PROD_DB"), Description: sp("Production\ndatabase"), Value: sp("db-value"), AlwaysAsk: &ask}); err != nil {
		t.Fatal(err)
	}
	section, err := o.secretsSection(ctx, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Secrets",
		"- NPM_TOKEN: Publish to npm",
		"- PROD_DB (ask first): Production database",
		"/api/tasks/$DELTA_AGENT_TASK_ID/secrets/NAME",
		"/secrets/NAME/request",
		noAsking,
		"Only one marked \"ask first\" needs consent",
		"Never suggest a project file",
	} {
		if !strings.Contains(section, want) {
			t.Fatalf("section lacks %q:\n%s", want, section)
		}
	}
	if strings.Contains(section, "npm-value") || strings.Contains(section, "db-value") {
		t.Fatalf("section carries a value:\n%s", section)
	}
	if section, err := o.secretsSection(ctx, "", ""); err != nil || section != "" {
		t.Fatalf("unfiled section = %q, %v", section, err)
	}
}

func TestSecretsSectionSaysHowToAskForOneItDoesNotList(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	for i := range maxContextSecrets {
		if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp(fmt.Sprintf("A_%02d", i)), Value: sp("value")}); err != nil {
			t.Fatal(err)
		}
	}
	ask := true
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("Z_LAST"), Value: sp("value"), AlwaysAsk: &ask}); err != nil {
		t.Fatal(err)
	}
	section, err := o.secretsSection(ctx, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(section, "Z_LAST") || !strings.Contains(section, "… and 1 more") || !strings.Contains(section, "/secrets/NAME/request") {
		t.Fatalf("section:\n%s", section)
	}
}
