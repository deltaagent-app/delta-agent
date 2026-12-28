package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The two captures keep just the accounting fields of the rows around
// a compaction, read from OpenCode's database on 2026-12-18.
func TestOpenCodeContextAcrossCompaction(t *testing.T) {
	for _, tc := range []struct {
		table                                     string
		start, cached, before, after, afterCached int64
		trigger                                   string
	}{
		{"session_message", 846307, 841600, 864840, 61318, 19328, "auto"},
		{"message", 369119, 363008, 132299, 42765, 15872, ""},
	} {
		t.Run(tc.table, func(t *testing.T) {
			ctx := context.Background()
			raw, err := os.ReadFile("testdata/opencode/" + tc.table + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var rows []struct {
				Type    string
				Created int64 `json:"time_created"`
				Data    json.RawMessage
			}
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}

			home := t.TempDir()
			path := openCodeDBPath(home)
			const session = openCodeV2Session
			var db *sql.DB
			if tc.table == "session_message" {
				db = installOpenCodeV2Fixture(t, home, "/repo", ctxT0)
				mustExec(t, db, "DELETE FROM session_message")
			} else {
				installOpenCodeFixture(t, home, session)
				db, err = sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				mustExec(t, db, "DELETE FROM message")
			}
			add := func(id, sid, typ string, seq int, at int64, data string) {
				if tc.table == "session_message" {
					mustExec(t, db, "INSERT INTO session_message VALUES (?,?,?,?,?,?,?)", id, sid, typ, seq, at, at, data)
				} else {
					mustExec(t, db, "INSERT INTO message VALUES (?,?,?,?)", id, sid, at, data)
				}
			}
			open := func(since time.Time, until *time.Time) UsageReader {
				src, err := (&opencodeAdapter{home: home}).Open(ctx, RunRef{AgentSessionID: session, Since: since, ContextUntil: until})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = src.Close() })
				return src.(UsageReader)
			}
			read := func(src UsageReader) Usage {
				u, err := src.Usage(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return u
			}
			first, summary, next := rows[0], rows[1], rows[2]
			at := time.UnixMilli(summary.Created).UTC()
			add("a", session, first.Type, 1, first.Created, string(first.Data))
			add("child", "ses_child", "assistant", 2, first.Created+1, `{"role":"assistant","time":{"completed":1},"tokens":{"input":999999}}`)
			live := open(time.Time{}, nil)
			want := model.RunContext{Calls: 1, StartTokens: tc.start, StartCachedTokens: tc.cached, PeakTokens: tc.start}
			if tc.table == "session_message" {
				add("b", session, summary.Type, 3, summary.Created, `{"status":"running","reason":"auto"}`)
				assertContext(t, read(live).Context, want)
				mustExec(t, db, "UPDATE session_message SET data=? WHERE id='b'", string(summary.Data))
			} else {
				add("b", session, summary.Type, 3, summary.Created, string(summary.Data))
			}
			want.Compactions = 1
			want.Compacted = []model.RunCompaction{{At: &at, BeforeTokens: tc.before, Trigger: tc.trigger}}
			pending := read(live)
			assertContext(t, pending.Context, want)
			add("c", session, next.Type, 4, next.Created, string(next.Data))
			add("d", session, "assistant", 5, next.Created+10000, `{"role":"assistant","time":{"completed":1},"tokens":{"input":40000,"cache":{"read":1000,"write":20000}}}`)
			want.Compacted[0].AfterTokens = tc.after
			want.Calls, want.CacheRewrites, want.CacheRewriteTokens = 3, 1, 60000
			whole := read(live)
			assertContext(t, whole.Context, want)
			assertContext(t, read(live).Context, want)
			if pending.Context.Compacted[0].AfterTokens != 0 {
				t.Fatal("later read changed earlier snapshot")
			}

			// Include both endpoints, excluding the previous compaction
			// and the next cold call. Session totals stay cumulative.
			start := time.UnixMilli(next.Created)
			bounded := read(open(start, &start))
			one := model.RunContext{Calls: 1, StartTokens: tc.after, StartCachedTokens: tc.afterCached, PeakTokens: tc.after}
			assertContext(t, bounded.Context, one)
			if bounded.Input != whole.Input || bounded.CostUSD != whole.CostUSD {
				t.Fatalf("recovery changed session totals: %+v vs %+v", bounded, whole)
			}
			got, err := OpenCodeLogContext(ctx, path, session, start, start)
			if err != nil {
				t.Fatal(err)
			}
			assertContext(t, got, one)
			got, err = OpenCodeLogContext(ctx, path, session, time.Time{}, at)
			if err != nil {
				t.Fatal(err)
			}
			assertContext(t, got, *pending.Context)
		})
	}
}
