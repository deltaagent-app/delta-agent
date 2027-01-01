//go:build unix

package runner

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// How the last turn of an OpenCode run ended is read here, for the error of
// turn.settled.
func TestTranscriptLastTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session_v2 (id text PRIMARY KEY)`,
		`CREATE TABLE session_message (id text PRIMARY KEY, session_id text, type text, seq integer, data text)`,
		`INSERT INTO session_message VALUES ('u', 's', 'user', 1, '{"text":"go"}')`,
		`INSERT INTO session_message VALUES ('i', 's', 'idle', 2,
			'{"outcome":"failed","error":{"type":"provider.auth","message":"Request failed: 401"}}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	body, _ := json.Marshal(runnerapi.PendingRequest{What: runnerapi.PendingLastTurn, Kind: transcript.AgentOpenCode, Path: path, Session: "s"})
	rec := httptest.NewRecorder()
	testRunner(t).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathTranscriptPending, bytes.NewReader(body)))
	var out runnerapi.PendingResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("last turn: %d %s", rec.Code, rec.Body)
	}
	if want := (transcript.TurnEnd{Ended: true, Error: "Request failed: 401"}); out.Turn != want {
		t.Fatalf("last turn = %+v, want %+v", out.Turn, want)
	}
}
