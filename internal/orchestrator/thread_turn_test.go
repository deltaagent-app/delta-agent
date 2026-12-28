package orchestrator

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const chatOwner = model.ActorOperator

func testThread(t *testing.T, o *Orchestrator) string {
	t.Helper()
	v, err := o.CreateThread(t.Context(), chatOwner, "New conversation")
	if err != nil {
		t.Fatal(err)
	}
	return v.ID
}

func settledThread(t *testing.T, o *Orchestrator, id string) []model.AgentMessage {
	t.Helper()
	until := time.Now().Add(2 * time.Minute)
	for time.Now().Before(until) {
		v, err := o.GetThread(t.Context(), chatOwner, id)
		if err != nil {
			t.Fatal(err)
		}
		if v.Messages[len(v.Messages)-1].State != model.TurnPending {
			return v.Messages
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("pending turn did not settle")
	return nil
}

func assertNoWork(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := t.Context()
	if rows, err := s.ListProjects(ctx, store.ProjectFilter{}); err != nil || len(rows) != 0 {
		t.Fatalf("projects %d: %v", len(rows), err)
	}
	if rows, err := s.ListTasks(ctx, store.TaskFilter{}); err != nil || len(rows) != 0 {
		t.Fatalf("tasks %d: %v", len(rows), err)
	}
	if rows, err := s.ListIssues(ctx, store.IssueFilter{}); err != nil || len(rows) != 0 {
		t.Fatalf("issues %d: %v", len(rows), err)
	}
	if rows, err := s.ActiveRuns(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("runs %d: %v", len(rows), err)
	}
}

func TestThreadCredentialsAndRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()
	st := newTestStore(t)
	th, err := st.CreateThread(ctx, chatOwner, "Interrupted")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = st.StartThreadTurn(ctx, chatOwner, th.ID, "lost", "never replay", 0); err != nil {
		t.Fatal(err)
	}
	o := New(Deps{Config: config.Defaults(), Store: st})
	defer o.Close()
	v := settledThread(t, o, th.ID)
	if v[0].Failure != "interrupted" {
		t.Fatal(v)
	}
	if _, err = o.StartThreadTurn(ctx, chatOwner, th.ID, "retry", "new attempt", 0); err != nil {
		t.Fatal(err)
	}
	v = settledThread(t, o, th.ID)
	if len(v) != 2 || v[1].Failure != "credentials_unavailable" || v[1].State != "failed" {
		t.Fatal(v)
	}
	assertNoWork(t, st)
}

func TestThreadTurns(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := t.Context()
	id := testThread(t, o)
	const block = "````delta-agent:subtask\nagent: codex\n---\nWrite a task\n````\n````delta-agent:issue\ntitle: ignored\n---\nDo it\n````"
	draft := make(chan struct{})
	release := make(chan struct{})
	o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		switch h[len(h)-1].Content {
		case "question":
			emit("Which")
			close(draft)
			select {
			case <-ctx.Done():
				return "", nil, ctx.Err()
			case <-release:
			}
			return "Which color?", &model.Usage{Output: 3}, nil
		case "blue":
			if !slices.Equal(h, []turnText{{"user", "question"}, {"assistant", "Which color?"}, {"user", "blue"}}) {
				t.Errorf("context: %+v", h)
			}
			return block, nil, nil
		default:
			<-ctx.Done()
			return "late", nil, nil
		}
	}
	request, disconnect := context.WithCancel(ctx)
	first, err := o.StartThreadTurn(request, chatOwner, id, "one", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	disconnect()
	select {
	case <-draft:
	case <-time.After(5 * time.Second):
		t.Fatal("no draft")
	}
	v, err := o.GetThread(ctx, chatOwner, id)
	if err != nil || v.Messages[0].Draft != "Which" {
		t.Fatal(v, err)
	}
	if _, err = o.Pause(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}
	if dup, err := o.StartThreadTurn(ctx, chatOwner, id, "one", "question", 0); err != nil || dup.Seq != first.Seq {
		t.Fatal(dup, err)
	}
	close(release)
	ms := settledThread(t, o, id)
	if len(ms) != 2 || ms[0].Usage.Output != 3 || ms[0].Draft != "" {
		t.Fatal(ms)
	}
	var paused *PausedError
	if _, err = o.StartThreadTurn(ctx, chatOwner, id, "two", "cancel me", 0); !errors.As(err, &paused) {
		t.Fatal(err)
	}
	if _, err = o.Resume(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}
	m, err := o.StartThreadTurn(ctx, chatOwner, id, "two", "cancel me", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.StartThreadTurn(ctx, chatOwner, id, "another", "no", 0); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = o.StopThreadTurn(ctx, "other", id, m.Seq); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	for range 2 {
		if stopped, err := o.StopThreadTurn(ctx, chatOwner, id, m.Seq); err != nil || stopped.State != "cancelled" {
			t.Fatal(stopped, err)
		}
	}
	if _, err = o.StartThreadTurn(ctx, chatOwner, id, "three", "blue", 0); err != nil {
		t.Fatal(err)
	}
	ms = settledThread(t, o, id)
	if len(ms) != 5 || ms[4].Content != block || ms[3].State != "completed" {
		t.Fatal(ms)
	}
	assertNoWork(t, st)
}

// Stopping keeps the text streamed so far. Later turns and reports leave it
// out until the person continues from it, and from then on it stays in.
func TestThreadStoppedReply(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	id := testThread(t, o)
	drafts := map[string]string{"first": "Half an", "blank": " \n", "go on": "swer, then"}
	streamed := make(chan struct{})
	var sent []turnText
	o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		sent = h
		draft, stops := drafts[h[len(h)-1].Content]
		if !stops {
			return "done", nil, nil
		}
		emit(draft)
		streamed <- struct{}{}
		<-ctx.Done()
		emit("too late")
		return "too late", nil, nil
	}
	send := func(content string, from int64) model.AgentMessage {
		t.Helper()
		m, err := o.StartThreadTurn(ctx, chatOwner, id, rand.Text(), content, from)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	stop := func(m model.AgentMessage) []model.AgentMessage {
		t.Helper()
		<-streamed
		for range 2 {
			if got, err := o.StopThreadTurn(ctx, chatOwner, id, m.Seq); err != nil || got.State != model.TurnCancelled {
				t.Fatal(got, err)
			}
		}
		return settledThread(t, o, id)
	}
	first := send("first", 0)
	ms := stop(first)
	if len(ms) != 2 || ms[1].Content != "Half an" || !ms[1].Stopped || ms[1].Turn != first.Seq || ms[0].Continued {
		t.Fatalf("kept: %+v", ms)
	}
	view, err := o.st.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.readForReport(ctx, chatOwner, view, nil, "report"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a stopped reply alone answers nothing: %v", err)
	}
	blank := send("blank", 0)
	if ms = stop(blank); len(ms) != 3 || ms[2].State != model.TurnCancelled {
		t.Fatalf("blank draft: %+v", ms)
	}
	other := send("other", 0)
	settledThread(t, o, id)
	if want := []turnText{{"user", "other"}}; !slices.Equal(sent, want) {
		t.Fatalf("sent a stopped reply: %+v", sent)
	}
	// Nothing to continue: no such turn, no text kept, or a full reply.
	for _, seq := range []int64{99, first.Seq + 1, blank.Seq, other.Seq} {
		if _, err := o.StartThreadTurn(ctx, chatOwner, id, "refused", "go on", seq); !errors.Is(err, ErrConflict) {
			t.Fatalf("continue %d: %v", seq, err)
		}
	}
	if _, err := o.StartThreadTurn(ctx, chatOwner, id, "refused", "go on", -1); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	second := send("go on", first.Seq)
	ms = stop(second)
	want := []turnText{{"user", "first"}, {"assistant", "Half an"}, {"user", "other"}, {"assistant", "done"}, {"user", "go on"}}
	if !slices.Equal(sent, want) {
		t.Fatalf("continued: %+v", sent)
	}
	if !ms[0].Continued || !ms[1].Stopped || ms[len(ms)-1].Content != "swer, then" {
		t.Fatalf("continued: %+v", ms)
	}
	// The continued reply stays in; the continuation's own partial does not.
	send("last", 0)
	settledThread(t, o, id)
	want[len(want)-1].Content = "last"
	if !slices.Equal(sent, want) {
		t.Fatalf("after continuing: %+v", sent)
	}
}

// Substitute a direct readability probe for the model. A positive control
// ensures that a broken sandbox or missing library cannot pass this test.
func TestThreadSandbox(t *testing.T) {
	if os.Getenv("DELTA_AGENT_TEST_CHAT") != "1" {
		t.Skip("requires bubblewrap and user namespaces")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "canary")
	if err := os.WriteFile(file, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	args, err := chatSandbox("/usr/bin/test", answerStep)
	if err != nil {
		t.Fatal(err)
	}
	base := args[:slices.Index(args, "--")+2]
	for _, path := range []string{"/claude", file, "/bin/sh", "/usr/bin/git", "/home", "/proc/1/root" + file} {
		probe := append(base, "-r", path)
		cmd := exec.CommandContext(t.Context(), probe[0], probe[1:]...)
		cmd.Dir = "/"
		cmd.Env = []string{}
		err = cmd.Run()
		if path == "/claude" {
			if err != nil {
				t.Fatalf("positive control: %v", err)
			}
		} else if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("expected unreadable %s: %v", path, err)
		}
	}
}

func TestThreadCapacityAndShutdown(t *testing.T) {
	cfg := config.Defaults()
	cfg.Queue.MaxConcurrent = 1
	st := newTestStore(t)
	o := New(Deps{Config: cfg, Store: st})
	ctx := t.Context()
	o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		<-ctx.Done()
		return "", nil, ctx.Err()
	}
	id := testThread(t, o)
	other := testThread(t, o)
	if _, err := o.StartThreadTurn(ctx, chatOwner, id, "one", "wait", 0); err != nil {
		t.Fatal(err)
	}
	var full *QueueFullError
	if _, err := o.StartThreadTurn(ctx, chatOwner, other, "one", "wait", 0); !errors.As(err, &full) {
		t.Fatal(err)
	}
	o.Close()
	v, err := st.GetThread(ctx, chatOwner, id)
	if err != nil || v.Messages[0].Failure != "interrupted" {
		t.Fatal(v, err)
	}
	assertNoWork(t, st)
}

func TestThreadHeldLoginAndPlan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	ctx := t.Context()
	dir := defaultClaudeConfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"local","expiresAt":4294967296000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if key, value, err := o.chatLogin(ctx, chatRunFrom(ctx)); err != nil || key != envClaudeOAuthToken || value != "local" {
		t.Fatal("missing default sign-in")
	}
	if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{Kind: "claude", Account: DefaultClaudeAccountID, Method: model.LoginOAuthToken, Sealed: "v1:unreadable"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.chatLogin(ctx, chatRunFrom(ctx)); !errors.Is(err, errTurnCredentials) {
		t.Fatal("fell back to the local sign-in")
	}
	usage := &fakeUsage{}
	usage.set(claudeUsage(DefaultClaudeAccountID, fullWindow(time.Now().Add(time.Hour))))
	o.SetUsageSource(usage)
	id := testThread(t, o)
	if _, err := o.StartThreadTurn(ctx, chatOwner, id, "one", "question", 0); err != nil {
		t.Fatal(err)
	}
	if got := settledThread(t, o, id); got[0].Failure != "usage_exhausted" {
		t.Fatal(got)
	}
	assertNoWork(t, st)
}

// captureLog replaces o's log with one the test reads.
func captureLog(o *Orchestrator) *bytes.Buffer {
	var logs bytes.Buffer
	o.log = slog.New(slog.NewTextHandler(&logs, nil))
	return &logs
}

// A server that cannot run a turn refuses it without a fallback. The code
// tells a Claude that is off from a missing sandbox; the log names the check.
func TestThreadNoHostFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*config.Config)
		want  error
		log   string
	}{
		{"agent user", func(c *config.Config) { c.AgentUser.Name = "worker" }, errTurnIsolation, "[agent_user] name"},
		{"container", func(c *config.Config) { c.Container.Enabled = true }, errTurnIsolation, "[container] enabled"},
		{"offline", func(c *config.Config) { c.Network.Offline = true }, errTurnIsolation, "[network] offline"},
		{"disabled", func(c *config.Config) { c.Agents.Allowed = nil }, errTurnDisabled, "[agents] allowed"},
		// Turning Claude on would not help a server that runs agents in containers.
		{"disabled in containers", func(c *config.Config) { c.Agents.Allowed, c.Container.Enabled = nil, true }, errTurnIsolation, "[container] enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			tc.setup(&cfg)
			o := New(Deps{Config: cfg, Store: newTestStore(t)})
			defer o.Close()
			logs := captureLog(o)
			if _, _, err := o.runClaudeTurn(t.Context(), nil, nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if got := logs.String(); !strings.Contains(got, tc.want.Error()) || !strings.Contains(got, tc.log) {
				t.Fatalf("log does not name the check %q:\n%s", tc.log, got)
			}
		})
	}
}

