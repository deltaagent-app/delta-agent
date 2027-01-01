//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// askingTask is a started task in Ask first whose connections wait for hold.
func askingTask(t *testing.T, hold time.Duration, change func(*sandboxLaunch, *model.Task)) sandboxLaunch {
	t.Helper()
	l := launchPrepared(t, true, SandboxProjectInput{}, "claude", model.PermissionAsk, nil, func(l *sandboxLaunch, task *model.Task) {
		l.o.asks.hold = hold
		if change != nil {
			change(l, task)
		}
	})
	if l.task.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", l.task.Error)
	}
	settle(t, l.o, l.task.ID, model.TaskRunning)
	return l
}

// hostService is a service of this machine, which nobody listed.
func hostService(t *testing.T) (addr string, port int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "reached") }))
	t.Cleanup(srv.Close)
	addr = srv.Listener.Addr().String()
	_, p, _ := net.SplitHostPort(addr)
	port, _ = strconv.Atoi(p)
	return addr, port
}

// get fetches addr through the gateway of the task's run.
func (l sandboxLaunch) get(t *testing.T, addr string) <-chan string {
	t.Helper()
	dir, out := filepath.Join(l.dataDir, "container", "gw", l.run.ID), make(chan string, 1)
	go func() {
		out <- gatewayRequest(t, dir, "GET http://"+addr+"/ HTTP/1.1\r\nHost: "+addr+"\r\nConnection: close\r\n\r\n")
	}()
	return out
}

