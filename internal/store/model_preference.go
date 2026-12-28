package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A person's model preferences (migration 0106), one row per scope. The table
// is private: it names a person's agents and dies with them, so it is written
// with secure_delete on and never deleted from but by erase (privateTables).

// ErrModelPreferencesChanged refuses a change based on an older revision.
var ErrModelPreferencesChanged = errors.New("model preferences changed")

const modelPreferenceCols = `coalesce(project_id, ''), coalesce(agent_id, ''), plans_json, families_json,
	blocked_plans_json, blocked_families_json, blocked_models_json, revision, updated_at`

// ListModelPreferences returns what owner set in every scope: everywhere,
// then projects, then agents.
func (s *Store) ListModelPreferences(ctx context.Context, owner string) ([]model.ModelPreferences, error) {
	return s.modelPreferences(ctx, `owner_user_id IS ?`, threadUser(owner))
}

// ModelPreferencesFor returns what owner set for work in one project with one
// agent, from the widest scope to the narrowest. Either may be empty.
func (s *Store) ModelPreferencesFor(ctx context.Context, owner, project, agent string) ([]model.ModelPreferences, error) {
	return s.modelPreferences(ctx, `owner_user_id IS ? AND (project_id IS NULL OR project_id = ?) AND (agent_id IS NULL OR agent_id = ?)`,
		threadUser(owner), project, agent)
}

func (s *Store) modelPreferences(ctx context.Context, where string, args ...any) ([]model.ModelPreferences, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+modelPreferenceCols+` FROM model_preference WHERE `+where+`
		ORDER BY agent_id IS NOT NULL, project_id IS NOT NULL, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ModelPreferences{}
	for rows.Next() {
		p, err := scanModelPreferences(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func scanModelPreferences(row rowScanner) (model.ModelPreferences, error) {
	p := model.ModelPreferences{PreferenceScope: model.PreferenceScope{Scope: model.PreferenceEverywhere}}
	var project, agent, blockedPlans, blockedFamilies, blockedModels string
	var plans, families sql.NullString
	var updated int64
	err := row.Scan(&project, &agent, &plans, &families, &blockedPlans, &blockedFamilies, &blockedModels, &p.Revision, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	switch {
	case project != "":
		p.PreferenceScope = model.PreferenceScope{Scope: model.PreferenceProject, ID: project}
	case agent != "":
		p.PreferenceScope = model.PreferenceScope{Scope: model.PreferenceAgent, ID: agent}
	}
	at := fromMillis(updated)
	p.UpdatedAt = &at
	for _, f := range []struct {
		raw string
		to  any
	}{
		{plans.String, &p.Plans},
		{families.String, &p.Families},
		{blockedPlans, &p.BlockedPlans},
		{blockedFamilies, &p.BlockedFamilies},
		{blockedModels, &p.BlockedModels},
	} {
		if f.raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(f.raw), f.to); err != nil {
			return p, wrapID("read model preferences", p.Scope+" "+p.ID, err)
		}
	}
	return p, nil
}

// SetModelPreferences replaces what owner set in p's scope. p.Revision is the
// one the change is based on, 0 for a scope with nothing saved; any other than
// the stored one is ErrModelPreferencesChanged. An agent that is neither
// owner's nor shared is ErrNotFound; the caller has checked that the owner may
// use a shared one.
func (s *Store) SetModelPreferences(ctx context.Context, owner string, p model.ModelPreferences) (model.ModelPreferences, error) {
	list := func(v any, unset bool) (any, error) {
		if unset {
			return nil, nil
		}
		b, err := json.Marshal(v)
		return string(b), err
	}
	plans, err := list(p.Plans, p.Plans == nil)
	if err != nil {
		return p, err
	}
	families, err := list(p.Families, p.Families == nil)
	if err != nil {
		return p, err
	}
	var blocked [3]any
	for i, v := range []any{
		append([]model.UsagePlan{}, p.BlockedPlans...),
		append([]string{}, p.BlockedFamilies...),
		append([]string{}, p.BlockedModels...),
	} {
		if blocked[i], err = list(v, false); err != nil {
			return p, err
		}
	}
	project, agent := "", ""
	switch p.Scope {
	case model.PreferenceProject:
		project = p.ID
	case model.PreferenceAgent:
		agent = p.ID
	}
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if agent != "" {
			a, err := readThreadAgent(ctx, tx, owner, agent)
			if err != nil {
				return err
			}
			if a.OwnerID != owner && !a.Shared {
				return ErrNotFound
			}
		}
		const scope = `coalesce(owner_user_id, '') = coalesce(?, '') AND coalesce(project_id, '') = ? AND coalesce(agent_id, '') = ?`
		var revision int64
		err := tx.QueryRowContext(ctx, `SELECT revision FROM model_preference WHERE `+scope,
			threadUser(owner), project, agent).Scan(&revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if revision != p.Revision {
			return ErrModelPreferencesChanged
		}
		now := time.Now().UnixMilli()
		if revision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO model_preference(owner_user_id, project_id, agent_id, plans_json, families_json,
				blocked_plans_json, blocked_families_json, blocked_models_json, revision, updated_at)
				VALUES (?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?, 1, ?)`,
				threadUser(owner), project, agent, plans, families, blocked[0], blocked[1], blocked[2], now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE model_preference SET plans_json = ?, families_json = ?, blocked_plans_json = ?,
				blocked_families_json = ?, blocked_models_json = ?, revision = revision + 1, updated_at = ? WHERE `+scope,
				plans, families, blocked[0], blocked[1], blocked[2], now, threadUser(owner), project, agent)
		}
		if err != nil {
			return err
		}
		p, err = scanModelPreferences(tx.QueryRowContext(ctx, `SELECT `+modelPreferenceCols+` FROM model_preference WHERE `+scope,
			threadUser(owner), project, agent))
		return err
	})
	return p, err
}
