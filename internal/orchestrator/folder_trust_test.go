package orchestrator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

func agyTrustScreen(folder string, cursor int) string {
	yes := "> Yes, I trust this folder"
	no := "  No, exit"
	if cursor == 1 {
		yes = "  Yes, I trust this folder"
		no = "> No, exit"
	}
	return strings.Join([]string{
		"Accessing workspace:",
		"",
		folder,
		"",
		"Do you trust the contents of this project?",
		"",
		"Antigravity CLI requires permission to read, edit, and execute files here.",
		"",
		yes,
		no,
		"",
		"  ↑/↓ Navigate · enter Confirm",
	}, "\n")
}

// agyTrustFake serves Antigravity CLI's folder-trust dialog over a real unix
// socket, tracking per-pane folder, cursor, status and chosen answers.
type agyTrustFake struct {
	ln     net.Listener
	socket string

	mu      sync.Mutex
	panes   map[string]*agyTrustPane
	conns   map[net.Conn]struct{}
	answers map[string][]int
	keys    map[string][][]string
}

type agyTrustPane struct {
	folder string
	// deaf is how many key presses it drops, as a CLI does that has only just
	// drawn the dialog.
	deaf   int
	cursor int
	status string
}

func newAgyTrustFake(t *testing.T) *agyTrustFake {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "herdr.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	f := &agyTrustFake{
		ln:      ln,
		socket:  socket,
		panes:   make(map[string]*agyTrustPane),
		conns:   make(map[net.Conn]struct{}),
		answers: make(map[string][]int),
		keys:    make(map[string][][]string),
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns[conn] = struct{}{}
			f.mu.Unlock()
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		f.mu.Lock()
		for c := range f.conns {
			_ = c.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *agyTrustFake) setPane(name, folder string, cursor int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.panes[name] = &agyTrustPane{folder: folder, cursor: cursor, status: "blocked"}
}

func (f *agyTrustFake) serve(conn net.Conn) {
	defer func() {
		f.mu.Lock()
		delete(f.conns, conn)
		f.mu.Unlock()
		_ = conn.Close()
	}()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		res, apiErr := f.handle(req.Method, req.Params)
		frame := map[string]any{"id": req.ID}
		if apiErr != nil {
			frame["error"] = apiErr
		} else {
			frame["result"] = res
		}
		if err := enc.Encode(frame); err != nil {
			return
		}
	}
}