// The checks after sign-in name what is missing and never the credential.
func TestThreadRefusalLog(t *testing.T) {
	const token = "sk-ant-oat01-never-logged"
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	dir := defaultClaudeConfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"`+token+`","expiresAt":4294967296000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	refused := func(t *testing.T, want string) {
		t.Helper()
		logs := captureLog(o)
		if _, _, err := o.runClaudeTurn(t.Context(), nil, nil); !errors.Is(err, errTurnIsolation) {
			t.Fatalf("got %v, want an isolation refusal", err)
		}
		if got := logs.String(); !strings.Contains(got, want) || strings.Contains(got, token) {
			t.Fatalf("log must name %q and hold no credential:\n%s", want, got)
		}
	}
	t.Run("no user manager", func(t *testing.T) {
		if _, err := chatSandbox("/bin/sh", answerStep); err != nil {
			t.Skip(err)
		}
		if !o.conf().TaskScope.TaskScopeEnabled() {
			t.Skip("task scopes are off")
		}
		t.Setenv("XDG_RUNTIME_DIR", "")
		refused(t, "no XDG_RUNTIME_DIR")
	})
	t.Run("no Claude Code", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		refused(t, "claude")
	})
	missing := filepath.Join(t.TempDir(), "libc.so.6")
	if err := hostFile(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing file not named: %v", err)
	}
	if err := hostFile(t.TempDir()); err == nil {
		t.Fatal("accepted a directory")
	}
}

