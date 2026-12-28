package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// agentTables are the tables the archiving of named agents may touch, and
// those it must leave alone.
var agentTables = []string{
	"agent_profile", "profile_skill", "schedule", "task_trigger", "template", "task",
	"issue", "event", "memory", "learning", "rubric", "skill", "agent_setup",
}

// dumpTables reads every row of agentTables as text, keyed by table and by
// the order they were written in.
func dumpTables(t *testing.T, db *sql.DB) map[string][]map[string]string {
	t.Helper()
	out := map[string][]map[string]string{}
	for _, table := range agentTables {
		rows, err := db.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			for i := range values {
				values[i] = new(sql.NullString)
			}
			if err := rows.Scan(values...); err != nil {
				t.Fatal(err)
			}
			row := map[string]string{}
			for i, col := range cols {
				row[col] = values[i].(*sql.NullString).String
			}
			out[table] = append(out[table], row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
	return out
}

func seedNamedAgents(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO project (id, name, path, permission_mode, unattended_permission_mode, created_at, updated_at) VALUES
			('prj_a', 'A', '/a', 'full', 'full', 1, 1), ('prj_b', 'B', '/b', 'full', 'full', 1, 1)`,
		`INSERT INTO rubric (id, project_id, name, criteria, created_at, updated_at) VALUES ('rbc_1', 'prj_a', 'Ship', '["Tests pass"]', 1, 1)`,
		`INSERT INTO agent_profile (id, project_id, name, role, instructions, agent_kind, agent_model, agent_effort, agent_account,
			repo_path, worktree, archived, rubric_id, permission_mode, platform_core, autocompact_tokens, created_at, updated_at) VALUES
			('prf_a', 'prj_a', 'Release "quoted"', 'Ships', 'Line one' || char(10) || 'line two', 'claude', 'claude-opus,newest', 'high', 'cacct_1', '/a/sub', 1, 0, 'rbc_1', 'read_only', 1, 90000, 1, 5),
			('prf_old', 'prj_a', 'Retired', '', '', NULL, NULL, NULL, NULL, NULL, 0, 1, NULL, NULL, 0, 0, 1, 5),
			('prf_b', 'prj_b', 'Of B', '', 'Text of B', NULL, NULL, NULL, NULL, NULL, 0, 0, NULL, 'full', 0, 0, 1, 5)`,
		`INSERT INTO skill (id, project_id, name, archived, created_at, updated_at) VALUES
			('skl_1', 'prj_a', 'One', 0, 1, 1), ('skl_2', 'prj_a', 'Archived two', 1, 1, 1)`,
		`INSERT INTO profile_skill (profile_id, skill_id) VALUES ('prf_a', 'skl_1'), ('prf_a', 'skl_2')`,
		`INSERT INTO memory (id, project_id, content, scope, profile_id, pinned, created_at, updated_at) VALUES
			('mem_1', 'prj_a', 'late', 'profile', 'prf_a', 0, 1, 1), ('mem_2', 'prj_a', 'pinned', 'profile', 'prf_a', 1, 1, 1),
			('mem_b', 'prj_b', 'of B', 'profile', 'prf_a', 1, 1, 1), ('mem_all', 'prj_a', 'of the project', 'global', NULL, 1, 1, 1)`,
		`INSERT INTO template (id, project_id, name, prompt, permission_mode, created_at, updated_at) VALUES ('tpl_1', 'prj_a', 'T', 'p', 'ask', 1, 1)`,
		`INSERT INTO task (id, project_id, title, prompt, repo_path, agent_kind, status, profile_id, context, context_inputs, permission_mode, created_at, updated_at)
			VALUES ('tsk_1', 'prj_a', 't', 'p', '/a', 'claude', 'queued', 'prf_a', 'as it was', '{"skill_ids":["skl_1"],"memory_ids":[]}', 'read_only', 1, 1)`,
		`INSERT INTO learning (id, project_id, task_id, run_id, profile_id, kind, content, fingerprint, created_at, updated_at)
			VALUES ('lrn_1', 'prj_a', 'tsk_1', 'run_1', 'prf_a', 'memory', 'c', 'f', 1, 1)`,
		`INSERT INTO issue (id, project_id, number, title, status, assignee, created_at, updated_at) VALUES
			('iss_a', 'prj_a', 1, 'i', 'todo', 'prf_a', 7, 7), ('iss_gone', 'prj_a', 2, 'i', 'todo', 'prf_gone', 7, 7),
			('iss_me', 'prj_a', 3, 'i', 'todo', 'me', 7, 7), ('iss_usr', 'prj_a', 4, 'i', 'todo', 'usr_1', 7, 7), ('iss_none', 'prj_a', 5, 'i', 'todo', '', 7, 7)`,
		`INSERT INTO agent_setup (id, project_id, task_id, status, created_at, updated_at) VALUES
			('set_open', 'prj_a', 'tsk_1', 'proposed', 1, 1), ('set_done', 'prj_b', 'tsk_2', 'applied', 1, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	for i, mode := range append([]string{""}, model.PermissionModes...) {
		for _, agent := range []string{"prf_a", "prf_old", "prf_gone", "prf_b", ""} {
			for _, enabled := range []int{0, 1} {
				id := fmt.Sprintf("%d_%s_%d", i, agent, enabled)
				if _, err := db.Exec(`INSERT INTO schedule (id, project_id, name, prompt, profile_id, template_id, agent_kind, agent_model,
					permission_mode, interval_minutes, enabled, next_run_at, created_at, updated_at)
					VALUES (?, 'prj_a', ?, 'p', NULLIF(?, ''), 'tpl_1', 'codex', 'gpt-6.1-sol', ?, 60, ?, 99, 1, 1)`,
					"sch_"+id, id, agent, mode, enabled); err != nil {
					t.Fatal(err)
				}
				for _, action := range []string{"task", "issue"} {
					if _, err := db.Exec(`INSERT INTO task_trigger (id, project_id, name, prompt, profile_id, permission_mode,
						enabled, action, secret_hash, created_at, updated_at)
						VALUES (?, 'prj_a', ?, 'p', NULLIF(?, ''), ?, ?, ?, 'h', 1, 1)`,
						"trg_"+action+"_"+id, id, agent, mode, enabled, action); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
}

// changedColumns lists what differs between two versions of a row, without
// the columns the migration added.
func changedColumns(before, after map[string]string) []string {
	var out []string
	for col, v := range before {
		if after[col] != v {
			out = append(out, col)
		}
	}
	slices.Sort(out)
	return out
}

// TestArchiveNamedAgents upgrades a database with agents in use everywhere and
// checks row by row that only what the archiving is for has changed.
func TestArchiveNamedAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.db")
	db := openSchema(t, path, 115)
	seedNamedAgents(t, db)
	before := dumpTables(t, db)
	_ = db.Close()
	st := migrateSchema(t, path, 118)
	after := dumpTables(t, st.db)

	wantKept := model.KeptSettings{
		Name: `Release "quoted"`, AgentID: "prf_a", Role: "Ships", Instructions: "Line one\nline two",
		AgentKind: "claude", AgentModel: "claude-opus,newest", AgentEffort: "high", AgentAccount: "cacct_1",
		RepoPath: "/a/sub", Worktree: true, PlatformCore: true, AutocompactTokens: 90000,
		PermissionMode: "read_only", RubricID: "rbc_1",
		SkillIDs: []string{"skl_2", "skl_1"}, MemoryIDs: []string{"mem_2", "mem_1"},
	}
	for table, rows := range before {
		if table != "event" && len(after[table]) != len(rows) {
			t.Fatalf("%s: %d rows, had %d", table, len(after[table]), len(rows))
		}
		for i, was := range rows {
			is := after[table][i]
			changed := strings.Join(changedColumns(was, is), " ")
			want := ""
			switch table {
			case "agent_profile":
				if was["archived"] == "0" {
					want = "archived"
				}
				if (is["retired_at"] != "") != (was["archived"] == "0") || is["archived"] != "1" {
					t.Errorf("%s: archived %s, retired_at %q", was["id"], is["archived"], is["retired_at"])
				}
			case "issue":
				if strings.HasPrefix(was["assignee"], "prf_") {
					want = "assignee"
				}
			case "agent_setup":
				if was["status"] == "proposed" {
					want = "status updated_at"
				}
			case "schedule", "task_trigger":
				reason, kept := "", false
				switch was["profile_id"] {
				case "prf_a":
					kept = true
				case "prf_old":
					reason, kept = model.PausedAgentArchived, true
				case "prf_gone":
					reason = model.PausedAgentMissing
				case "prf_b":
					reason = model.PausedAgentOtherProject
				}
				if was["action"] == model.TriggerActionIssue {
					reason = ""
				}
				if was["profile_id"] != "" {
					want = "profile_id"
				}
				if reason != "" && was["enabled"] == "1" {
					want = "enabled profile_id"
				}
				if is["paused_reason"] != reason || (is["kept_settings"] != "") != kept {
					t.Errorf("%s: reason %q, kept %q; want %q, %v", was["id"], is["paused_reason"], is["kept_settings"], reason, kept)
				}
				if was["profile_id"] == "prf_a" {
					var got model.KeptSettings
					if err := json.Unmarshal([]byte(is["kept_settings"]), &got); err != nil || !reflect.DeepEqual(got, wantKept) {
						t.Errorf("%s keeps %+v (%v)\nwant %+v", was["id"], got, err, wantKept)
					}
				}
			}
			if changed != want {
				t.Errorf("%s %s: changed %q, want %q", table, was["id"], changed, want)
			}
		}
	}
	notes := map[string]string{}
	for _, e := range after["event"][len(before["event"]):] {
		if e["type"] != EventIssueAgentUnassigned {
			t.Errorf("unexpected event %+v", e)
		}
		notes[e["issue_id"]] = e["payload"]
	}
	if want := map[string]string{
		"iss_a": `{"agent_id":"prf_a","agent_name":"Release \"quoted\""}`, "iss_gone": `{"agent_id":"prf_gone"}`,
	}; !reflect.DeepEqual(notes, want) {
		t.Errorf("notes = %v, want %v", notes, want)
	}

	// What one project is told leaves the other's agents out.
	ctx := context.Background()
	got, err := st.ArchivedAgents(ctx, "prj_a")
	if err != nil || got.Count != 1 || got.ArchivedAt == nil || got.Kept == 0 || got.Paused == 0 {
		t.Errorf("archived agents of prj_a = %+v, %v", got, err)
	}
	if got, err = st.ArchivedAgents(ctx, ""); err != nil || got.Count != 2 {
		t.Errorf("archived agents = %+v, %v", got, err)
	}

	// A second run finds nothing left to do.
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := archiveNamedAgents(ctx, tx, st.log); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if again := dumpTables(t, st.db); !reflect.DeepEqual(again, after) {
		t.Error("a second run changed the database")
	}
}

// TestArchiveNamedAgentsInterrupted stops the upgrade at its last write, after
// the schedules, triggers and issues were changed, and at its first one. Each
// time the database is as it was, and the next start finishes the work.
func TestArchiveNamedAgentsInterrupted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.db")
	db := openSchema(t, path, 115)
	defer db.Close()
	seedNamedAgents(t, db)
	before := dumpTables(t, db)
	ctx := context.Background()
	for _, table := range []string{"agent_profile", "schedule"} {
		if _, err := db.Exec(`CREATE TRIGGER stop_upgrade BEFORE UPDATE ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'power cut'); END`); err != nil {
			t.Fatal(err)
		}
		if st, err := Open(path); err == nil {
			_ = st.Close()
			t.Fatalf("upgrade went through a failing write to %s", table)
		} else if !strings.Contains(err.Error(), "power cut") {
			t.Fatalf("upgrade: %v", err)
		}
		if got := dumpTables(t, db); !reflect.DeepEqual(got, before) {
			t.Fatalf("an upgrade that failed on %s left changes behind", table)
		}
		var applied bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 118)`).Scan(&applied); err != nil || applied {
			t.Fatalf("migration 118 recorded as applied: %v, %v", applied, err)
		}
		if _, err := db.Exec(`DROP TRIGGER stop_upgrade`); err != nil {
			t.Fatal(err)
		}
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("next start: %v", err)
	}
	defer st.Close()
	if got, err := st.ArchivedAgents(ctx, ""); err != nil || got.Count != 2 || got.Kept == 0 {
		t.Fatalf("archived agents after the next start = %+v, %v", got, err)
	}
}
