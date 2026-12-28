package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Deleting what an agent proposed and a person accepted
// (internal/orchestrator/thread_delete_actions.go). It deletes the rows that
// DeleteTask, DeleteIssue and DeleteProject delete, with their refusals.

// DeletionChangedError refuses to delete something that is no longer what the
// person was shown.
type DeletionChangedError struct {
	// ID is the task, the issue or the project.
	ID string
}

func (e *DeletionChangedError) Error() string {
	return fmt.Sprintf("store: %s changed before it was deleted", e.ID)
}

// Deletion is what one action deletes: tasks, issues or one project, each with
// what was read of it before.
type Deletion struct {
	Tasks   []TaskDeletion
	Issues  []IssueDeletion
	Project *ProjectDeletion
}

type TaskDeletion struct {
	ID     string
	Status model.TaskStatus
}

type IssueDeletion struct {
	ID string
	IssueLinks
}

// IssueLinks is what deleting an issue unlinks or deletes with it.
type IssueLinks struct {
	// SubIssues become top-level and Tasks lose their issue; ids, sorted.
	SubIssues, Tasks []string
	// Comments are deleted.
	Comments int
}

type ProjectDeletion struct {
	ID       string
	Contents map[string]int
}

// MakeDeletion carries out a running action of the owner's thread, which a
// person has accepted. Checking, deleting all of d and marking the action done
// are one transaction: it deletes everything or nothing, and one still running
// after a crash has deleted nothing. It returns the deleted tasks.
//
// ErrActionState when the action is not running or nobody accepted it,
// *DeletionChangedError when something is not as d says, and the refusals of
// DeleteTask, DeleteIssue and DeleteProject.
func (s *Store) MakeDeletion(ctx context.Context, owner, thread, id string, d Deletion) ([]model.Task, error) {
	run := s.withSecureDelete
	if d.Project != nil {
		run = s.erase // as DeleteProject
	}
	var tasks []model.Task
	_, made, err := s.writeThread(ctx, run, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running' AND decided_at IS NOT NULL`, toMillis(time.Now().UTC()), thread, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		if tasks, err = deleteAcceptedTasks(ctx, tx, d.Tasks); err != nil {
			return false, err
		}
		if err := deleteAcceptedIssues(ctx, tx, d.Issues); err != nil {
			return false, err
		}
		if d.Project == nil {
			return true, nil
		}
		// A project that is gone or has tasks says so, before what changed in it.
		now, err := projectContents(ctx, tx, d.Project.ID)
		if err != nil {
			return false, err
		}
		if err := deleteEmptyProject(ctx, tx, d.Project.ID); err != nil {
			return false, err
		}
		if !maps.Equal(now, d.Project.Contents) {
			return false, &DeletionChangedError{ID: d.Project.ID}
		}
		return true, nil
	})
	if err == nil && !made {
		err = ErrActionState
	}
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

func deleteAcceptedTasks(ctx context.Context, tx *sql.Tx, list []TaskDeletion) ([]model.Task, error) {
	if len(list) == 0 {
		return nil, nil
	}
	ids := make([]string, len(list))
	for i, t := range list {
		ids[i] = t.ID
	}
	tasks := make([]model.Task, 0, len(list))
	for _, t := range list {
		task, err := deletableTask(ctx, tx, t.ID, ids)
		if err != nil {
			return nil, err
		}
		if task.Status != t.Status {
			return nil, &DeletionChangedError{ID: t.ID}
		}
		tasks = append(tasks, *task)
	}
	_, err := deleteTaskRows(ctx, tx, ids)
	return tasks, err
}

func deleteAcceptedIssues(ctx context.Context, tx *sql.Tx, list []IssueDeletion) error {
	// All are compared first: deleting one unlinks the others from it.
	for _, iss := range list {
		now, err := issueLinks(ctx, tx, iss.ID)
		if err != nil {
			return err
		}
		if !slices.Equal(now.SubIssues, iss.SubIssues) || !slices.Equal(now.Tasks, iss.Tasks) || now.Comments != iss.Comments {
			return &DeletionChangedError{ID: iss.ID}
		}
	}
	for _, iss := range list {
		if err := deleteIssueRows(ctx, tx, iss.ID); err != nil {
			return err
		}
	}
	return nil
}