// jailTurn runs one turn of an orchestrator with a local sign-in and returns
// how it settled and what the server logged.
func jailTurn(t *testing.T, setup func(*config.Config)) (failure, logs string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir := defaultClaudeConfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"`+jailToken+`","expiresAt":4294967296000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.TaskScope.SliceMemoryHigh = "" // never set a limit on this machine's slice
	setup(&cfg)
	o := New(Deps{Config: cfg, Store: newTestStore(t)})
	defer o.Close()
	buf := captureLog(o)
	id := testThread(t, o)
	if _, err := o.StartThreadTurn(t.Context(), chatOwner, id, "one", "private question", 0); err != nil {
		t.Fatal(err)
	}
	m := settledThread(t, o, id)[0]
	if m.State != model.TurnFailed {
		t.Fatalf("settled as %s", m.State)
	}
	return m.Failure, buf.String()
}

const jailToken = "sk-ant-oat01-never-logged"

func noTaskScope(c *config.Config) { c.TaskScope.Enabled = new(bool) }

// A sandbox that starts and exits settles as isolation_unavailable with the
// launcher's reason in the log. What Claude Code itself wrote stays out of it.
func TestThreadJailExit(t *testing.T) {
	installFakeAgent(t, "claude")
	script := func(t *testing.T, name, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stubBwrap := func(t *testing.T, body string) {
		t.Helper()
		old := bwrapPath
		t.Cleanup(func() { bwrapPath = old })
		bwrapPath = script(t, "bwrap", body)
	}
	stubBwrap(t, "exit 1")
	if _, err := chatSandbox("/bin/sh", answerStep); err != nil {
		t.Skip(err)
	}
	const ran = `echo '{ "child-pid": 7 }' >&3; echo '{ "exit-code": 1 }' >&3; `
	initWith := func(more ...string) string {
		return `echo '` + mustJSON(t, map[string]any{"type": "system", "subtype": "init", "model": "test",
			"tools": append(claudeTools().Names(), more...), "mcp_servers": []map[string]string{{"name": turnToolsServer, "status": "connected"}}}) + `'; `
	}
	init := initWith()
	for _, tc := range []struct{ name, jail, failure, log string }{
		{"user namespaces refused", `echo '{ "child-pid": 7 }' >&3; echo "bwrap: setting up uid map: Permission denied ($CLAUDE_CODE_OAUTH_TOKEN)" >&2; exit 1`,
			"isolation_unavailable", "the sandbox did not start (exit status 1): bwrap: setting up uid map: Permission denied (Claude)"},
		{"silent", `exit 3`, "isolation_unavailable", "the sandbox did not start (exit status 3): no reason given"},
		{"Claude Code ends before init", ran + `echo "bwrap: private question" >&2; exit 1`, "isolation_unavailable", "ended before its reply began (exit status 1)"},
		{"killed", `echo "private question" >&2; kill -9 $$`, "isolation_unavailable", "ended before its reply began (signal: killed)"},
		{"Claude Code fails after init", init + ran + `echo "private question" >&2; exit 1`, "provider_failed", ""},
		{"Claude Code has another tool", initWith("Bash") + ran + `exit 1`, "isolation_unavailable", "did not come up with exactly the tools of this reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubBwrap(t, tc.jail)
			failure, logs := jailTurn(t, noTaskScope)
			if failure != tc.failure || !strings.Contains(logs, tc.log) || (tc.log == "") != (logs == "") {
				t.Fatalf("got %s, want %s and %q logged:\n%s", failure, tc.failure, tc.log, logs)
			}
			if strings.Contains(logs, "private question") || strings.Contains(logs, jailToken) {
				t.Fatalf("logged private text:\n%s", logs)
			}
		})
	}
	// systemd-run writes some reasons without its name in front.
	for _, reason := range []string{"systemd-run: unrecognized option '--expand-environment=no'", "Failed to start transient scope unit: Access denied"} {
		t.Run(reason, func(t *testing.T) {
			stubTaskScopeRuntime(t)
			runner, look := script(t, "systemd-run", `echo "`+reason+`" >&2; exit 1`), taskScopeLookPath
			t.Cleanup(func() { taskScopeLookPath = look })
			taskScopeLookPath = func(name string) (string, error) {
				if name == "systemd-run" {
					return runner, nil
				}
				return look(name)
			}
			if failure, logs := jailTurn(t, func(*config.Config) {}); failure != "isolation_unavailable" || !strings.Contains(logs, reason) {
				t.Fatalf("got %s, want %q logged:\n%s", failure, reason, logs)
			}
		})
	}
}