func (f *agyTrustFake) handle(method string, params json.RawMessage) (any, any) {
	var p struct {
		Target  string   `json:"target"`
		AgentID string   `json:"agent_id"`
		Name    string   `json:"name"`
		Keys    []string `json:"keys"`
	}
	_ = json.Unmarshal(params, &p)
	target := p.Target
	if target == "" {
		target = p.AgentID
	}
	if target == "" {
		target = p.Name
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pane := f.panes[target]
	if pane == nil {
		return nil, map[string]any{"code": "not_found", "message": "no pane " + target}
	}
	switch method {
	case "agent.get":
		return map[string]any{
			"type": "agent_info",
			"agent": map[string]any{
				"agent_id":     target,
				"name":         target,
				"agent":        "agy",
				"pane_id":      target,
				"workspace_id": "ws_1",
				"tab_id":       "tab_1",
				"agent_status": pane.status,
			},
		}, nil
	case "agent.status":
		return map[string]any{"agent_status": pane.status}, nil
	case "agent.read":
		text := "Done\n? for shortcuts\n"
		if pane.status == "blocked" {
			text = agyTrustScreen(pane.folder, pane.cursor)
		}
		return map[string]any{
			"type": "pane_read",
			"read": map[string]any{"pane_id": target, "source": "visible", "text": text},
		}, nil
	case "agent.send_keys":
		f.keys[target] = append(f.keys[target], slices.Clone(p.Keys))
		for _, k := range p.Keys {
			if pane.deaf > 0 {
				pane.deaf--
				continue
			}
			switch k {
			case "up":
				if pane.cursor > 0 {
					pane.cursor--
				}
			case "down":
				if pane.cursor < 1 {
					pane.cursor++
				}
			case "enter":
				if pane.status == "blocked" {
					f.answers[target] = append(f.answers[target], pane.cursor)
					pane.status = "idle"
				}
			}
		}
		return map[string]any{"type": "agent_keys_sent"}, nil
	default:
		return nil, map[string]any{"code": "unknown_method", "message": method}
	}
}

func newAgyTrustOrchestrator(t *testing.T, fake *agyTrustFake) *Orchestrator {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = transcript.AgentAgy
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	t.Cleanup(o.Close)
	return o
}

func addAgyTrustTask(t *testing.T, o *Orchestrator, fake *agyTrustFake, taskID, projectID, repoPath, worktreePath, shownFolder string, cursor int) *model.Dialog {
	t.Helper()
	ctx := context.Background()
	if err := o.st.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: taskID, Prompt: "do work",
		RepoPath: repoPath, AgentKind: transcript.AgentAgy, Status: model.TaskNeedsInput,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", taskID, err)
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	agentName := "agy-" + taskID
	run := model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test",
		PaneID: agentName, AgentName: agentName, AgentKind: transcript.AgentAgy,
		WorktreePath: worktreePath, Status: model.RunNeedsInput, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	fake.setPane(agentName, shownFolder, cursor)
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: *task, run: run, lastStatus: "blocked"}
	o.mu.Unlock()
	raw := agyTrustScreen(shownFolder, cursor)
	d := prompt.Parse(transcript.AgentAgy, raw)
	if d == nil {
		t.Fatalf("prompt.Parse returned nil for:\n%s", raw)
	}
	return d
}

