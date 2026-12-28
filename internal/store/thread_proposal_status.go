package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ThreadProposalLink is one proposal a thread filed: its submission key and
// the project and issue it went to. The issue may have been deleted since;
// the row stays (agent_proposal has no foreign key on the issue).
type ThreadProposalLink struct {
	Key, ProjectID, IssueID string
	// TextHash is ThreadProposal.TextHash; empty for a proposal filed before
	// it was recorded (migration 98).
	TextHash string
	FiledAt  time.Time
	// ReportDeleted: the key starts with a report's ID and the thread no
	// longer holds that report.
	ReportDeleted bool
}

// reportIDLen is the length of a report's ID: rpt_ and 24 hex digits (newID).
const reportIDLen = len("rpt_") + 24

// reportKeyGlob matches the submission key of a report's recommended action:
// the report's ID, a dash and anything.
var reportKeyGlob = "rpt_" + strings.Repeat("[0-9a-f]", 24) + "-*"

// ListThreadProposals lists what the owner filed from one of their threads:
// the newest limit of them, oldest first, and whether older ones were left
// out. A thread the owner does not own is ErrNotFound.
func (s *Store) ListThreadProposals(ctx context.Context, owner, threadID string, limit int) ([]ThreadProposalLink, bool, error) {
	if _, err := s.GetThreadSummary(ctx, owner, threadID); err != nil {
		return nil, false, err
	}
	if limit < 1 {
		limit = 1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT proposal_key, project_id, issue_id, text_hash, created_at,
		       proposal_key GLOB ? AND NOT EXISTS (SELECT 1 FROM agent_report r
		            WHERE r.id = substr(proposal_key, 1, ?) AND r.thread_id = agent_proposal.thread_id)
		FROM agent_proposal WHERE thread_id = ?
		ORDER BY created_at DESC, proposal_key DESC LIMIT ?`, reportKeyGlob, reportIDLen, threadID, limit+1)
	if err != nil {
		return nil, false, wrapID("list proposals", threadID, err)
	}
	defer rows.Close()
	out := []ThreadProposalLink{}
	for rows.Next() {
		var l ThreadProposalLink
		var filed int64
		if err := rows.Scan(&l.Key, &l.ProjectID, &l.IssueID, &l.TextHash, &filed, &l.ReportDeleted); err != nil {
			return nil, false, wrapID("list proposals", threadID, err)
		}
		l.FiledAt = time.UnixMilli(filed).UTC()
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, false, wrapID("list proposals", threadID, err)
	}
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	slices.Reverse(out)
	return out, truncated, nil
}

// ProposalProject is the light shape of a project a proposal went to.
type ProposalProject struct {
	ID, Name string
	Archived bool
}

// ProposalIssue is an issue as a thread's filed list shows it. Dismissed: it
// is cancelled and its last triage decision (issue.accepted or
// issue.dismissed on its timeline) was a dismissal; an issue nobody triaged,
// or whose timeline retention removed, is not.
type ProposalIssue struct {
	model.IssueRef
	ProjectID string
	Dismissed bool
	// Description is read only for an issue whose proposal has no TextHash.
	Description string
}

// ProposalTargets reads the projects and the issues proposals went to, one
// query each, without counts or blockers. Only issues inside projectIDs are
// read: an issue elsewhere is left out as if it did not exist.
func (s *Store) ProposalTargets(ctx context.Context, projectIDs, issueIDs []string) (map[string]ProposalProject, map[string]ProposalIssue, error) {
	projects := map[string]ProposalProject{}
	issues := map[string]ProposalIssue{}
	if len(projectIDs) == 0 {
		return projects, issues, nil
	}
	args := make([]any, 0, len(projectIDs)+len(issueIDs)+1)
	for _, id := range projectIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, archived FROM project
		WHERE id IN (`+placeholders(len(projectIDs))+`)`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("proposal projects: %w", err)
	}
	for rows.Next() {
		var p ProposalProject
		var archived int
		if err := rows.Scan(&p.ID, &p.Name, &archived); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("proposal projects: %w", err)
		}
		p.Archived = archived != 0
		projects[p.ID] = p
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, fmt.Errorf("proposal projects: %w", err)
	}
	if len(issueIDs) == 0 {
		return projects, issues, nil
	}
	args = append([]any{string(model.IssueCancelled)}, args...)
	for _, id := range issueIDs {
		args = append(args, id)
	}
	rows, err = s.db.QueryContext(ctx, `
		SELECT issue.id, issue.project_id, issue.number, COALESCE(issue_project.prefix, ''),
		       issue.title, issue.status, issue.priority,
		       CASE WHEN issue.status = ? THEN COALESCE((SELECT event.type FROM event
		            WHERE event.issue_id = issue.id AND event.type IN ('issue.accepted', 'issue.dismissed')
		            ORDER BY event.id DESC LIMIT 1), '') ELSE '' END,
		       CASE WHEN EXISTS (SELECT 1 FROM agent_proposal p WHERE p.issue_id = issue.id AND p.text_hash = '')
		            THEN issue.description ELSE '' END
		FROM issue LEFT JOIN issue_project ON issue_project.project_id = issue.project_id
		WHERE issue.project_id IN (`+placeholders(len(projectIDs))+`)
		  AND issue.id IN (`+placeholders(len(issueIDs))+`)`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("proposal issues: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			iss            ProposalIssue
			number         int
			prefix, status string
			decision       string
		)
		if err := rows.Scan(&iss.ID, &iss.ProjectID, &number, &prefix, &iss.Title, &status, &iss.Priority, &decision, &iss.Description); err != nil {
			return nil, nil, fmt.Errorf("proposal issues: %w", err)
		}
		iss.Status = model.IssueStatus(status)
		iss.Identifier = IssueIdentifier(prefix, number)
		iss.Dismissed = decision == "issue.dismissed"
		issues[iss.ID] = iss
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("proposal issues: %w", err)
	}
	return projects, issues, nil
}
