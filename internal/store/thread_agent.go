package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Agents of Agent mode (migrations 0101, 0102, 0109, 0117 and 0124). thread_agent and its
// links (thread_agent_project) are private tables: written with secure_delete
// on, an agent deleted through erase. thread_agent.project_id is retired: 0102
// moved it into the links. So is tasks_before_asking, here and in
// thread_agent_choice: 0117 moved it into agent_limit (agent_limit.go).
//
// Only the owner changes an agent, and every write here asks for them. Who
// else may use a shared one depends on accounts and projects as they are now:
// the orchestrator decides that (agentAccess), never a query here.

var (
	// ErrThreadAgentsFull refuses an agent over the owner's limit.
	ErrThreadAgentsFull = errors.New("too many agents")
	// ErrShareNeedsLink refuses to share an agent without a linked project.
	ErrShareNeedsLink = errors.New("only an agent with a linked project can be shared")
	// ErrInstructionsMoved refuses a choice made for older instructions.
	ErrInstructionsMoved = errors.New("the agent's instructions have changed since")
)

// ErrAgentLinksFull refuses a link over an agent's limit.
var ErrAgentLinksFull = errors.New("too many linked projects")

// ThreadAgentPatch changes an agent; nil keeps a field. ProjectIDs replaces
// all its links, and taking the last one away ends the sharing.
type ThreadAgentPatch struct {
	Name, Instructions *string
	ProjectIDs         *[]string
	Autonomy           *model.Autonomy
	// Limits replaces all of the owner's own.
	Limits       *model.AgentLimits
	CloseTasks   *bool
	CloseIssues  *bool
	PushBranches *bool
	PullBranches *bool
	Shared       *bool
	// Choice replaces what its threads start from; the zero value clears it.
	Choice *model.ChatChoice
}

// selectThreadAgent reads an agent, its links and what the person ?1 has with
// it in one statement, so a change is never seen half. Of threads it counts
// only that person's: nobody learns about those of others.
const selectThreadAgent = `SELECT a.id, a.owner_user_id, a.name, a.instructions, a.instructions_version, a.autonomy, a.close_tasks, a.close_issues, a.push_branches, a.pull_branches, a.shared,
	` + choiceCols + `, a.created_at, a.updated_at,
	(SELECT json_group_array(l.project_id ORDER BY l.rowid) FROM thread_agent_project l WHERE l.agent_id = a.id),
	EXISTS (SELECT 1 FROM thread_agent_notice n WHERE n.agent_id = a.id),
	(SELECT count(*) FROM agent_thread t WHERE t.agent_id = a.id AND t.owner_user_id IS ?1),
	c.autonomy, c.instructions_version, ` + agentLimitCols + `
	FROM thread_agent a LEFT JOIN thread_agent_choice c ON c.agent_id = a.id AND c.user_id IS ?1
	LEFT JOIN agent_limit m ON m.agent_id = a.id AND m.owner_user_id IS ?1 `

func scanThreadAgent(row rowScanner) (model.ThreadAgent, error) {
	var a model.ThreadAgent
	var created, updated int64
	var links string
	var owner, level sql.NullString
	var seen sql.NullInt64
	err := row.Scan(slices.Concat([]any{&a.ID, &owner, &a.Name, &a.Instructions, &a.InstructionsVersion, &a.Autonomy, &a.CloseTasks, &a.CloseIssues, &a.PushBranches, &a.PullBranches, &a.Shared},
		choiceFields(&a.Chat), []any{&created, &updated, &links, &a.LinksNotice, &a.Threads, &level, &seen}, agentLimitFields(&a.Limits, &a.Paused))...)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.OwnerID = model.ActorOperator
	if owner.Valid {
		a.OwnerID = owner.String
	}
	if seen.Valid {
		a.Choice = &model.AgentChoice{Autonomy: model.Autonomy(level.String), InstructionsVersion: seen.Int64}
	}
	a.CreatedAt, a.UpdatedAt = fromMillis(created), fromMillis(updated)
	if err := json.Unmarshal([]byte(links), &a.ProjectIDs); err != nil {
		return a, wrapID("read agent links", a.ID, err)
	}
	return a, nil
}

