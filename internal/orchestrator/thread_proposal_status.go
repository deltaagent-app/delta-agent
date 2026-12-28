package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Following filed proposals back from a thread.
//
// The owner of a thread sees what became of each proposal they filed from
// it: the project, the issue's identifier and its current status (triage,
// accepted into backlog or todo, in progress, done, dismissed). Live
// details come only from projects the caller can still read: after an
// admin removes them from a project, its proposals show their key alone.
// Nothing here acts in Work: accepting, dismissing and starting stay on the
// issue in Work.

// ThreadProposalStatus is one proposal the owner filed from a thread, as
// GET /api/threads/{id}/proposals shows it.
type ThreadProposalStatus struct {
	// Key is the client's submission key for the proposal.
	Key     string    `json:"key"`
	FiledAt time.Time `json:"filed_at"`
	// ReportDeleted: the key names a report the thread no longer holds, so
	// no report page lists this proposal. It is about the owner's own
	// thread, so it is sent whether or not the project is readable.
	ReportDeleted bool `json:"report_deleted,omitempty"`
	// Readable is false when the caller can no longer read the project the
	// proposal went to: nothing about the project or issue is sent.
	Readable bool                   `json:"readable"`
	Project  *ThreadProposalProject `json:"project,omitempty"`
	// Issue is the issue as it is now; absent when it was deleted in Work.
	Issue *model.IssueRef `json:"issue,omitempty"`
	// TextHash fingerprints the title and description as filed
	// (proposalTextHash), so the client recognises a recommendation it
	// already filed. For a proposal filed before that was recorded it is
	// the issue's current text. Only sent with Issue.
	TextHash string `json:"text_hash,omitempty"`
	// Dismissed: the issue is cancelled and its last triage decision was a
	// dismissal (not a cancellation after it was accepted).
	Dismissed bool `json:"dismissed,omitempty"`
	// IssueDeleted: a person deleted the issue in Work.
	IssueDeleted bool `json:"issue_deleted,omitempty"`
}

// ThreadProposalProject names the project a proposal went to.
type ThreadProposalProject struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Archived bool   `json:"archived"`
}

// MaxThreadProposalStatuses caps GET /api/threads/{id}/proposals: the newest
// this many, so one thread's list stays a bounded read on the single SQLite
// connection however much it filed.
const MaxThreadProposalStatuses = 200

// ThreadProposalList is what GET /api/threads/{id}/proposals answers.
type ThreadProposalList struct {
	Proposals []ThreadProposalStatus `json:"proposals"`
	// Truncated: the thread filed more than MaxThreadProposalStatuses and
	// the oldest are left out.
	Truncated bool `json:"truncated,omitempty"`
}

// ThreadProposalStatuses lists what the owner filed from a thread, oldest
// first, with each issue as it is now: at most MaxThreadProposalStatuses, the
// newest. readable says whether the caller can still read a project; for one
// they cannot, no project or issue is read at all and the entry carries only
// its key, its time and whether its report was deleted. Projects and issues
// come in one query each. A thread the owner does not own is ErrNotFound.
func (o *Orchestrator) ThreadProposalStatuses(ctx context.Context, owner, threadID string, readable func(projectID string) bool) (*ThreadProposalList, error) {
	links, truncated, err := o.st.ListThreadProposals(ctx, owner, threadID, MaxThreadProposalStatuses)
	if err != nil {
		return nil, err
	}
	canRead := map[string]bool{}
	var projectIDs, issueIDs []string
	for _, l := range links {
		ok, seen := canRead[l.ProjectID]
		if !seen {
			ok = readable(l.ProjectID)
			canRead[l.ProjectID] = ok
			if ok {
				projectIDs = append(projectIDs, l.ProjectID)
			}
		}
		if ok {
			issueIDs = append(issueIDs, l.IssueID)
		}
	}
	projects, issues, err := o.st.ProposalTargets(ctx, projectIDs, issueIDs)
	if err != nil {
		return nil, err
	}
	out := make([]ThreadProposalStatus, 0, len(links))
	for _, l := range links {
		st := ThreadProposalStatus{Key: l.Key, FiledAt: l.FiledAt, ReportDeleted: l.ReportDeleted}
		project, found := projects[l.ProjectID]
		if !canRead[l.ProjectID] || !found {
			// Unreadable, or the project is gone (its mappings go with it): never guess.
			out = append(out, st)
			continue
		}
		st.Readable = true
		st.Project = &ThreadProposalProject{ID: project.ID, Name: project.Name, Archived: project.Archived}
		if iss, found := issues[l.IssueID]; found && iss.ProjectID == l.ProjectID {
			ref := iss.IssueRef
			st.Issue, st.Dismissed, st.TextHash = &ref, iss.Dismissed, l.TextHash
			if st.TextHash == "" {
				st.TextHash = proposalTextHash(iss.Title, iss.Description)
			}
		} else {
			st.IssueDeleted = true
		}
		out = append(out, st)
	}
	return &ThreadProposalList{Proposals: out, Truncated: truncated}, nil
}
