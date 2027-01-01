package transcript

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Rows as OpenCode 2.7.0 wrote them (captured 30 Dec 2026).
const (
	opencodeRefusedSignIn    = `{"time":{"created":5},"outcome":"failed","error":{"type":"provider.auth","message":"Request failed: 401"}}`
	opencodeModelUnavailable = `{"time":{"created":5},"outcome":"failed","error":{"type":"provider.no-route","message":"Model unavailable: openai/gpt-5.4-mini"}}`
	opencodeOutOfFunds       = `{"type":"provider.quota","message":"Insufficient account funds","status":402}`
)

type opencodeRow struct{ id, typ, data string }

// openCodeTurn installs a session with these rows and returns its source and
// the database's path.
func openCodeTurn(t *testing.T, rows ...opencodeRow) (Source, string) {
	t.Helper()
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	mustExec(t, db, `DELETE FROM session_message WHERE session_id = ?`, openCodeV2Session)
	for i, r := range rows {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, ?, ?, 1, 1, ?)`, r.id, openCodeV2Session, r.typ, i+1, r.data)
	}
	src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{AgentKind: AgentOpenCode, AgentSessionID: openCodeV2Session})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src, openCodeDBPath(home)
}

// A turn that failed shows its error once in the conversation, and LastTurn
// gives the same error.
func TestOpenCodeFailedTurn(t *testing.T) {
	user := opencodeRow{"u", "user", `{"text":"go"}`}
	wantUser := wantMessage{model.RoleUser, model.KindText, "go", "", "opencode:u:0:text"}
	failed := func(text, reason, key string) wantMessage {
		return wantMessage{model.RoleSystem, model.KindError, text, reason, key}
	}
	for name, c := range map[string]struct {
		rows []opencodeRow
		want []wantMessage
		end  TurnEnd
	}{
		"refused sign-in": {
			[]opencodeRow{user, {"i", "idle", opencodeRefusedSignIn}},
			[]wantMessage{wantUser, failed("Request failed: 401", "", "opencode:i:0:error")},
			TurnEnd{Ended: true, Error: "Request failed: 401"},
		},
		"unavailable model": {
			[]opencodeRow{{"s", "agent-switched", `{}`}, user, {"i", "idle", opencodeModelUnavailable}},
			[]wantMessage{wantUser, failed("Model unavailable: openai/gpt-5.4-mini", "", "opencode:i:0:error")},
			TurnEnd{Ended: true, Error: "Model unavailable: openai/gpt-5.4-mini"},
		},
		"a reply that broke off has its error in two rows": {
			[]opencodeRow{user,
				{"a", "assistant", `{"time":{"completed":4},"content":[],"error":` + opencodeOutOfFunds + `}`},
				{"i", "idle", `{"outcome":"failed","error":` + opencodeOutOfFunds + `}`}},
			[]wantMessage{wantUser, failed("Insufficient account funds", "", "opencode:a:0:error")},
			TurnEnd{Ended: true, Error: "Insufficient account funds"},
		},
		"the same error again in the next turn": {
			[]opencodeRow{user, {"i", "idle", opencodeRefusedSignIn}, {"u2", "user", `{"text":"again"}`}, {"i2", "idle", opencodeRefusedSignIn}},
			[]wantMessage{wantUser, failed("Request failed: 401", "", "opencode:i:0:error"),
				{model.RoleUser, model.KindText, "again", "", "opencode:u2:0:text"}, failed("Request failed: 401", "", "opencode:i2:0:error")},
			TurnEnd{Ended: true, Error: "Request failed: 401"},
		},
		"a used-up plan": {
			[]opencodeRow{user, {"i", "idle", `{"outcome":"failed","error":{"type":"provider.go-limit","message":"Limit"}}`}},
			[]wantMessage{wantUser, failed("Limit", model.ErrorUsageLimit, "opencode:i:0:error")},
			TurnEnd{Ended: true, Error: "Limit"},
		},
		"interrupted": {
			[]opencodeRow{user, {"i", "idle", `{"outcome":"interrupted"}`}},
			[]wantMessage{wantUser}, TurnEnd{Ended: true},
		},
		"succeeded": {
			[]opencodeRow{user, {"i", "idle", `{"outcome":"succeeded"}`}},
			[]wantMessage{wantUser}, TurnEnd{Ended: true},
		},
		"a next turn that has not ended": {
			[]opencodeRow{{"i", "idle", opencodeRefusedSignIn}, user},
			[]wantMessage{failed("Request failed: 401", "", "opencode:i:0:error"), wantUser}, TurnEnd{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			src, path := openCodeTurn(t, c.rows...)
			msgs, _, err := src.Read(context.Background(), Cursor{})
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			assertMessages(t, msgs, c.want)
			end, err := LastTurn(context.Background(), AgentOpenCode, path, openCodeV2Session)
			if err != nil || end != c.end {
				t.Fatalf("LastTurn = %+v, %v; want %+v", end, err, c.end)
			}
		})
	}
}

// The two rows of one error can come in separate reads.
func TestOpenCodeFailedTurnReadInParts(t *testing.T) {
	src, _ := openCodeTurn(t,
		opencodeRow{"u", "user", `{"text":"go"}`},
		opencodeRow{"a", "assistant", `{"time":{"completed":4},"content":[],"error":` + opencodeOutOfFunds + `}`},
		opencodeRow{"i", "idle", `{"outcome":"failed","error":` + opencodeOutOfFunds + `}`})
	msgs, cur, err := src.Read(context.Background(), Cursor{Offset: 2})
	if err != nil || len(msgs) != 0 || cur.Offset != 3 {
		t.Fatalf("Read after the reply = %+v, cursor %d, %v; want nothing new", msgs, cur.Offset, err)
	}
}

func TestLastTurnWithoutALog(t *testing.T) {
	if _, err := LastTurn(context.Background(), AgentClaude, "/x", "s"); !errors.Is(err, ErrUnsupportedAgent) {
		t.Errorf("claude: %v, want ErrUnsupportedAgent", err)
	}
	if _, err := LastTurn(context.Background(), AgentOpenCode, "", "s"); !errors.Is(err, ErrNoTranscript) {
		t.Errorf("no path: %v, want ErrNoTranscript", err)
	}
}
