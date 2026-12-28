package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A person's own groups of agents, their own and ones shared with them
// (migration 0105). An agent stands in one of a person's groups at most: rows
// from before that rule are read as the first group in their order, and the
// next change to any group drops the others. thread_agent_group and
// thread_agent_group_member are private tables: written with secure_delete
// on, a group deleted through erase. Deleting an agent or an account takes
// the memberships along by cascade.

var (
	// ErrAgentGroupsFull refuses a group over the owner's limit.
	ErrAgentGroupsFull = errors.New("too many agent groups")
	// ErrGroupAgent is ErrNotFound for an agent to put in a group.
	ErrGroupAgent = fmt.Errorf("agent to group: %w", ErrNotFound)
)

// ThreadAgentGroupPatch changes a group; nil keeps a field. AgentIDs
// replaces its agents, but for the ones in Hidden: agents shared with the
// owner that are out of their reach now and come back to the group with it.
// Position is its new place among the owner's groups, from 0; past the end is
// the last.
type ThreadAgentGroupPatch struct {
	Name     *string
	AgentIDs *[]string
	Hidden   []string
	Position *int
}

// ListThreadAgentGroups returns the owner's groups in their order.
func (s *Store) ListThreadAgentGroups(ctx context.Context, owner string) ([]model.ThreadAgentGroup, error) {
	return listAgentGroups(ctx, s.db, owner)
}

func listAgentGroups(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, owner string) ([]model.ThreadAgentGroup, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.id, g.name, g.created_at, g.updated_at,
		(SELECT json_group_array(m.agent_id ORDER BY a.created_at, a.rowid) FROM thread_agent_group_member m
			JOIN thread_agent a ON a.id = m.agent_id WHERE m.group_id = g.id)
		FROM thread_agent_group g WHERE g.owner_user_id IS ? ORDER BY g.position, g.rowid`, threadUser(owner))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ThreadAgentGroup{}
	grouped := map[string]bool{}
	for rows.Next() {
		var g model.ThreadAgentGroup
		var created, updated int64
		var agents string
		if err := rows.Scan(&g.ID, &g.Name, &created, &updated, &agents); err != nil {
			return nil, err
		}
		g.CreatedAt, g.UpdatedAt = fromMillis(created), fromMillis(updated)
		if err := json.Unmarshal([]byte(agents), &g.AgentIDs); err != nil {
			return nil, wrapID("read agent group", g.ID, err)
		}
		g.AgentIDs = slices.DeleteFunc(g.AgentIDs, func(id string) bool {
			seen := grouped[id]
			grouped[id] = true
			return seen
		})
		out = append(out, g)
	}
	return out, rows.Err()
}

// oneGroupPerAgent drops every membership but the one in the first of the
// owner's groups that has the agent. It runs before a change, which could
// otherwise turn another group into the first one.
func oneGroupPerAgent(ctx context.Context, tx *sql.Tx, owner string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_group_member WHERE (group_id, agent_id) IN (
		SELECT m.group_id, m.agent_id FROM thread_agent_group_member m JOIN thread_agent_group g ON g.id = m.group_id
		WHERE g.owner_user_id IS ?1 AND EXISTS (
			SELECT 1 FROM thread_agent_group_member e JOIN thread_agent_group f ON f.id = e.group_id
			WHERE e.agent_id = m.agent_id AND f.owner_user_id IS ?1 AND (f.position, f.rowid) < (g.position, g.rowid)))`,
		threadUser(owner))
	return err
}

func findAgentGroup(groups []model.ThreadAgentGroup, id string) int {
	return slices.IndexFunc(groups, func(g model.ThreadAgentGroup) bool { return g.ID == id })
}

// checkGroupName refuses a name (ErrDuplicate) that another group than id
// has, whatever its case: a screen reader tells groups apart by name.
func checkGroupName(groups []model.ThreadAgentGroup, id, name string) error {
	for _, g := range groups {
		if g.ID != id && strings.EqualFold(g.Name, name) {
			return ErrDuplicate
		}
	}
	return nil
}