// ListThreadAgents returns the person's own agents, oldest first, and then
// every agent somebody else shares. Which of those the person may use is not
// decided here.
func (s *Store) ListThreadAgents(ctx context.Context, person string) ([]model.ThreadAgent, error) {
	rows, err := s.db.QueryContext(ctx, selectThreadAgent+`WHERE a.owner_user_id IS ?1 OR a.shared
		ORDER BY a.owner_user_id IS NOT ?1, a.created_at, a.rowid`, threadUser(person))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ThreadAgent{}
	for rows.Next() {
		a, err := scanThreadAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readThreadAgent(ctx context.Context, q rowQuerier, person, id string) (*model.ThreadAgent, error) {
	a, err := scanThreadAgent(q.QueryRowContext(ctx, selectThreadAgent+`WHERE a.id = ?2`, threadUser(person), id))
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func ownedThreadAgent(ctx context.Context, q rowQuerier, owner, id string) (*model.ThreadAgent, error) {
	a, err := readThreadAgent(ctx, q, owner, id)
	if err == nil && a.OwnerID != owner {
		return nil, ErrNotFound
	}
	return a, err
}

// GetThreadAgent reads one of the owner's agents.
func (s *Store) GetThreadAgent(ctx context.Context, owner, id string) (*model.ThreadAgent, error) {
	return ownedThreadAgent(ctx, s.db, owner, id)
}

// AnyThreadAgent reads an agent whoever owns it, with what person has with it.
// It says nothing about whether they may use it: only the orchestrator's
// agentAccess calls it, and decides.
func (s *Store) AnyThreadAgent(ctx context.Context, person, id string) (*model.ThreadAgent, error) {
	return readThreadAgent(ctx, s.db, person, id)
}

// CreateThreadAgent adds an agent unless the owner has limit already.
func (s *Store) CreateThreadAgent(ctx context.Context, owner string, a model.ThreadAgent, limit int) (*model.ThreadAgent, error) {
	id, err := newID("tag")
	if err != nil {
		return nil, err
	}
	a.ID = id
	var out *model.ThreadAgent
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		out, err = insertThreadAgent(ctx, tx, owner, a, limit)
		return err
	})
	return out, err
}

// insertThreadAgent adds a, under the id it has, inside a transaction with
// secure_delete on.
func insertThreadAgent(ctx context.Context, tx *sql.Tx, owner string, a model.ThreadAgent, limit int) (*model.ThreadAgent, error) {
	if a.Autonomy == "" {
		a.Autonomy = model.AutonomyManage
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM thread_agent WHERE owner_user_id IS ?`, threadUser(owner)).Scan(&n); err != nil {
		return nil, err
	}
	if n >= limit {
		return nil, ErrThreadAgentsFull
	}
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO thread_agent(id, owner_user_id, name, instructions, autonomy, close_tasks, close_issues, push_branches, pull_branches, `+choiceCols+`, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, threadUser(owner), a.Name, a.Instructions, a.Autonomy, a.CloseTasks, a.CloseIssues, a.PushBranches, a.PullBranches,
		a.Chat.Kind, a.Chat.Account, a.Chat.Model, a.Chat.Effort, now, now); err != nil {
		return nil, err
	}
	if a.Limits != (model.AgentLimits{}) {
		if err := setAgentLimits(ctx, tx, owner, a.ID, a.Limits); err != nil {
			return nil, err
		}
	}
	if err := setAgentLinks(ctx, tx, a.ID, a.ProjectIDs); err != nil {
		return nil, err
	}
	if err := setAgentShared(ctx, tx, a.ID, &a.Shared); err != nil {
		return nil, err
	}
	return ownedThreadAgent(ctx, tx, owner, a.ID)
}

// setAgentLinks makes projects the agent's only links and keeps the order of
// those it had. Linking one answers the notice.
func setAgentLinks(ctx context.Context, tx *sql.Tx, id string, projects []string) error {
	args := []any{id}
	for _, p := range projects {
		args = append(args, p)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_project
		WHERE agent_id = ? AND project_id NOT IN (`+placeholders(len(projects))+`)`, args...); err != nil {
		return err
	}
	for _, p := range projects {
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread_agent_project(agent_id, project_id) VALUES (?, ?)
			ON CONFLICT DO NOTHING`, id, p); err != nil {
			return err
		}
	}
	if len(projects) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_notice WHERE agent_id = ?`, id)
	return err
}

// setAgentShared turns the sharing on or off, nil keeps it. Without a link it
// goes off by itself and cannot go on.
func setAgentShared(ctx context.Context, tx *sql.Tx, id string, shared *bool) error {
	var linked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM thread_agent_project WHERE agent_id = ?)`, id).Scan(&linked); err != nil {
		return err
	}
	if !linked {
		if shared != nil && *shared {
			return ErrShareNeedsLink
		}
		shared = new(bool)
	}
	_, err := tx.ExecContext(ctx, `UPDATE thread_agent SET shared = ?2 WHERE id = ?1 AND shared <> coalesce(?2, shared)`, id, shared)
	return err
}

// UpdateThreadAgent changes one of the owner's agents.
func (s *Store) UpdateThreadAgent(ctx context.Context, owner, id string, p ThreadAgentPatch) (*model.ThreadAgent, error) {
	var out *model.ThreadAgent
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if _, err := ownedThreadAgent(ctx, tx, owner, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread_agent SET name = coalesce(?1, name), instructions = coalesce(?2, instructions),
			instructions_version = instructions_version + (coalesce(?2, instructions) <> instructions),
			autonomy = coalesce(?3, autonomy), close_tasks = coalesce(?4, close_tasks), close_issues = coalesce(?5, close_issues), push_branches = coalesce(?6, push_branches), pull_branches = coalesce(?7, pull_branches), updated_at = ?8
			WHERE id = ?9`, p.Name, p.Instructions, p.Autonomy, p.CloseTasks, p.CloseIssues, p.PushBranches, p.PullBranches, time.Now().UnixMilli(), id); err != nil {
			return err
		}
		if p.Limits != nil {
			if err := setAgentLimits(ctx, tx, owner, id, *p.Limits); err != nil {
				return err
			}
		}
		if c := p.Choice; c != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE thread_agent SET chat_kind = ?, chat_account = ?, chat_model = ?, chat_effort = ?
				WHERE id = ?`, c.Kind, c.Account, c.Model, c.Effort, id); err != nil {
				return err
			}
		}
		if p.ProjectIDs != nil {
			if err := setAgentLinks(ctx, tx, id, *p.ProjectIDs); err != nil {
				return err
			}
		}
		if err := setAgentShared(ctx, tx, id, p.Shared); err != nil {
			return err
		}
		var err error
		out, err = ownedThreadAgent(ctx, tx, owner, id)
		return err
	})
	return out, err
}

// DismissThreadAgentNotice forgets the notice about the owner's agents that
// lost their reach over every project. It reports whether there was one.
func (s *Store) DismissThreadAgentNotice(ctx context.Context, owner string) (bool, error) {
	var n int64
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_notice
			WHERE agent_id IN (SELECT id FROM thread_agent WHERE owner_user_id IS ?)`, threadUser(owner))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

