package orchestrator

import (
	"database/sql"
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// endOpenCodeTurn adds the idle row that ends the turn of an opencodeLog.
func endOpenCodeTurn(t *testing.T, path, data string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_i', ?, 'idle', 3, 3, 3, ?)`, opencodeTestSession, data); err != nil {
		t.Fatal(err)
	}
}

// settledError is the error of the task's one turn.settled event.
func settledError(t *testing.T, q *openQuestionTest) string {
	t.Helper()
	events, err := q.st.ListEvents(t.Context(), q.taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range events {
		if e.Type == "turn.settled" {
			text, _ := e.Payload["error"].(string)
			found = append(found, text)
		}
	}
	if len(found) != 1 {
		t.Fatalf("turn.settled events with errors %q, want one", found)
	}
	return found[0]
}

// A turn the model provider refused settles with the provider's error.
func TestTurnSettledCarriesOpenCodesError(t *testing.T) {
	for name, c := range map[string]struct{ idle, want string }{
		"refused sign-in": {
			`{"outcome":"failed","error":{"type":"provider.auth","message":"Request failed: 401"}}`, "Request failed: 401",
		},
		"unavailable model": {
			`{"outcome":"failed","error":{"type":"provider.no-route","message":"Model unavailable: openai/gpt-5.4-mini"}}`,
			"Model unavailable: openai/gpt-5.4-mini",
		},
		"succeeded":         {`{"outcome":"succeeded"}`, ""},
		"end never written": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			q := newOpenQuestionTest(t, transcript.AgentOpenCode, model.TaskRunning, "")
			path := opencodeLog(t)
			if c.idle != "" {
				endOpenCodeTurn(t, path, c.idle)
			}
			setOpenCodeRun(q.o, q.taskID, path)
			q.o.finishTurn(q.taskID, 1, nil)
			if got := q.view(t).Task.Status; got != model.TaskReview {
				t.Fatalf("status = %s, want review", got)
			}
			if got := settledError(t, q); got != c.want {
				t.Fatalf("error = %q, want %q", got, c.want)
			}
		})
	}
}

// OpenCode can write the end of the turn just after its screen went idle.
func TestTurnSettledWaitsForOpenCodesLog(t *testing.T) {
	q := newOpenQuestionTest(t, transcript.AgentOpenCode, model.TaskRunning, "")
	q.o.timing.turnEndWait, q.o.timing.turnEndPoll = 10*time.Second, 10*time.Millisecond
	path := opencodeLog(t)
	setOpenCodeRun(q.o, q.taskID, path)
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.o.finishTurn(q.taskID, 1, nil)
	}()
	for deadline := time.Now().Add(5 * time.Second); q.view(t).Task.Status != model.TaskReview; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the task did not settle")
		}
	}
	endOpenCodeTurn(t, path, `{"outcome":"failed","error":{"type":"provider.auth","message":"Request failed: 401"}}`)
	<-done
	if got := settledError(t, q); got != "Request failed: 401" {
		t.Fatalf("error = %q", got)
	}
}

// The log of a runner's run is read on the runner.
func TestRunnerLastTurn(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_turn", nil)
	var asked runnerapi.PendingRequest
	fm.mux.HandleFunc("POST "+runnerapi.PathTranscriptPending, func(w http.ResponseWriter, r *http.Request) {
		if runnerapi.Decode(w, r, &asked) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.PendingResponse{Turn: transcript.TurnEnd{Ended: true, Error: "Request failed: 401"}})
		}
	})
	end, err := o.lastTurn(t.Context(), model.Run{
		AgentKind: transcript.AgentOpenCode, RunnerID: fm.id, TranscriptPath: "/runner/opencode.db", AgentSessionID: "ses_1",
	})
	if err != nil || end.Error != "Request failed: 401" {
		t.Fatalf("last turn = %+v, %v", end, err)
	}
	if asked.What != runnerapi.PendingLastTurn || asked.Path != "/runner/opencode.db" || asked.Session != "ses_1" {
		t.Fatalf("asked %+v", asked)
	}
}
