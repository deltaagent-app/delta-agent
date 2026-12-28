package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

var (
	// ErrProposalChanged refuses a submission key already used for other
	// content or another project: a key files one issue, never two.
	ErrProposalChanged = errors.New("this proposal key was already filed with other content or into another project")
	// ErrProposalIssueGone answers a replay whose issue was deleted in Work
	// since. The proposal is not filed again: a person removed it.
	ErrProposalIssueGone = errors.New("the issue filed for this proposal was deleted")
)

// ThreadProposal is the private side of one proposal filed from a thread:
// whose thread, the client's submission key and the digest of what was
// submitted (target project included). TextHash fingerprints the submitted
// title and description alone.
type ThreadProposal struct {
	Owner, ThreadID, Key, Digest, TextHash string
	// Rank places the issue; nil ranks it first in its project.
	Rank *float64
	// Subs are sub-issues filed with it, in this order.
	Subs []ThreadSubIssue
}

// ThreadSubIssue is a sub-issue filed with its parent. After holds the
// indexes of earlier ones that block it.
type ThreadSubIssue struct {
	Issue model.Issue
	After []int
}

// GetThreadSummary reads one owned thread without its messages.
func (s *Store) GetThreadSummary(ctx context.Context, owner, id string) (model.AgentThread, error) {
	return scanThread(s.db.QueryRowContext(ctx, `SELECT `+threadCols+` FROM agent_thread
		WHERE owner_user_id IS ? AND id = ?`, threadUser(owner), id))
}

// FileThreadProposal files iss, with p.Subs under it, in one transaction: it
// checks that the owner still owns the thread, then either finds the issue an
// earlier submission of the same key filed, or numbers and inserts iss and
// records the mapping and a private thread event. created is false for a replay,
// which returns the issue as it is now. Subs get their ids in p.
func (s *Store) FileThreadProposal(ctx context.Context, p ThreadProposal, iss model.Issue, defaultPrefix string) (*model.Issue, bool, error) {
	if err := prepareIssue(&iss); err != nil {
		return nil, false, err
	}
	for i := range p.Subs {
		sub := &p.Subs[i].Issue
		sub.ParentID = iss.ID
		if err := prepareIssue(sub); err != nil {
			return nil, false, err
		}
		for _, n := range p.Subs[i].After {
			if n < 0 || n >= i {
				return nil, false, errors.New("store: file proposal: a sub-issue waits only for earlier ones")
			}
			sub.BlockedBy = append(sub.BlockedBy, p.Subs[n].Issue.ID)
		}
	}
	// The mapping and the event are rows of the thread: written with
	// secure_delete on, as every write to them is (see changeThread).
	var issueID, projectID, digest string
	replay := false
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if _, err := ownedThread(ctx, tx, p.Owner, p.ThreadID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT issue_id, project_id, digest FROM agent_proposal
			WHERE thread_id = ? AND proposal_key = ?`, p.ThreadID, p.Key).Scan(&issueID, &projectID, &digest)
		switch {
		case err == nil:
			replay = true
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return wrapID("file proposal", p.ThreadID, err)
		}
		if err := insertIssue(ctx, tx, &iss, defaultPrefix); err != nil {
			return err
		}
		for i := range p.Subs {
			if err := insertIssue(ctx, tx, &p.Subs[i].Issue, defaultPrefix); err != nil {
				return err
			}
		}
		if err := rankFiled(ctx, tx, iss, p); err != nil {
			return wrapID("file proposal", p.ThreadID, err)
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_proposal
			(thread_id, proposal_key, project_id, issue_id, digest, text_hash, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			p.ThreadID, p.Key, iss.ProjectID, iss.ID, p.Digest, p.TextHash, now); err != nil {
			return wrapID("file proposal", p.ThreadID, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_thread_event(thread_id, kind, created_at)
			VALUES (?, 'proposal.filed', ?)`, p.ThreadID, now); err != nil {
			return wrapID("file proposal", p.ThreadID, err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if replay {
		if digest != p.Digest || projectID != iss.ProjectID {
			return nil, false, ErrProposalChanged
		}
		found, err := s.GetIssue(ctx, issueID)
		if errors.Is(err, ErrNotFound) || err == nil && found.ProjectID != projectID {
			return nil, false, ErrProposalIssueGone
		}
		return found, false, err
	}
	created, err := s.GetIssue(ctx, iss.ID)
	return created, true, err
}

// rankFiled puts what was just filed in order. Each insert ranked its issue
// first, so without this the last sub-issue would lead.
func rankFiled(ctx context.Context, tx *sql.Tx, iss model.Issue, p ThreadProposal) error {
	rank := func(id string, at float64) error {
		_, err := tx.ExecContext(ctx, `UPDATE issue SET sort_order = ? WHERE id = ?`, at, id)
		return err
	}
	first := iss.SortOrder - float64(len(p.Subs))
	for i := range p.Subs {
		if err := rank(p.Subs[i].Issue.ID, first+float64(i+1)); err != nil {
			return err
		}
	}
	if p.Rank != nil {
		first = *p.Rank
	}
	if p.Rank == nil && len(p.Subs) == 0 {
		return nil
	}
	return rank(iss.ID, first)
}