// DeleteThreadAgent erases an agent with the owner's threads with it and all
// they hold, and returns those threads' IDs. The threads others have with it
// stay, parted from it. others reports whether anybody else could have it or
// has such a thread: for announcing the change, never for the owner.
func (s *Store) DeleteThreadAgent(ctx context.Context, owner, id string) (threads []string, others bool, err error) {
	err = s.erase(ctx, func(tx *sql.Tx) error {
		threads = nil
		a, err := ownedThreadAgent(ctx, tx, owner, id)
		if err != nil {
			return err
		}
		kept, err := keepThreadsOfOthers(ctx, tx, `id = ?`, id)
		if err != nil {
			return err
		}
		others = a.Shared || kept
		if _, err := removeNotes(ctx, tx, `agent_id = ?`, id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `DELETE FROM agent_thread WHERE agent_id = ? RETURNING id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var thread string
			if err := rows.Scan(&thread); err != nil {
				return err
			}
			threads = append(threads, thread)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM thread_agent WHERE id = ?`, id)
		return err
	})
	return threads, others, err
}

// keepThreadsOfOthers parts the threads that other people than their owner
// have with the agents matching where from them, and reports whether there
// were any. It has to run before those agents are deleted, on their own or
// with their owner's account: the deletion cascades to every thread that still
// names them. Such a thread keeps the agent's ID and the name it was last used
// under, nothing else of it, so it never reads as one of the built-in Agent.
func keepThreadsOfOthers(ctx context.Context, tx *sql.Tx, where string, arg any) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE agent_thread SET former_agent_id = agent_id, agent_id = NULL
		WHERE agent_id IN (SELECT id FROM thread_agent WHERE `+where+`)
		AND owner_user_id IS NOT (SELECT a.owner_user_id FROM thread_agent a WHERE a.id = agent_thread.agent_id)`, arg)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetThreadAgentChoice stores how far a shared agent goes for a person who
// does not own it. seen is the version of the instructions they have read:
// ErrInstructionsMoved unless it is the current one. Without a level they keep
// what they chose, but a choice of Autopilot for older instructions is Manage
// from now on. limits replaces their own, nil keeps them.
func (s *Store) SetThreadAgentChoice(ctx context.Context, person, id string, level *model.Autonomy, limits *model.AgentLimits, seen int64) (*model.ThreadAgent, error) {
	var out *model.ThreadAgent
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		a, err := readThreadAgent(ctx, tx, person, id)
		if err != nil {
			return err
		}
		if a.OwnerID == person || !a.Shared {
			return ErrNotFound
		}
		if seen != a.InstructionsVersion {
			return ErrInstructionsMoved
		}
		next := model.AgentChoice{InstructionsVersion: seen}
		if c := a.Choice; c != nil {
			next.Autonomy = c.Autonomy
			if c.Autonomy == model.AutonomyAutopilot && c.InstructionsVersion < seen {
				next.Autonomy = model.AutonomyManage
			}
		}
		if level != nil {
			next.Autonomy = *level
		}
		if err := saveAgentChoice(ctx, tx, person, id, next); err != nil {
			return err
		}
		if limits != nil {
			if err := setAgentLimits(ctx, tx, person, id, *limits); err != nil {
				return err
			}
		}
		out, err = readThreadAgent(ctx, tx, person, id)
		return err
	})
	return out, err
}

func saveAgentChoice(ctx context.Context, tx *sql.Tx, person, id string, c model.AgentChoice) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_agent_choice WHERE agent_id = ? AND user_id IS ?`, id, threadUser(person)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO thread_agent_choice(agent_id, user_id, autonomy, instructions_version, updated_at)
		VALUES (?, ?, nullif(?, ''), ?, ?)`, id, threadUser(person), c.Autonomy, c.InstructionsVersion, time.Now().UnixMilli())
	return err
}

// NameThreadAgent keeps the name a thread's person uses someone else's agent
// under: all that is left to say which it was once it is out of their reach.
func (s *Store) NameThreadAgent(ctx context.Context, person, thread, name string) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE agent_thread SET agent_name = ?1
			WHERE owner_user_id IS ?2 AND id = ?3 AND agent_id IS NOT NULL AND agent_name <> ?1`, name, threadUser(person), thread)
		return err
	})
}

