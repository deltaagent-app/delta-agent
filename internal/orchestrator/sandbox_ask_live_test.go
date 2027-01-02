//go:build unix

package orchestrator

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
)

// TestLiveSandboxAsks holds connections of a real sandbox while a person is
// asked: one goes on after a yes, one fails at the no, and one that nobody
// answers fails when the time is up, after which a late yes lets the next
// attempt through. Engines as for TestLiveSandboxRecipe; with CONTAINER_LIVE
// the time is the 30 seconds it is in use, else two.
func TestLiveSandboxAsks(t *testing.T) {
	hold := 2 * time.Second
	if os.Getenv("CONTAINER_LIVE") != "" {
		hold = egress.AskHold
	}
	const script = `
get() { curl -s --noproxy '' -m 60 -o /tmp/body -w '%{http_code} %{time_total}' "http://127.0.0.1:$1/"; echo " $(cat /tmp/body; rm -f /tmp/body)"; }
echo "yes $(get YES)"
echo "yesagain $(get YES)"
echo "no $(get NO)"
echo "noagain $(get NO)"
echo "metadata $(curl -s -o /dev/null -w '%{http_code}' http://169.254.169.254/)"
echo "late $(get LATE)"
echo x > asked
n=0; while [ ! -e answered ] && [ $n -lt 300 ]; do sleep 0.1; n=$((n+1)); done
echo "lateagain $(get LATE)"
`
	for _, engine := range liveEngines(t) {
		t.Run(engine, func(t *testing.T) {
			ports, replace := map[int]string{}, []string{}
			for _, name := range []string{"YES", "NO", "LATE"} {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "reached") }))
				t.Cleanup(srv.Close)
				_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
				port, _ := strconv.Atoi(p)
				ports[port] = name
				replace = append(replace, name, p)
			}
			ctx := context.Background()
			live := liveSandbox(t, engine, model.PermissionAsk, strings.NewReplacer(replace...).Replace(script), false, nil, nil,
				func(o *Orchestrator, task model.Task, run model.Run) {
					o.asks.hold = hold
					p, err := o.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: task.RepoPath, Sandbox: true})
					if err != nil {
						t.Fatal(err)
					}
					task.ProjectID, task.Title, task.Prompt = p.ID, "x", "x"
					task.Status, task.PermissionMode = model.TaskRunning, model.PermissionAsk
					run.Attempt, run.Status, run.StartedAt = 1, model.RunRunning, time.Now()
					if err := o.st.CreateTask(ctx, task); err != nil {
						t.Fatal(err)
					}
					if err := o.st.CreateRun(ctx, run); err != nil {
						t.Fatal(err)
					}
				})
			type result struct {
				out []byte
				err error
			}
			done := make(chan result, 1)
			go func() {
				out, err := live.cmd.CombinedOutput()
				done <- result{out, err}
			}()
			asked := func(name string) model.SandboxQuestion {
				t.Helper()
				var q model.SandboxQuestion
				waitUntil(t, "no question about "+name, func() bool {
					all, err := live.o.st.ListTaskSandboxQuestions(ctx, live.task.ID)
					i := slices.IndexFunc(all, func(q model.SandboxQuestion) bool {
						return ports[q.Port] == name && q.Status == model.SandboxQuestionPending
					})
					if err != nil || i < 0 {
						return false
					}
					q = all[i]
					return true
				})
				return q
			}
			answer := func(q model.SandboxQuestion, a string) {
				t.Helper()
				if _, err := live.o.AnswerSandboxQuestion(ctx, Human, q.ID, SandboxAnswerInput{Answer: a}); err != nil {
					t.Fatal(err)
				}
			}
			answer(asked("YES"), SandboxAnswerTask)
			answer(asked("NO"), SandboxAnswerNo)
			late := asked("LATE")
			for end := time.Now().Add(hold + 20*time.Second); ; time.Sleep(50 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(live.repo, "asked")); err == nil {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the connection that nobody answered did not fail")
				}
			}
			answer(late, SandboxAnswerTask)
			if err := os.WriteFile(filepath.Join(live.repo, "answered"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			r := <-done
			t.Logf("\n%s", r.out)
			if r.err != nil {
				t.Fatal(r.err)
			}
			got := liveAnswers(r.out)
			for name, code := range map[string]string{"yes": "200", "yesagain": "200", "no": "403", "noagain": "403", "late": "403", "lateagain": "200"} {
				if f := strings.Fields(got[name]); len(f) < 2 || f[0] != code || (code == "200") != strings.Contains(got[name], "reached") {
					t.Errorf("%s = %q, want %s", name, got[name], code)
				}
			}
			if f := strings.Fields(got["late"]); len(f) > 1 {
				if took, _ := strconv.ParseFloat(f[1], 64); took < hold.Seconds()-0.5 || took > hold.Seconds()+5 {
					t.Errorf("nobody answered for %.1fs, want %v", took, hold)
				}
			}
			if got["metadata"] != "403" {
				t.Errorf("metadata = %q", got["metadata"])
			}
			if all, err := live.o.st.ListTaskSandboxQuestions(ctx, live.task.ID); err != nil || len(all) != 3 {
				t.Errorf("%d questions, %v, want 3: %+v", len(all), err, all)
			}
		})
	}
}
