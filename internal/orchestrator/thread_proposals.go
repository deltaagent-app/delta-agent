package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// Filing Agent proposals into Work.
//
// The owner of a private Agent thread selects briefs from it and files them
// as triage issues of one Work project. It carries only what the person
// selected: a title, a description, a priority and labels. The one other way
// from a thread into Work is an action of the agent itself
// (thread_actions.go), which files through the same checks. The issue's source is agent_thread; it
// names no thread, task or message, so project readers learn nothing about
// the conversation. The private mapping from (thread, key) to the issue
// lives with the thread.
//
// Everything else stays with the existing issue paths (createIssue): the
// same validation and secret masking, numbering, timeline and SSE. The issue
// is always in triage, so the human gates hold: a person accepts or
// dismisses it, starts a task from it and closes it, and the tracker sync
// exports nothing before acceptance. Filing starts no task.

const (
	// maxThreadProposals bounds one batch.
	maxThreadProposals = 10
	// maxProposalKey is the longest submission key, as a thread client_id.
	maxProposalKey = 128
)

var (
	// ErrProjectArchived refuses filing into an archived project.
	ErrProjectArchived = errors.New("project is archived")
	// ErrProposalChanged: the submission key was filed before with other
	// content or into another project.
	ErrProposalChanged = store.ErrProposalChanged
	// ErrProposalIssueGone: the issue a key filed was deleted in Work.
	ErrProposalIssueGone = store.ErrProposalIssueGone
)

// ModuleOffError refuses an action because a module is off in the project.
type ModuleOffError struct{ Module string }

func (e *ModuleOffError) Error() string { return moduleOffReason(e.Module) }

// threadIDRE finds a private thread's or report's id, or a link that
// carries one: project readers can open neither.
var threadIDRE = regexp.MustCompile(`(thr|rpt)_[0-9a-f]{24}`)

// ThreadProposalInput is one brief the owner selected in a thread. Key is
// the client's stable submission key: send the same key and content again
// to learn what became of an earlier submission.
type ThreadProposalInput struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels"`
}

// ThreadProposalsInput is POST /api/threads/{id}/proposals: a batch filed
// into one project.
type ThreadProposalsInput struct {
	ProjectID string                `json:"project_id"`
	Proposals []ThreadProposalInput `json:"proposals"`
}

// ThreadProposalOutcome is what became of one proposal of a batch: the
// issue it filed (Created) or filed before, or why it failed.
type ThreadProposalOutcome struct {
	Key     string
	Issue   *model.Issue
	Created bool
	Err     error
}

// FileThreadProposals files the owner's selected briefs as triage issues of
// one project. It answers an error when the batch cannot be filed at all: a
// thread the owner does not own (not found), a project its agent is not linked
// to, a missing or archived project, or Issues off there. Otherwise each
// proposal has its own outcome, so one invalid or conflicting proposal never holds the others back. The API has
// checked the caller's membership and role in the project on this request.
func (o *Orchestrator) FileThreadProposals(ctx context.Context, owner, threadID string, in ThreadProposalsInput) ([]ThreadProposalOutcome, error) {
	if _, err := o.st.GetThreadSummary(ctx, owner, threadID); err != nil {
		return nil, err
	}
	if n := len(in.Proposals); n == 0 || n > maxThreadProposals {
		return nil, fmt.Errorf("%w: send 1 to %d proposals", ErrInvalid, maxThreadProposals)
	}
	if err := o.checkThreadProjects(ctx, owner, threadID, in.ProjectID); err != nil {
		return nil, err
	}
	project, err := o.proposalProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	out := make([]ThreadProposalOutcome, len(in.Proposals))
	seen := make(map[string]bool, len(in.Proposals))
	filed := false
	for i, p := range in.Proposals {
		out[i].Key = p.Key
		if strings.TrimSpace(p.Key) == "" || len(p.Key) > maxProposalKey {
			out[i].Err = fmt.Errorf("%w: key must be 1 to %d bytes", ErrInvalid, maxProposalKey)
			continue
		}
		if seen[p.Key] {
			out[i].Err = fmt.Errorf("%w: key %q appears more than once in this batch", ErrInvalid, p.Key)
			continue
		}
		seen[p.Key] = true
		if threadIDRE.MatchString(p.Title) || threadIDRE.MatchString(p.Description) {
			out[i].Err = fmt.Errorf("%w: remove the link to the private Agent thread or report; project readers cannot open it", ErrInvalid)
			continue
		}
		title, description, priority := p.Title, p.Description, p.Priority
		labels := p.Labels
		if labels == nil {
			labels = []string{}
		}
		status := model.IssueTriage
		iss, created, err := o.createIssue(ctx, project.ID, IssueInput{
			Title: &title, Description: &description, Status: &status,
			Priority: &priority, Labels: &labels,
			source: model.IssueSourceAgentThread,
			proposal: &store.ThreadProposal{
				Owner: owner, ThreadID: threadID, Key: p.Key,
				Digest:   proposalDigest(project.ID, p.Title, p.Description, p.Priority, labels),
				TextHash: proposalTextHash(p.Title, p.Description),
			},
		})
		out[i].Issue, out[i].Created, out[i].Err = iss, created, err
		filed = filed || created
	}
	if filed {
		o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadID: threadID, ThreadOwner: owner})
	}
	return out, nil
}

// proposalProject is the project a batch files into, checked again on every
// submission: it exists, is not archived and has Issues on.
func (o *Orchestrator) proposalProject(ctx context.Context, projectID string) (*model.Project, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, fmt.Errorf("%w: project_id names the Work project to file into", ErrInvalid)
	}
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project.Archived {
		return nil, fmt.Errorf("%w: restore %s in Work before filing into it", ErrProjectArchived, project.Name)
	}
	if !o.moduleOn(ctx, project.ID, modules.Issues) {
		return nil, &ModuleOffError{Module: modules.Issues}
	}
	return project, nil
}

// proposalTextHash fingerprints a proposal's text, to recognise a
// recommendation the thread already filed: 32-bit FNV-1a over the title with
// its whitespace collapsed, a newline and the trimmed description. The web
// client computes the same (textHash in web/src/lib/agentProposals.ts). A
// collision only mislabels a button, so it need not be cryptographic.
func proposalTextHash(title, description string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.Join(strings.Fields(title), " ") + "\n" + strings.TrimSpace(description)))
	return fmt.Sprintf("%08x", h.Sum32())
}

// proposalDigest fingerprints a submission as sent: the same key with the
// same digest is a replay, with another digest a conflict.
func proposalDigest(projectID, title, description string, priority int, labels []string) string {
	b, _ := json.Marshal(struct {
		Project     string   `json:"p"`
		Title       string   `json:"t"`
		Description string   `json:"d"`
		Priority    int      `json:"r"`
		Labels      []string `json:"l"`
	}{projectID, title, description, priority, labels})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