// CreateThreadFor opens a thread with one of the owner's agents or a shared
// one ("" is the built-in one) and, unless nil, its first Work sources. The
// caller has checked that the owner may use the shared one.
func (s *Store) CreateThreadFor(ctx context.Context, owner, title, agentID string, sources *model.ThreadSources) (*model.AgentThread, error) {
	id, err := newID("thr")
	if err != nil {
		return nil, err
	}
	var t model.AgentThread
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		name := ""
		if agentID != "" {
			a, err := readThreadAgent(ctx, tx, owner, agentID)
			if err != nil {
				return err
			}
			if a.OwnerID != owner {
				if !a.Shared {
					return ErrNotFound
				}
				name = a.Name
				if a.Choice == nil {
					// They could read the instructions before this first chat.
					if err := saveAgentChoice(ctx, tx, owner, agentID, model.AgentChoice{InstructionsVersion: a.InstructionsVersion}); err != nil {
						return err
					}
				}
			}
		}
		now := time.Now().UnixMilli()
		var err error
		t, err = scanThread(tx.QueryRowContext(ctx, `INSERT INTO agent_thread(id, owner_user_id, title, agent_id, agent_name, created_at, updated_at, active_at)
			VALUES (?, ?, ?, nullif(?, ''), ?, ?, ?, ?) RETURNING `+threadCols, id, threadUser(owner), title, agentID, name, now, now, now))
		if err != nil {
			return err
		}
		if sources != nil {
			b, err := json.Marshal(sources)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_thread_source(thread_id, sources_json, updated_at)
				VALUES (?, ?, ?)`, id, string(b), now); err != nil {
				return err
			}
		}
		return threadEvent(ctx, tx, t, "created")
	})
	if err != nil {
		return nil, err
	}
	return &t, nil
}
