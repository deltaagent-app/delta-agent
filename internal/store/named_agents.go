package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// EventIssueAgentUnassigned is the note on an issue whose named agent was
// archived: its assignee is cleared, and the payload's agent_name names it. (An
// issue event's agent is the one that acted.)
const EventIssueAgentUnassigned = "issue.agent_unassigned"

// archiveNamedAgents is the step of migration 0118. It copies what each named
// agent gave to the schedules and triggers that used it, clears the
// assignee of issues assigned to one, closes project setups that still wait
// for approval and archives every named agent, all in the migration's own
// transaction. Its SQL reads the schema as of 0118 and nothing newer.
func archiveNamedAgents(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	now := time.Now().UTC().UnixMilli()
	agents, err := readNamedAgents(ctx, tx)
	if err != nil {
		return fmt.Errorf("read named agents: %w", err)
	}
	kept, paused := 0, 0
	for _, table := range []string{"schedule", "task_trigger"} {
		k, p, err := keepAgentSettings(ctx, tx, table, agents)
		if err != nil {
			return fmt.Errorf("keep agent settings of %s: %w", table, err)
		}
		kept, paused = kept+k, paused+p
	}
	issues, err := unassignNamedAgents(ctx, tx, agents, now)
	if err != nil {
		return fmt.Errorf("unassign named agents: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_setup SET status = 'discarded', updated_at = ?
		WHERE status IN ('scanning', 'proposed')`, now); err != nil {
		return fmt.Errorf("close project setups: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE agent_profile SET archived = 1, retired_at = ? WHERE archived = 0`, now)
	if err != nil {
		return fmt.Errorf("archive named agents: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		log.Info("named agents archived; schedules and triggers keep their settings",
			"agents", n, "kept", kept, "paused", paused, "issues_unassigned", issues)
	}
	return nil
}

// namedAgent is one agent_profile row as migration 0118 finds it.
type namedAgent struct {
	projectID string
	archived  bool
	kept      model.KeptSettings
}

func readNamedAgents(ctx context.Context, tx *sql.Tx) (map[string]*namedAgent, error) {
	agents := make(map[string]*namedAgent)
	err := eachRow(ctx, tx, `
		SELECT id, COALESCE(project_id, ''), archived, name, COALESCE(role, ''),
		       COALESCE(instructions, ''), COALESCE(agent_kind, ''),
		       COALESCE(agent_model, ''), COALESCE(agent_effort, ''),
		       COALESCE(agent_account, ''), COALESCE(repo_path, ''), worktree,
		       platform_core, autocompact_tokens, COALESCE(permission_mode, ''),
		       COALESCE(rubric_id, '')
		FROM agent_profile`, func(rows *sql.Rows) error {
		a := &namedAgent{kept: model.KeptSettings{SkillIDs: []string{}, MemoryIDs: []string{}}}
		k := &a.kept
		if err := rows.Scan(&k.AgentID, &a.projectID, &a.archived, &k.Name, &k.Role,
			&k.Instructions, &k.AgentKind, &k.AgentModel, &k.AgentEffort,
			&k.AgentAccount, &k.RepoPath, &k.Worktree, &k.PlatformCore,
			&k.AutocompactTokens, &k.PermissionMode, &k.RubricID); err != nil {
			return err
		}
		agents[k.AgentID] = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Archived skills and memories are kept too: a task leaves them out
	// while they are archived, as it did with the agent.
	link := func(query string, add func(k *model.KeptSettings, id string)) error {
		return eachRow(ctx, tx, query, func(rows *sql.Rows) error {
			var agentID, id string
			if err := rows.Scan(&agentID, &id); err != nil {
				return err
			}
			if a := agents[agentID]; a != nil {
				add(&a.kept, id)
			}
			return nil
		})
	}
	if err := link(`
		SELECT ps.profile_id, s.id FROM profile_skill ps
		JOIN skill s ON s.id = ps.skill_id
		ORDER BY s.name ASC, s.id ASC`, func(k *model.KeptSettings, id string) {
		k.SkillIDs = append(k.SkillIDs, id)
	}); err != nil {
		return nil, err
	}
	// A task got its agent's memories only within the project; an agent
	// without a project got them wherever they are.
	if err := link(`
		SELECT m.profile_id, m.id FROM memory m
		JOIN agent_profile p ON p.id = m.profile_id
		WHERE m.scope = 'profile'
		  AND (COALESCE(p.project_id, '') = '' OR COALESCE(m.project_id, '') = p.project_id)
		ORDER BY m.pinned DESC, m.importance DESC, m.updated_at DESC, m.id ASC`,
		func(k *model.KeptSettings, id string) {
			k.MemoryIDs = append(k.MemoryIDs, id)
		}); err != nil {
		return nil, err
	}
	return agents, nil
}

// keepAgentSettings gives every row of table that names an agent that agent's
// settings and clears the reference. A row whose runs were refused, because
// the agent is archived, gone or of another project, is switched off with the
// reason instead of starting to run now. An issue trigger never used its
// agent, so it keeps running.
func keepAgentSettings(ctx context.Context, tx *sql.Tx, table string, agents map[string]*namedAgent) (kept, paused int, err error) {
	action := "'task'"
	if table == "task_trigger" {
		action = "action"
	}
	type row struct{ id, projectID, agentID, action string }
	var rows []row
	err = eachRow(ctx, tx, `
		SELECT id, COALESCE(project_id, ''), profile_id, `+action+` FROM `+table+`
		WHERE COALESCE(profile_id, '') <> ''`, func(r *sql.Rows) error {
		var x row
		if err := r.Scan(&x.id, &x.projectID, &x.agentID, &x.action); err != nil {
			return err
		}
		rows = append(rows, x)
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	for _, x := range rows {
		var settings any
		reason := ""
		switch a := agents[strings.TrimSpace(x.agentID)]; {
		case a == nil:
			reason = model.PausedAgentMissing
		case strings.TrimSpace(a.projectID) != strings.TrimSpace(x.projectID):
			reason = model.PausedAgentOtherProject
		default:
			raw, err := json.Marshal(a.kept)
			if err != nil {
				return 0, 0, err
			}
			settings = string(raw)
			kept++
			if a.archived {
				reason = model.PausedAgentArchived
			}
		}
		if x.action == model.TriggerActionIssue {
			reason = ""
		}
		if reason != "" {
			paused++
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE `+table+`
			SET profile_id = NULL, kept_settings = ?, paused_reason = ?,
			    enabled = CASE WHEN ? = '' THEN enabled ELSE 0 END
			WHERE id = ?`, settings, reason, reason, x.id); err != nil {
			return 0, 0, err
		}
	}
	return kept, paused, nil
}

// unassignNamedAgents clears the assignee of every issue that names an agent,
// present or gone, and notes on its timeline which one it was. The issue's
// updated_at stays, so an upgrade does not reorder anyone's lists.
func unassignNamedAgents(ctx context.Context, tx *sql.Tx, agents map[string]*namedAgent, now int64) (int, error) {
	type row struct{ id, assignee string }
	var rows []row
	err := eachRow(ctx, tx, `
		SELECT id, assignee FROM issue
		WHERE assignee NOT IN ('', 'me') AND substr(assignee, 1, 4) <> 'usr_'
		ORDER BY id`, func(r *sql.Rows) error {
		var x row
		if err := r.Scan(&x.id, &x.assignee); err != nil {
			return err
		}
		rows = append(rows, x)
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, x := range rows {
		note := map[string]any{"agent_id": x.assignee}
		if a := agents[x.assignee]; a != nil {
			note["agent_name"] = a.kept.Name
		}
		payload, err := json.Marshal(note)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE issue SET assignee = '' WHERE id = ?`, x.id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO event (issue_id, type, payload, created_at) VALUES (?, ?, ?, ?)`,
			x.id, EventIssueAgentUnassigned, string(payload), now); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// eachRow runs query and calls fn for each row, closing the rows before it
// returns: the store has one connection.
func eachRow(ctx context.Context, q sqlQueryer, query string, fn func(*sql.Rows) error, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ArchivedAgents reports what the upgrade that archived the named agents did,
// for one project, or for all with an empty projectID.
func (s *Store) ArchivedAgents(ctx context.Context, projectID string) (*model.ArchivedAgents, error) {
	var (
		out model.ArchivedAgents
		at  sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), MAX(retired_at) FROM agent_profile
		WHERE retired_at IS NOT NULL AND (?1 = '' OR project_id = ?1)`, projectID).Scan(&out.Count, &at)
	if err != nil {
		return nil, wrap("archived agents", err)
	}
	out.ArchivedAt = timePtrFromNull(at)
	err = s.db.QueryRowContext(ctx, `
		SELECT COUNT(CASE WHEN kept THEN 1 END), COUNT(CASE WHEN paused_reason <> '' THEN 1 END)
		FROM (SELECT kept_settings IS NOT NULL AS kept, paused_reason, project_id FROM schedule
		      UNION ALL
		      SELECT kept_settings IS NOT NULL, paused_reason, project_id FROM task_trigger)
		WHERE ?1 = '' OR project_id = ?1`, projectID).Scan(&out.Kept, &out.Paused)
	if err != nil {
		return nil, wrap("archived agents", err)
	}
	return &out, nil
}

// SkillsByID returns the active skills among ids by name and id, the order an
// agent's attached skills had. An unknown or archived one is left out.
func (s *Store) SkillsByID(ctx context.Context, ids []string) ([]model.Skill, error) {
	ids = dedupeStrings(ids)
	out := make([]model.Skill, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := eachRow(ctx, s.db, `SELECT `+skillColumns+` FROM skill
		WHERE archived = 0 AND id IN (`+placeholders(len(ids))+`)
		ORDER BY name ASC, id ASC`, func(rows *sql.Rows) error {
		skill, err := scanSkill(rows)
		if err == nil {
			out = append(out, *skill)
		}
		return err
	}, anySlice(ids)...)
	return out, wrapNonNil("skills by id", err)
}

// MemoriesByID returns the active memories among ids in the order an agent's
// own memories had: pinned, then important, then newest first. An unknown or
// archived one is left out.
func (s *Store) MemoriesByID(ctx context.Context, ids []string) ([]model.Memory, error) {
	ids = dedupeStrings(ids)
	out := make([]model.Memory, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := eachRow(ctx, s.db, `SELECT `+memoryColumns+` FROM memory
		WHERE archived = 0 AND id IN (`+placeholders(len(ids))+`)
		ORDER BY pinned DESC, importance DESC, updated_at DESC, id ASC`, func(rows *sql.Rows) error {
		m, err := scanMemory(rows)
		if err == nil {
			out = append(out, *m)
		}
		return err
	}, anySlice(ids)...)
	return out, wrapNonNil("memories by id", err)
}

// KeptReaders names the schedules and triggers whose kept settings hold the
// skill or memory id, and says so when a task they started does: its
// follow-ups keep the settings after the schedule let them go.
func (s *Store) KeptReaders(ctx context.Context, id string) ([]string, error) {
	var out []string
	add := func(rows *sql.Rows) error {
		var what, name string
		err := rows.Scan(&what, &name)
		if err == nil {
			out = append(out, fmt.Sprintf("%s %q", what, name))
		}
		return err
	}
	err := eachRow(ctx, s.db, `
		SELECT 'schedule', name FROM schedule WHERE instr(kept_settings, ?1) > 0
		UNION ALL
		SELECT 'trigger', name FROM task_trigger WHERE instr(kept_settings, ?1) > 0`, add, `"`+id+`"`)
	if err != nil {
		return nil, wrap("kept settings", err)
	}
	var tasks bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM task WHERE instr(json_extract(context_inputs, '$.kept'), ?) > 0)`, `"`+id+`"`).Scan(&tasks)
	if err != nil {
		return nil, wrap("kept settings", err)
	}
	if tasks {
		out = append(out, "the follow-ups of tasks that keep an agent's settings")
	}
	return out, nil
}

func wrapNonNil(operation string, err error) error {
	if err == nil {
		return nil
	}
	return wrap(operation, err)
}

func anySlice(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// encodeKept stores kept settings; nil is NULL.
func encodeKept(k *model.KeptSettings) (any, error) {
	if k == nil {
		return nil, nil
	}
	raw, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// decodeKept reads kept settings. A value that does not parse is an error: a
// run without them would not be the run the schedule or trigger stands for.
func decodeKept(raw sql.NullString) (*model.KeptSettings, error) {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil, nil
	}
	var k model.KeptSettings
	if err := json.Unmarshal([]byte(raw.String), &k); err != nil {
		return nil, errors.Join(errors.New("store: kept settings do not parse"), err)
	}
	if k.SkillIDs == nil {
		k.SkillIDs = []string{}
	}
	if k.MemoryIDs == nil {
		k.MemoryIDs = []string{}
	}
	return &k, nil
}