// CreateThreadAgentGroup adds a group after the owner's others, unless they
// have limit already.
func (s *Store) CreateThreadAgentGroup(ctx context.Context, owner, name string, agents []string, limit int) (*model.ThreadAgentGroup, error) {
	id, err := newID("tgr")
	if err != nil {
		return nil, err
	}
	var out *model.ThreadAgentGroup
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if err := oneGroupPerAgent(ctx, tx, owner); err != nil {
			return err
		}
		groups, err := listAgentGroups(ctx, tx, owner)
		if err != nil {
			return err
		}
		if len(groups) >= limit {
			return ErrAgentGroupsFull
		}
		if err := checkGroupName(groups, id, name); err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread_agent_group(id, owner_user_id, name, position, created_at, updated_at)
			SELECT ?, ?, ?, coalesce(max(position), -1) + 1, ?, ? FROM thread_agent_group WHERE owner_user_id IS ?`,
			id, threadUser(owner), name, now, now, threadUser(owner)); err != nil {
			return err
		}
		if err := setGroupAgents(ctx, tx, owner, id, agents, nil); err != nil {
			return err
		}
		out, err = readAgentGroup(ctx, tx, owner, id)
		return err
	})
	return out, err
}

func readAgentGroup(ctx context.Context, tx *sql.Tx, owner, id string) (*model.ThreadAgentGroup, error) {
	groups, err := listAgentGroups(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	i := findAgentGroup(groups, id)
	if i < 0 {
		return nil, ErrNotFound
	}
	return &groups[i], nil
}

// setGroupAgents makes agents, and those of hidden it has, the group's only
// ones, and takes agents out of the owner's other groups. Each must be the owner's own or a shared one; the caller has checked
// that the owner may use the latter.
func setGroupAgents(ctx context.Context, tx *sql.Tx, owner, id string, agents, hidden []string) error {
	args := []any{id}
	for _, a := range slices.Concat(agents, hidden) {
		args = append(args, a)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_group_member
		WHERE group_id = ? AND agent_id NOT IN (`+placeholders(len(args)-1)+`)`, args...); err != nil {
		return err
	}
	for _, a := range agents {
		var found bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM thread_agent WHERE id = ? AND (owner_user_id IS ? OR shared))`,
			a, threadUser(owner)).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrGroupAgent
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_group_member WHERE agent_id = ? AND group_id IN
			(SELECT id FROM thread_agent_group WHERE owner_user_id IS ? AND id <> ?)`, a, threadUser(owner), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread_agent_group_member(group_id, agent_id) VALUES (?, ?)
			ON CONFLICT DO NOTHING`, id, a); err != nil {
			return err
		}
	}
	return nil
}

// UpdateThreadAgentGroup renames one of the owner's groups, replaces its
// agents or moves it.
func (s *Store) UpdateThreadAgentGroup(ctx context.Context, owner, id string, p ThreadAgentGroupPatch) (*model.ThreadAgentGroup, error) {
	var out *model.ThreadAgentGroup
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if err := oneGroupPerAgent(ctx, tx, owner); err != nil {
			return err
		}
		groups, err := listAgentGroups(ctx, tx, owner)
		if err != nil {
			return err
		}
		at := findAgentGroup(groups, id)
		if at < 0 {
			return ErrNotFound
		}
		if p.Name != nil {
			if err := checkGroupName(groups, id, *p.Name); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread_agent_group SET name = coalesce(?, name), updated_at = ? WHERE id = ?`,
			p.Name, time.Now().UnixMilli(), id); err != nil {
			return err
		}
		if p.AgentIDs != nil {
			if err := setGroupAgents(ctx, tx, owner, id, *p.AgentIDs, p.Hidden); err != nil {
				return err
			}
		}
		if p.Position != nil {
			moved := groups[at]
			groups = slices.Delete(groups, at, at+1)
			groups = slices.Insert(groups, min(max(*p.Position, 0), len(groups)), moved)
			for i, g := range groups {
				if _, err := tx.ExecContext(ctx, `UPDATE thread_agent_group SET position = ? WHERE id = ? AND position <> ?`, i, g.ID, i); err != nil {
					return err
				}
			}
		}
		out, err = readAgentGroup(ctx, tx, owner, id)
		return err
	})
	return out, err
}

// DeleteThreadAgentGroup erases a group. Its agents stay.
func (s *Store) DeleteThreadAgentGroup(ctx context.Context, owner, id string) error {
	return s.erase(ctx, func(tx *sql.Tx) error {
		if err := oneGroupPerAgent(ctx, tx, owner); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_group WHERE id = ? AND owner_user_id IS ?`, id, threadUser(owner))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}
