package orchestrator

import (
	"context"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 50
)

// MessageHit is one message search result. It carries enough context to open
// the owning task at the matching sequence.
type MessageHit struct {
	TaskID    string            `json:"task_id"`
	RunID     string            `json:"run_id"`
	MessageID string            `json:"message_id"`
	Seq       int64             `json:"seq"`
	Role      model.MessageRole `json:"role"`
	Kind      model.MessageKind `json:"kind"`
	Snippet   string            `json:"snippet"`
	CreatedAt time.Time         `json:"created_at"`
}

// LibraryHit is one matching artifact, skill or memory. Title is the
// artifact title, the skill name, or the start of the memory; Snippet is plain
// text around the match.
type LibraryHit struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Snippet   string    `json:"snippet"`
	Type      string    `json:"type,omitempty"`
	Category  string    `json:"category,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SearchResult is the payload of GET /api/search.
type SearchResult struct {
	Tasks     []model.TaskSummary `json:"tasks"`
	Messages  []MessageHit        `json:"messages"`
	Artifacts []LibraryHit        `json:"artifacts"`
	Skills    []LibraryHit        `json:"skills"`
	Memories  []LibraryHit        `json:"memories"`
}

// Search matches tasks, messages, artifacts, skills and memories in one
// project. A blank query returns empty arrays. The limit applies per result
// kind; it defaults to 20 and is capped at 50. An empty projectID searches
// every project.
func (o *Orchestrator) Search(ctx context.Context, projectID, query string, limit int) (*SearchResult, error) {
	out := &SearchResult{
		Tasks: []model.TaskSummary{}, Messages: []MessageHit{},
		Artifacts: []LibraryHit{}, Skills: []LibraryHit{}, Memories: []LibraryHit{},
	}
	if strings.TrimSpace(query) == "" {
		return out, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	hits, err := o.st.Search(ctx, projectID, query, limit)
	if err != nil {
		return nil, err
	}
	positions, err := o.st.QueuePositions(ctx)
	if err != nil {
		o.log.Debug("search: queue positions", "err", err)
	}
	tasks := make([]model.Task, 0, len(hits.Tasks))
	for _, h := range hits.Tasks {
		tasks = append(tasks, h.Task)
	}
	summaries := o.profileSummaries(ctx, tasks)
	usages := o.loadTaskUsages(ctx, taskIDsOf(tasks))
	for _, h := range hits.Tasks {
		view := model.TaskSummaryOf(h.Task)
		view.Profile = summaries[h.Task.ProfileID]
		view.QueuePosition = positions[h.Task.ID]
		view.Warning, view.WarningMsgs = o.taskWarnings(ctx, h.Task)
		run, _ := o.st.LatestRun(ctx, h.Task.ID)
		view.SandboxState, _ = o.taskSandboxState(ctx, h.Task, run)
		view.Usage = taskUsageSummaryOf(usages[h.Task.ID], nil)
		out.Tasks = append(out.Tasks, view)
	}
	for _, m := range hits.Messages {
		out.Messages = append(out.Messages, MessageHit{
			TaskID:    m.TaskID,
			RunID:     m.RunID,
			MessageID: m.MessageID,
			Seq:       m.Seq,
			Role:      m.Role,
			Kind:      m.Kind,
			Snippet:   m.Snippet,
			CreatedAt: m.CreatedAt,
		})
	}
	library, err := o.st.SearchLibrary(ctx, projectID, query, limit)
	if err != nil {
		return nil, err
	}
	out.Artifacts = libraryHits(library[store.LibraryArtifact])
	out.Skills = libraryHits(library[store.LibrarySkill])
	out.Memories = libraryHits(library[store.LibraryMemory])
	return out, nil
}

func libraryHits(in []store.LibraryHit) []LibraryHit {
	out := make([]LibraryHit, 0, len(in))
	for _, h := range in {
		out = append(out, LibraryHit{
			ID: h.ID, Title: h.Title, Snippet: h.Snippet,
			Type: h.Type, Category: h.Category, UpdatedAt: h.UpdatedAt,
		})
	}
	return out
}
