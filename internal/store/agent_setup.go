package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const agentSetupColumns = `id, project_id, task_id, status, focus, summary,
	proposals, revision, created_profile_ids, fingerprints, created_at, updated_at`

// CreateAgentSetup inserts a setup session in the scanning state.
func (s *Store) CreateAgentSetup(ctx context.Context, a model.AgentSetup) (*model.AgentSetup, error) {
	if a.ID == "" {
		id, err := newID("set")
		if err != nil {
			return nil, wrap("create agent setup", err)
		}
		a.ID = id
	}
	a.ProjectID = strings.TrimSpace(a.ProjectID)
	a.TaskID = strings.TrimSpace(a.TaskID)
	if a.ProjectID == "" || a.TaskID == "" {
		return nil, errors.New("store: create agent setup: project_id and task_id are required")
	}
	if a.Status == "" {
		a.Status = model.AgentSetupScanning
	}
	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.CreatedAt
	}
	proposals, created, fingerprints, err := encodeAgentSetup(a)
	if err != nil {
		return nil, wrapID("create agent setup", a.ID, err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_setup (id, project_id, task_id, status, focus, summary,
		                         proposals, revision, created_profile_ids,
		                         fingerprints, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.ProjectID, a.TaskID, a.Status, strings.TrimSpace(a.Focus),
		strings.TrimSpace(a.Summary), proposals, a.Revision, created, fingerprints,
		toMillis(a.CreatedAt), toMillis(a.UpdatedAt)); err != nil {
		return nil, wrapID("create agent setup", a.ID, err)
	}
	return s.GetAgentSetup(ctx, a.ID)
}

// GetAgentSetup returns one setup session.
func (s *Store) GetAgentSetup(ctx context.Context, id string) (*model.AgentSetup, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentSetupColumns+` FROM agent_setup WHERE id = ?`, id)
	a, err := scanAgentSetup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get agent setup", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get agent setup", id, err)
	}
	return a, nil
}

// AgentSetupByTask returns the session a task runs for, or ErrNotFound when the
// task is not a setup run.
func (s *Store) AgentSetupByTask(ctx context.Context, taskID string) (*model.AgentSetup, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentSetupColumns+` FROM agent_setup WHERE task_id = ?`, taskID)
	a, err := scanAgentSetup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("agent setup by task", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("agent setup by task", taskID, err)
	}
	return a, nil
}

// LatestAgentSetup returns a project's newest session, or ErrNotFound.
// Newest is the row inserted last (rowid), not the newest created_at: the
// wall clock can step backwards between two inserts (WSL2 time sync steps it
// back about 0.1 s every 30 s).
func (s *Store) LatestAgentSetup(ctx context.Context, projectID string) (*model.AgentSetup, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentSetupColumns+` FROM agent_setup
		 WHERE project_id = ?
		 ORDER BY rowid DESC
		 LIMIT 1`, projectID)
	a, err := scanAgentSetup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("latest agent setup", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("latest agent setup", projectID, err)
	}
	return a, nil
}

// UpdateAgentSetup writes the mutable fields: status, summary, proposals,
// revision, created profile ids and captured fingerprints.
func (s *Store) UpdateAgentSetup(ctx context.Context, a model.AgentSetup) (*model.AgentSetup, error) {
	a.UpdatedAt = time.Now().UTC()
	proposals, created, fingerprints, err := encodeAgentSetup(a)
	if err != nil {
		return nil, wrapID("update agent setup", a.ID, err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE agent_setup
		SET status = ?, summary = ?, proposals = ?, revision = ?,
		    created_profile_ids = ?, fingerprints = ?, updated_at = ?
		WHERE id = ?`,
		a.Status, strings.TrimSpace(a.Summary), proposals, a.Revision, created,
		fingerprints, toMillis(a.UpdatedAt), a.ID)
	if err != nil {
		return nil, wrapID("update agent setup", a.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update agent setup", a.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update agent setup", a.ID, ErrNotFound)
	}
	return s.GetAgentSetup(ctx, a.ID)
}

func encodeAgentSetup(a model.AgentSetup) (string, string, string, error) {
	proposals := a.Proposals
	if proposals == nil {
		proposals = []model.AgentProposal{}
	}
	// Resolved view fields are recomputed on read; only the agent's own
	// proposal is stored.
	stored := make([]model.AgentProposal, len(proposals))
	for i, p := range proposals {
		p.SkillIDs = nil
		p.MissingSkills = nil
		p.Exists = false
		stored[i] = p
	}
	rawProposals, err := json.Marshal(stored)
	if err != nil {
		return "", "", "", err
	}
	rawCreated, err := json.Marshal(nonNilStrings(a.CreatedProfileIDs))
	if err != nil {
		return "", "", "", err
	}
	rawFingerprints, err := json.Marshal(nonNilStrings(a.Fingerprints))
	if err != nil {
		return "", "", "", err
	}
	return string(rawProposals), string(rawCreated), string(rawFingerprints), nil
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func scanAgentSetup(row interface{ Scan(...any) error }) (*model.AgentSetup, error) {
	var (
		a                    model.AgentSetup
		proposals, created   string
		fingerprints         string
		createdAt, updatedAt int64
	)
	if err := row.Scan(&a.ID, &a.ProjectID, &a.TaskID, &a.Status, &a.Focus,
		&a.Summary, &proposals, &a.Revision, &created, &fingerprints,
		&createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(proposals), &a.Proposals); err != nil || a.Proposals == nil {
		a.Proposals = []model.AgentProposal{}
	}
	for i := range a.Proposals {
		if a.Proposals[i].Skills == nil {
			a.Proposals[i].Skills = []string{}
		}
		a.Proposals[i].SkillIDs = []string{}
	}
	if err := json.Unmarshal([]byte(created), &a.CreatedProfileIDs); err != nil || a.CreatedProfileIDs == nil {
		a.CreatedProfileIDs = []string{}
	}
	if err := json.Unmarshal([]byte(fingerprints), &a.Fingerprints); err != nil || a.Fingerprints == nil {
		a.Fingerprints = []string{}
	}
	a.CreatedAt = fromMillis(createdAt)
	a.UpdatedAt = fromMillis(updatedAt)
	return &a, nil
}