// TasksDeletable reports what keeps DeleteTask from deleting the tasks when
// they are deleted together: a *DeleteRefusedError, or ErrNotFound. nil when
// nothing does.
func (s *Store) TasksDeletable(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if _, err := deletableTask(ctx, s.db, id, ids); err != nil {
			return err
		}
	}
	return nil
}

// IssueLinks reads what deleting an issue unlinks and deletes with it.
func (s *Store) IssueLinks(ctx context.Context, id string) (IssueLinks, error) {
	links, err := issueLinks(ctx, s.db, id)
	if err != nil {
		return IssueLinks{}, wrapID("issue links", id, err)
	}
	return links, nil
}

func issueLinks(ctx context.Context, q deletionQueryer, id string) (IssueLinks, error) {
	var links IssueLinks
	for _, part := range []struct {
		into  *[]string
		query string
	}{
		{&links.SubIssues, `SELECT id FROM issue WHERE parent_id = ? ORDER BY id`},
		{&links.Tasks, `SELECT id FROM task WHERE issue_id = ? ORDER BY id`},
	} {
		rows, err := q.QueryContext(ctx, part.query, id)
		if err != nil {
			return links, err
		}
		for rows.Next() {
			var one string
			if err := rows.Scan(&one); err != nil {
				_ = rows.Close()
				return links, err
			}
			*part.into = append(*part.into, one)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return links, err
		}
	}
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM issue_comment WHERE issue_id = ?`, id).Scan(&links.Comments)
	return links, err
}

// projectContentCounts counts, by kind, what goes with a project and people
// would miss. The other projectTables are its settings and links, and drafts
// that nobody asked to keep (TestProjectContentsCoverTables).
var projectContentCounts = map[string]string{
	"issues":       `SELECT COUNT(*) FROM issue WHERE project_id = ?`,
	"open_issues":  `SELECT COUNT(*) FROM issue WHERE project_id = ? AND status NOT IN ('done', 'cancelled')`,
	"comments":     `SELECT COUNT(*) FROM issue_comment WHERE issue_id IN (SELECT id FROM issue WHERE project_id = ?)`,
	"views":        `SELECT COUNT(*) FROM issue_view WHERE project_id = ?`,
	"skills":       `SELECT COUNT(*) FROM skill WHERE project_id = ? AND builtin_key IS NULL`,
	"roles":        `SELECT COUNT(*) FROM agent_profile WHERE project_id = ?`,
	"memories":     `SELECT COUNT(*) FROM memory WHERE project_id = ?`,
	"templates":    `SELECT COUNT(*) FROM template WHERE project_id = ?`,
	"rubrics":      `SELECT COUNT(*) FROM rubric WHERE project_id = ?`,
	"schedules":    `SELECT COUNT(*) FROM schedule WHERE project_id = ?`,
	"triggers":     `SELECT COUNT(*) FROM task_trigger WHERE project_id = ?`,
	"checks":       `SELECT COUNT(*) FROM project_check WHERE project_id = ?`,
	"artifacts":    `SELECT COUNT(*) FROM artifact WHERE project_id = ?`,
	"secrets":      `SELECT COUNT(*) FROM secret WHERE project_id = ?`,
	"dialog_rules": `SELECT COUNT(*) FROM dialog_rule WHERE project_id = ?`,
	"members":      `SELECT COUNT(*) FROM project_member WHERE project_id = ?`,
}

// ProjectContents counts what DeleteProject deletes with a project, by kind
// (projectContentCounts). A kind there is none of is absent.
func (s *Store) ProjectContents(ctx context.Context, id string) (map[string]int, error) {
	counts, err := projectContents(ctx, s.db, id)
	if err != nil {
		return nil, wrapID("project contents", id, err)
	}
	return counts, nil
}

func projectContents(ctx context.Context, q deletionQueryer, id string) (map[string]int, error) {
	out := map[string]int{}
	for kind, query := range projectContentCounts {
		var n int
		if err := q.QueryRowContext(ctx, query, id).Scan(&n); err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
		if n > 0 {
			out[kind] = n
		}
	}
	return out, nil
}

// deletionQueryer is a transaction or the database.
type deletionQueryer interface {
	sqlQueryer
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