func wantResponse(t *testing.T, got <-chan string, want string) {
	t.Helper()
	select {
	case resp := <-got:
		if !strings.Contains(resp, want) {
			t.Fatalf("response %q, want %q", resp, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no response with %q", want)
	}
}

// waitQuestions waits until the run has asked n questions, newest first.
func (l sandboxLaunch) waitQuestions(t *testing.T, n int) []model.SandboxQuestion {
	t.Helper()
	var asked []model.SandboxQuestion
	waitUntil(t, fmt.Sprintf("the run never asked %d questions", n), func() bool {
		var err error
		asked, err = l.st.ListRunSandboxQuestions(context.Background(), l.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(asked) >= n
	})
	if len(asked) != n {
		t.Fatalf("%d questions, want %d: %+v", len(asked), n, asked)
	}
	return asked
}

func (l sandboxLaunch) answer(t *testing.T, id, answer string) *SandboxAnswered {
	t.Helper()
	out, err := l.o.AnswerSandboxQuestion(context.Background(), Human, id, SandboxAnswerInput{Answer: answer, Admin: true})
	if err != nil {
		t.Fatalf("answer %s: %v", answer, err)
	}
	return out
}

func (l sandboxLaunch) told(text string) bool {
	return slices.ContainsFunc(l.fake.promptsCopy(), func(p string) bool { return strings.Contains(p, text) })
}

// A connection to a host nobody listed waits while a person is asked, under
// what needs them though its task is at work, and goes on after the yes. The
// yes holds for the task's next run and for the gateway after a restart.
func TestSandboxAsksForANewHost(t *testing.T) {
	l := askingTask(t, 8*time.Second, nil)
	ctx := context.Background()
	addr, port := hostService(t)
	got := l.get(t, addr)
	q := l.waitQuestions(t, 1)[0]
	if q.Kind != model.SandboxQuestionHost || q.Host != "127.0.0.1" || q.Port != port || !q.Private || !q.Own ||
		q.Address != "127.0.0.1" || q.TaskID != l.task.ID || q.Status != model.SandboxQuestionPending {
		t.Errorf("question = %+v", q)
	}

	dash, err := l.o.Dashboard(ctx, l.task.ProjectID)
	if err != nil || len(dash.NeedsInput) != 1 || dash.NeedsInput[0].PendingSandboxQuestions != 1 || len(dash.NeedsInput[0].SandboxQuestions) != 1 || len(dash.Active) != 0 ||
		// The agent here soon ends its turn, and then the task is in the counts.
		dash.SandboxQuestions != 1-dash.Counts[string(model.TaskReview)] {
		t.Errorf("dashboard = %+v, %v", dash, err)
	}
	waiting, err := l.o.WaitingOn(ctx, Person{}, "")
	if err != nil || len(waiting.Questions) != 1 || waiting.Questions[0].PendingSandboxQuestions != 1 {
		t.Errorf("waiting = %+v, %v", waiting, err)
	}
	list, err := l.o.ListTasks(ctx, store.TaskFilter{})
	if err != nil || len(list) != 1 || list[0].PendingSandboxQuestions != 1 {
		t.Errorf("list = %+v, %v", list, err)
	}
	if waits, err := l.o.questionWaits(ctx, l.task.ID); err != nil || !waits {
		t.Errorf("waits = %v, %v", waits, err)
	}

	out := l.answer(t, q.ID, SandboxAnswerTask)
	wantResponse(t, got, "reached")
	if !out.Notified || out.Question.Status != model.SandboxQuestionAllowed || out.Question.ToldAt == nil || out.Question.Scope != model.SandboxScopeTask {
		t.Errorf("answer = %+v", out)
	}
	if l.told(addr) {
		t.Error("the agent got a message about a connection that went on")
	}
	view, err := l.o.GetTask(ctx, l.task.ID)
	if err != nil || view.PendingSandboxQuestions != 0 || len(view.SandboxQuestions) != 1 || !slices.Equal(view.Sandbox.Hosts, []string{addr}) {
		t.Errorf("view = %d pending, %+v, sandbox %+v, %v", view.PendingSandboxQuestions, view.SandboxQuestions, view.Sandbox, err)
	}
	if run, err := l.st.GetRun(ctx, l.run.ID); err != nil || !sameJSON(run.Sandbox, l.run.Sandbox) {
		t.Errorf("the recipe changed: %+v, %v", run.Sandbox, err)
	}
	if next := taskRecipe(t, l.o, l.task.ID, model.PermissionAsk); !slices.Contains(next.Hosts.List, addr) {
		t.Errorf("the next run reaches %v", next.Hosts.List)
	}
	for _, kind := range []string{"sandbox.asked", "sandbox.answered"} {
		if n := countTaskEvents(t, l.o, l.task.ID, kind); n != 1 {
			t.Errorf("%d %s events", n, kind)
		}
	}
	if _, err := l.o.AnswerSandboxQuestion(ctx, Human, q.ID, SandboxAnswerInput{Answer: SandboxAnswerNo}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second answer = %v", err)
	}

	l.restartGateway(t)
	wantResponse(t, l.get(t, addr), "reached")
	l.waitQuestions(t, 1)
}

// restartGateway closes the gateway and opens it the way a server that starts
// does.
func (l sandboxLaunch) restartGateway(t *testing.T) {
	t.Helper()
	l.o.ctr.mu.Lock()
	gw := l.o.ctr.gateways[l.run.ID]
	delete(l.o.ctr.gateways, l.run.ID)
	l.o.ctr.mu.Unlock()
	if gw == nil {
		t.Fatal("the run has no gateway")
	}
	_ = gw.srv.Close()
	l.o.sweepContainerGateways(context.Background())
}

// A no refuses the connection, and the host is not asked about again, also
// after a restart.
func TestSandboxHostRefused(t *testing.T) {
	l := askingTask(t, 8*time.Second, nil)
	addr, _ := hostService(t)
	got := l.get(t, addr)
	l.answer(t, l.waitQuestions(t, 1)[0].ID, SandboxAnswerNo)
	wantResponse(t, got, "did not allow")
	wantResponse(t, l.get(t, addr), "did not allow")
	l.restartGateway(t)
	wantResponse(t, l.get(t, addr), "did not allow")
	l.waitQuestions(t, 1)
	if r := taskRecipe(t, l.o, l.task.ID, model.PermissionAsk); slices.Contains(r.Hosts.List, addr) {
		t.Errorf("the next run reaches %v", r.Hosts.List)
	}
}

// An answer after the wait reaches the agent as a message: at once when its
// turn has ended, and else when it ends. Then the host is open.
func TestSandboxLateAnswer(t *testing.T) {
	l := askingTask(t, 50*time.Millisecond, nil)
	first, _ := hostService(t)
	second, _ := hostService(t)
	wantResponse(t, l.get(t, first), "nobody has answered yet")
	q := l.waitQuestions(t, 1)[0]
	if out := l.answer(t, q.ID, SandboxAnswerTask); out.Notified || l.told(first) {
		t.Errorf("an agent in the middle of a turn was told: %+v", out)
	}
	wantResponse(t, l.get(t, first), "reached")
	wantResponse(t, l.get(t, second), "nobody has answered yet")
	settle(t, l.o, l.task.ID, model.TaskReview)
	waitUntil(t, "no message after the turn", func() bool { return l.told(first + ": allowed") })
	waitUntil(t, "the answer is not recorded as told", func() bool {
		q, err := l.st.GetSandboxQuestion(context.Background(), q.ID)
		return err == nil && q.ToldAt != nil
	})

	settle(t, l.o, l.task.ID, model.TaskReview)
	out := l.answer(t, l.waitQuestions(t, 2)[0].ID, SandboxAnswerNo)
	if !out.Notified || !l.told(second+": not allowed") {
		t.Errorf("an idle agent was not told: %+v, %q", out, l.fake.lastPrompt())
	}
	settle(t, l.o, l.task.ID, model.TaskReview)
	l.o.tellUntold(context.Background())
	n := 0
	for _, p := range l.fake.promptsCopy() {
		n += strings.Count(p, first+": allowed")
	}
	if n != 1 {
		t.Errorf("the agent was told %d times", n)
	}
}

// No agent answers, not for its own task, one it started or from Agent mode,
// and only an admin changes the project's list.
func TestOnlyAPersonAnswersASandboxedTask(t *testing.T) {
	l := askingTask(t, 50*time.Millisecond, nil)
	ctx := context.Background()
	addr, _ := hostService(t)
	wantResponse(t, l.get(t, addr), "nobody has answered yet")
	id := l.waitQuestions(t, 1)[0].ID
	for name, c := range map[string]Caller{
		"its own agent": AgentCaller(l.task.ID), "another agent": AgentCaller("tsk_parent"), "an agent of Agent mode": {Agent: true, thread: true},
	} {
		for _, answer := range []string{SandboxAnswerTask, SandboxAnswerProject, SandboxAnswerNo} {
			if _, err := l.o.AnswerSandboxQuestion(ctx, c, id, SandboxAnswerInput{Answer: answer, Admin: true}); !errors.Is(err, ErrHumanGate) {
				t.Errorf("%s answered %s: %v", name, answer, err)
			}
		}
	}
	if _, err := l.o.AnswerSandboxQuestion(ctx, Human, id, SandboxAnswerInput{Answer: SandboxAnswerProject}); !errors.Is(err, ErrHumanGate) {
		t.Errorf("the project's list without an admin: %v", err)
	}
	if _, err := l.o.AnswerSandboxQuestion(ctx, Human, id, SandboxAnswerInput{Answer: "always"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown answer: %v", err)
	}
	if q := l.waitQuestions(t, 1)[0]; q.Status != model.SandboxQuestionPending {
		t.Fatalf("question = %+v", q)
	}
	l.answer(t, id, SandboxAnswerProject)
	p, err := l.st.GetProject(ctx, l.task.ProjectID)
	if err != nil || !slices.Equal(p.SandboxSettings.Hosts, []string{addr}) {
		t.Errorf("project = %+v, %v", p.SandboxSettings, err)
	}
	if view, err := l.o.GetTask(ctx, l.task.ID); err != nil || view.Sandbox != nil && len(view.Sandbox.Hosts) > 0 {
		t.Errorf("the task lists it too: %+v, %v", view.Sandbox, err)
	}
	wantResponse(t, l.get(t, addr), "reached")
}

// A person's yes comes on top of what an agent held the task down to, and
// counts when that agent wants to use the run.
func TestSandboxYesOnTopOfOnlyHosts(t *testing.T) {
	l := askingTask(t, 50*time.Millisecond, func(_ *sandboxLaunch, task *model.Task) {
		task.Sandbox = &model.TaskSandbox{OnlyHosts: hostList("github.com")}
	})
	ctx := context.Background()
	addr, _ := hostService(t)
	narrow, err := l.o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: l.task.ProjectID, Autostart: boolp(false),
		PermissionMode: strp(model.PermissionAsk), Sandbox: &SandboxInput{OnlyHosts: hostList("github.com")}})
	if err != nil {
		t.Fatal(err)
	}
	reach := func() error {
		task, err := l.st.GetTask(ctx, l.task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return l.o.authorizeSandboxReach(ctx, AgentCaller(narrow.ID), *task, &l.run)
	}
	if err := reach(); err != nil {
		t.Fatalf("before the yes: %v", err)
	}
	wantResponse(t, l.get(t, addr), "nobody has answered yet")
	l.answer(t, l.waitQuestions(t, 1)[0].ID, SandboxAnswerProject)
	if r := taskRecipe(t, l.o, l.task.ID, model.PermissionAsk); !slices.Equal(r.Hosts.List, []string{"github.com", addr}) {
		t.Errorf("the next run reaches %v", r.Hosts.List)
	}
	if err := reach(); !errors.Is(err, ErrHumanGate) {
		t.Errorf("a narrower agent uses the run: %v", err)
	}
}

// What a run may ask is bounded, and a question that cannot be stored is a
// refusal.
func TestSandboxQuestionLimits(t *testing.T) {
	l := askingTask(t, 20*time.Millisecond, nil)
	ctx := context.Background()
	ask := func(port int) error {
		_, err := l.o.raiseHost(ctx, l.run.ID, egress.Question{Host: "a.test", Port: port})
		return err
	}
	for i := range maxSandboxPending {
		if err := ask(1000 + i); err != nil {
			t.Fatal(err)
		}
	}
	if err := ask(1000); err != nil {
		t.Errorf("the same host again: %v", err)
	}
	if err := ask(2000); err == nil || !strings.Contains(err.Error(), "wait for a person") {
		t.Errorf("one more at once: %v", err)
	}
	addr, _ := hostService(t)
	wantResponse(t, l.get(t, addr), "wait for a person")
	for i := 0; i < maxSandboxQuestions; i++ {
		for _, q := range l.questions(t) {
			if q.Status == model.SandboxQuestionPending {
				l.answer(t, q.ID, SandboxAnswerNo)
			}
		}
		if err := ask(3000 + i); err != nil {
			if !strings.Contains(err.Error(), "all it may") {
				t.Errorf("the limit: %v", err)
			}
			break
		}
	}
	if n := len(l.questions(t)); n != maxSandboxQuestions {
		t.Errorf("%d questions were asked", n)
	}
	// Only a live run that asks may ask.
	if _, err := l.o.raiseHost(ctx, "run_none", egress.Question{Host: "a.test", Port: 1}); err == nil {
		t.Error("a run that is not there asked")
	}
	settle(t, l.o, l.task.ID, model.TaskStopped)
	if err := ask(4000); err == nil {
		t.Error("a run that ended asked")
	}
}

func (l sandboxLaunch) questions(t *testing.T) []model.SandboxQuestion {
	t.Helper()
	asked, err := l.st.ListRunSandboxQuestions(context.Background(), l.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return asked
}

// The other modes refuse without asking.
func TestOnlyAskFirstAsksForAHost(t *testing.T) {
	addr, _ := hostService(t)
	for _, mode := range []string{model.PermissionReadOnly, model.PermissionSandbox, model.PermissionFull} {
		l := launchInProject(t, true, "claude", mode, nil)
		wantResponse(t, l.get(t, addr), "HTTP/1.1 403")
		l.waitQuestions(t, 0)
	}
}

func TestSandboxDoingIsPlainAndShort(t *testing.T) {
	call := model.Message{ToolName: "Bash", Content: `{"command":"curl\u202e https://a.test\n\u0007 x","description":"no"}`}
	if got := plainLine(toolCallLine(call), maxSandboxDoing); got != "Bash: curl https://a.test x" {
		t.Errorf("doing = %q", got)
	}
	if got := plainLine(strings.Repeat("x ", 1000), 300); len([]rune(got)) > 301 {
		t.Errorf("%d characters", len([]rune(got)))
	}
}

// A runner's gateway asks over the event stream, and the answer goes back
// there; a runner that cannot do that is given a recipe that refuses.
func TestRunnerAsksForAHost(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	fm := connectMachineRunner(t, o, "rnr_box", nil, runnerapi.FeatureSandboxAsk)
	answers := make(chan runnerapi.ContainerAnswerRequest, 4)
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerAnswer, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerAnswerRequest
		if runnerapi.Decode(w, r, &in) {
			answers <- in
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerAnswerResponse{Heard: true})
		}
	})
	now := time.Now().UTC()
	for task, runner := range map[string]string{"tsk_far": fm.id, "tsk_other": "rnr_other"} {
		if err := st.CreateTask(ctx, model.Task{ID: task, Title: "t", Prompt: "p", RepoPath: t.TempDir(), AgentKind: "claude",
			Status: model.TaskRunning, RunnerID: runner, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateRun(ctx, model.Run{ID: "run_" + task, TaskID: task, RunnerID: runner, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now, Sandbox: recipe}); err != nil {
			t.Fatal(err)
		}
	}
	send := func(run, host string, port int) {
		o.onRunnerEvent(fm.rc, runnerapi.Event{Type: runnerapi.EventSandboxAsk, RunID: run, Ask: &egress.Question{Host: host, Port: port}})
	}
	send("run_tsk_far", "new.test", 443)
	send("run_tsk_far", "new.test", 443) // another stream
	send("run_tsk_far", "New.test/\x1b[2J", 443)
	send("run_tsk_far", "*.test", 443)
	send("run_tsk_other", "new.test", 443) // a run of another runner
	if asked, err := st.ListRunSandboxQuestions(ctx, "run_tsk_other"); err != nil || len(asked) != 0 {
		t.Errorf("a runner asked for a run of another: %+v, %v", asked, err)
	}
	asked, err := st.ListRunSandboxQuestions(ctx, "run_tsk_far")
	if err != nil || len(asked) != 1 || asked[0].Host != "new.test" {
		t.Fatalf("asked = %+v, %v", asked, err)
	}
	out, err := o.AnswerSandboxQuestion(ctx, Human, asked[0].ID, SandboxAnswerInput{Answer: SandboxAnswerTask})
	if err != nil || !out.Notified {
		t.Fatalf("answer = %+v, %v", out, err)
	}
	if in := <-answers; in.RunID != "run_tsk_far" || in.Host != "new.test" || in.Port != 443 || !in.Answer.Open {
		t.Errorf("the runner got %+v", in)
	}
	// Asked again after a restart there: answered at once.
	send("run_tsk_far", "new.test", 443)
	if in := <-answers; !in.Answer.Open {
		t.Errorf("the runner got %+v", in)
	}

	connectMachineRunner(t, o, "rnr_old", nil)
	for runner, want := range map[string]string{fm.id: model.SandboxAsk, "rnr_old": model.SandboxRefuse, "rnr_gone": model.SandboxRefuse} {
		r := *recipe
		if err := o.holdAsking(ctx, model.Task{ID: "tsk_x", RunnerID: runner}, &r); err != nil {
			t.Fatal(err)
		}
		if r.Hosts.Other != (model.SandboxRule{Want: model.SandboxAsk, Now: want}) {
			t.Errorf("%s: %+v, want %s", runner, r.Hosts.Other, want)
		}
	}
}
