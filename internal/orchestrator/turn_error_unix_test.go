//go:build unix

package orchestrator

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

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