func TestAgyFolderTrustRememberedAcrossWorktrees(t *testing.T) {
	fake := newAgyTrustFake(t)
	o := newAgyTrustOrchestrator(t, fake)
	ctx := context.Background()
	repo := t.TempDir()
	otherRepo := t.TempDir()
	wt1 := filepath.Join(t.TempDir(), "tsk_1")
	wt2 := filepath.Join(t.TempDir(), "tsk_2")
	wt3 := filepath.Join(t.TempDir(), "tsk_3")
	wtOther := filepath.Join(t.TempDir(), "tsk_other")

	projA, err := o.st.CreateProject(ctx, model.Project{Name: "Alpha", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	projB, err := o.st.CreateProject(ctx, model.Project{Name: "Beta", Path: repo})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Human approves folder trust for task 1's worktree -> remembered for (projA, agy, repo).
	d1 := addAgyTrustTask(t, o, fake, "tsk_trust_1", projA.ID, repo, wt1, wt1, 0)
	allow := 0
	if err := o.AnswerDialog(ctx, "tsk_trust_1", DialogAnswer{DialogID: d1.ID, Option: &allow}); err != nil {
		t.Fatalf("AnswerDialog(trust): %v", err)
	}
	has, err := o.st.HasFolderTrust(ctx, projA.ID, transcript.AgentAgy, filepath.Clean(repo))
	if err != nil || !has {
		t.Fatalf("HasFolderTrust(projA, repo) = %v, %v; want true, nil", has, err)
	}
	ev := waitTimelineEvent(t, o, "tsk_trust_1", "folder_trust.remembered")
	if ev["agent"] != transcript.AgentAgy || ev["folder"] != wt1 {
		t.Fatalf("folder_trust.remembered = %+v", ev)
	}

	// 2. Task 2 runs in a fresh worktree of the same repo and project, with
	// cursor initially on "No, exit": setPending moves up and confirms Yes.
	d2 := addAgyTrustTask(t, o, fake, "tsk_trust_2", projA.ID, repo, wt2, wt2, 1)
	o.setPending("tsk_trust_2", "run_tsk_trust_2", prompt.Plain(agyTrustScreen(wt2, 1)), d2)
	ansEv := waitTimelineEvent(t, o, "tsk_trust_2", "dialog.answer")
	if ansEv["by"] != "folder_trust" || ansEv["folder"] != wt2 || ansEv["answer"] != "Yes, I trust this folder" {
		t.Fatalf("dialog.answer = %+v", ansEv)
	}
	o.ruleAnswerWG.Wait()
	fake.mu.Lock()
	gotAns := slices.Clone(fake.answers["agy-tsk_trust_2"])
	fake.mu.Unlock()
	if !slices.Equal(gotAns, []int{0}) {
		t.Fatalf("task 2 chosen option = %v, want [0] (Yes)", gotAns)
	}
	msgs, _, err := o.st.ListMessages(ctx, "run_tsk_trust_2", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	sawStatus := false
	for _, m := range msgs {
		if m.ContentMsg != nil && m.ContentMsg.Code == "server.status.answeredFolderTrust" {
			sawStatus = true
		}
	}
	if !sawStatus {
		t.Fatalf("expected server.status.answeredFolderTrust message, got %+v", msgs)
	}

	// 3. Another project does NOT inherit projA's trust.
	dOtherProj := addAgyTrustTask(t, o, fake, "tsk_trust_b", projB.ID, repo, wt3, wt3, 0)
	o.setPending("tsk_trust_b", "run_tsk_trust_b", prompt.Plain(agyTrustScreen(wt3, 0)), dOtherProj)
	o.ruleAnswerWG.Wait()
	if timelineHas(t, o, "tsk_trust_b", "dialog.answer") {
		t.Fatal("other project should not inherit folder trust")
	}

	// 4. Another repo in the same project does NOT inherit repo's trust.
	dOtherRepo := addAgyTrustTask(t, o, fake, "tsk_trust_repo2", projA.ID, otherRepo, wtOther, wtOther, 0)
	o.setPending("tsk_trust_repo2", "run_tsk_trust_repo2", prompt.Plain(agyTrustScreen(wtOther, 0)), dOtherRepo)
	o.ruleAnswerWG.Wait()
	if timelineHas(t, o, "tsk_trust_repo2", "dialog.answer") {
		t.Fatal("other repo should not inherit folder trust")
	}
}

// A CLI can drop the key that moves the highlight. Nothing is confirmed then,
// and the answer is given once more.
func TestFolderTrustAnsweredAgainAfterADroppedKey(t *testing.T) {
	fake := newAgyTrustFake(t)
	o := newAgyTrustOrchestrator(t, fake)
	ctx := context.Background()
	repo := t.TempDir()
	proj, err := o.st.CreateProject(ctx, model.Project{Name: "Alpha", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.GrantFolderTrust(ctx, proj.ID, transcript.AgentAgy, filepath.Clean(repo), time.Now()); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "tsk_deaf")
	d := addAgyTrustTask(t, o, fake, "tsk_deaf", proj.ID, repo, wt, wt, 1)
	fake.mu.Lock()
	fake.panes["agy-tsk_deaf"].deaf = 1
	fake.mu.Unlock()
	o.setPending("tsk_deaf", "run_tsk_deaf", prompt.Plain(agyTrustScreen(wt, 1)), d)
	o.ruleAnswerWG.Wait()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.answers["agy-tsk_deaf"]; !slices.Equal(got, []int{0}) {
		t.Fatalf("answers = %v, want one yes (keys %v)", got, fake.keys["agy-tsk_deaf"])
	}
}

func TestAgyFolderTrustNotRememberedOnDenyUnfiledOrMismatch(t *testing.T) {
	fake := newAgyTrustFake(t)
	o := newAgyTrustOrchestrator(t, fake)
	ctx := context.Background()
	repo := t.TempDir()
	proj, err := o.st.CreateProject(ctx, model.Project{Name: "Gamma", Path: repo})
	if err != nil {
		t.Fatal(err)
	}

	// Deny ("No, exit").
	wtDeny := filepath.Join(t.TempDir(), "deny")
	dDeny := addAgyTrustTask(t, o, fake, "tsk_deny", proj.ID, repo, wtDeny, wtDeny, 0)
	deny := 1
	if err := o.AnswerDialog(ctx, "tsk_deny", DialogAnswer{DialogID: dDeny.ID, Option: &deny}); err != nil {
		t.Fatalf("AnswerDialog(deny): %v", err)
	}
	if has, err := o.st.HasFolderTrust(ctx, proj.ID, transcript.AgentAgy, filepath.Clean(repo)); err != nil || has {
		t.Fatalf("deny remembered trust: %v, %v", has, err)
	}

	// Mismatched folder shown in dialog.
	wtReal := filepath.Join(t.TempDir(), "real")
	wtShown := filepath.Join(t.TempDir(), "other")
	dMismatch := addAgyTrustTask(t, o, fake, "tsk_mismatch", proj.ID, repo, wtReal, wtShown, 0)
	allow := 0
	if err := o.AnswerDialog(ctx, "tsk_mismatch", DialogAnswer{DialogID: dMismatch.ID, Option: &allow}); err != nil {
		t.Fatalf("AnswerDialog(mismatch): %v", err)
	}
	if has, err := o.st.HasFolderTrust(ctx, proj.ID, transcript.AgentAgy, filepath.Clean(repo)); err != nil || has {
		t.Fatalf("mismatch remembered trust: %v, %v", has, err)
	}

	// Unfiled task (empty ProjectID).
	wtUnfiled := filepath.Join(t.TempDir(), "unfiled")
	dUnfiled := addAgyTrustTask(t, o, fake, "tsk_unfiled", "", repo, wtUnfiled, wtUnfiled, 0)
	if err := o.AnswerDialog(ctx, "tsk_unfiled", DialogAnswer{DialogID: dUnfiled.ID, Option: &allow}); err != nil {
		t.Fatalf("AnswerDialog(unfiled): %v", err)
	}
	if has, err := o.st.HasFolderTrust(ctx, "", transcript.AgentAgy, filepath.Clean(repo)); err != nil || has {
		t.Fatalf("unfiled remembered trust: %v, %v", has, err)
	}
}

func TestAgyFolderTrustAnswersWaitingSiblingTask(t *testing.T) {
	fake := newAgyTrustFake(t)
	o := newAgyTrustOrchestrator(t, fake)
	ctx := context.Background()
	repo := t.TempDir()
	proj, err := o.st.CreateProject(ctx, model.Project{Name: "Delta", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	wt1 := filepath.Join(t.TempDir(), "tsk_w1")
	wt2 := filepath.Join(t.TempDir(), "tsk_w2")

	d1 := addAgyTrustTask(t, o, fake, "tsk_wait_1", proj.ID, repo, wt1, wt1, 0)
	d2 := addAgyTrustTask(t, o, fake, "tsk_wait_2", proj.ID, repo, wt2, wt2, 0)
	o.setPending("tsk_wait_2", "run_tsk_wait_2", prompt.Plain(agyTrustScreen(wt2, 0)), d2)

	if timelineHas(t, o, "tsk_wait_2", "dialog.answer") {
		t.Fatal("task 2 answered before trust was granted")
	}

	// Approving task 1 automatically answers waiting sibling task 2.
	allow := 0
	if err := o.AnswerDialog(ctx, "tsk_wait_1", DialogAnswer{DialogID: d1.ID, Option: &allow}); err != nil {
		t.Fatalf("AnswerDialog(wait_1): %v", err)
	}
	ev := waitTimelineEvent(t, o, "tsk_wait_2", "dialog.answer")
	if ev["by"] != "folder_trust" || ev["folder"] != wt2 {
		t.Fatalf("task 2 dialog.answer = %+v", ev)
	}
	o.ruleAnswerWG.Wait()
	fake.mu.Lock()
	gotAns := slices.Clone(fake.answers["agy-tsk_wait_2"])
	fake.mu.Unlock()
	if !slices.Equal(gotAns, []int{0}) {
		t.Fatalf("task 2 chosen option = %v, want [0]", gotAns)
	}
}

func TestSameWorkspacePath(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()

	for _, tc := range []struct {
		name    string
		shown   string
		workdir string
		want    bool
	}{
		{"exact", realDir, realDir, true},
		{"cleaned", realDir + "/.", filepath.Clean(realDir) + "/", true},
		{"symlink workdir", realDir, linkDir, true},
		{"symlink shown", linkDir, realDir, true},
		{"different dir", realDir, otherDir, false},
		{"relative shown", "foo/bar", realDir, false},
		{"relative workdir", realDir, "foo/bar", false},
		{"empty", "", realDir, false},
	} {
		if got := sameWorkspacePath(tc.shown, tc.workdir); got != tc.want {
			t.Errorf("%s: sameWorkspacePath(%q, %q) = %v, want %v", tc.name, tc.shown, tc.workdir, got, tc.want)
		}
	}
}

// Claude Code and Codex remember a trusted folder themselves, so an answer to
// them is remembered for the project only where a sandbox keeps them from it.
func TestFolderTrustOfOtherAgentsOnlyInTheSandbox(t *testing.T) {
	o := newAgyTrustOrchestrator(t, newAgyTrustFake(t))
	ctx := context.Background()
	repo := t.TempDir()
	for _, tc := range []struct{ kind, fixture string }{
		{transcript.AgentClaude, "claude_358_trust.ansi"},
		{transcript.AgentCodex, "codex_trust.ansi"},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", tc.fixture))
		if err != nil {
			t.Fatal(err)
		}
		d := prompt.Parse(tc.kind, string(raw))
		shown := prompt.ParseFolderTrust(tc.kind, d)
		if shown == nil {
			t.Fatalf("%s: not recognised: %+v", tc.kind, d)
		}
		proj, err := o.st.CreateProject(ctx, model.Project{Name: tc.kind, Path: repo})
		if err != nil {
			t.Fatal(err)
		}
		live := func(id string, recipe *model.SandboxRecipe) liveAgent {
			task := model.Task{ID: id, ProjectID: proj.ID, AgentKind: tc.kind, RepoPath: repo, Worktree: true, Status: model.TaskNeedsInput}
			run := model.Run{ID: "run_" + id, TaskID: id, AgentKind: tc.kind, WorktreePath: shown.Path, Sandbox: recipe}
			o.mu.Lock()
			o.active[id] = &activeRun{task: task, run: run, lastStatus: "blocked"}
			o.mu.Unlock()
			return liveAgent{taskID: id, runID: run.ID, kind: tc.kind}
		}
		trusted := func() bool {
			has, err := o.st.HasFolderTrust(ctx, proj.ID, tc.kind, filepath.Clean(repo))
			if err != nil {
				t.Fatal(err)
			}
			return has
		}
		o.maybeRememberFolderTrust(ctx, live("tsk_out_"+tc.kind, nil), d, shown.Allow)
		if trusted() {
			t.Errorf("%s: remembered without a sandbox", tc.kind)
		}
		in := live("tsk_in_"+tc.kind, &model.SandboxRecipe{Version: 1})
		o.maybeRememberFolderTrust(ctx, in, d, 1-shown.Allow)
		if trusted() {
			t.Errorf("%s: a no was remembered as a yes", tc.kind)
		}
		o.maybeRememberFolderTrust(ctx, in, d, shown.Allow)
		if !trusted() {
			t.Errorf("%s: not remembered in the sandbox", tc.kind)
		}
		if claim, outcome := o.claimFolderTrust("tsk_out_"+tc.kind, "run_tsk_out_"+tc.kind, proj.ID, d); outcome != ruleNone || claim != nil {
			t.Errorf("%s: answered without a sandbox", tc.kind)
		}
		if claim, outcome := o.claimFolderTrust(in.taskID, in.runID, proj.ID, d); outcome != ruleClaimed || claim.folderTrust.Allow != shown.Allow {
			t.Errorf("%s: not answered in the sandbox: %v", tc.kind, outcome)
		}
	}
}