// The real bwrap, alone and in a real scope, tells a program it could not
// start from one that ran.
func TestThreadJailExitLive(t *testing.T) {
	if os.Getenv("DELTA_AGENT_TEST_CHAT") != "1" {
		t.Skip("requires bubblewrap and user namespaces")
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	for name, scope := range map[string]func(*config.Config){
		"bwrap": noTaskScope,
		"scope": func(c *config.Config) { c.TaskScope.Slice = "app.slice" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
			if runner, why := TaskScopeRunner(); name == "scope" && runner == "" {
				t.Skip(why.Text(nil))
			}
			bin := t.TempDir()
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			// The jail has no /bin/sh, so bwrap cannot execute a script.
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0755); err != nil {
				t.Fatal(err)
			}
			if failure, logs := jailTurn(t, scope); failure != "isolation_unavailable" || !strings.Contains(logs, "bwrap: execvp /claude: ") {
				t.Fatalf("got %s:\n%s", failure, logs)
			}
			// test runs and refuses Claude Code's arguments on stderr.
			b, err := os.ReadFile("/usr/bin/test")
			if err == nil {
				err = os.WriteFile(filepath.Join(bin, "claude"), b, 0755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if failure, logs := jailTurn(t, scope); failure != "isolation_unavailable" || !strings.Contains(logs, "ended before its reply began (exit status 2)") {
				t.Fatalf("got %s:\n%s", failure, logs)
			}
		})
	}
}

// A turn and a report settle with the same code for a Claude that is off.
func TestThreadProviderDisabled(t *testing.T) {
	cfg := config.Defaults()
	cfg.Agents.Allowed = nil
	o := New(Deps{Config: cfg, Store: newTestStore(t)})
	defer o.Close()
	id := testThread(t, o)
	if _, err := o.StartThreadTurn(t.Context(), chatOwner, id, "one", "question", 0); err != nil {
		t.Fatal(err)
	}
	if got := settledThread(t, o, id); got[0].State != model.TurnFailed || got[0].Failure != "provider_disabled" {
		t.Fatal(got)
	}
	_, _, err := o.runClaudeTurn(t.Context(), nil, nil)
	if res := settleReport(reportPlan{}, false, nil, "", err); res.Failure != "provider_disabled" {
		t.Fatal(res)
	}
}
