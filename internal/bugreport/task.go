package bugreport

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// maxEvents is how many of a task's latest events a bundle holds.
	maxEvents = 5000
	// maxMessages is how many messages a bundle holds when the person
	// includes the conversation, the latest of each run.
	maxMessages = 5000
)

// TaskReader reads what a bundle holds of a task. *store.Store is one.
type TaskReader interface {
	GetTask(ctx context.Context, id string) (*model.Task, error)
	ListRuns(ctx context.Context, taskID string) ([]model.Run, error)
	ListEvents(ctx context.Context, taskID string, limit int) ([]model.TimelineEvent, error)
	ListMessages(ctx context.Context, runID string, afterSeq int64, limit int) ([]model.Message, int64, error)
}

// Task is what a bundle holds of one task: the task and its runs, its
// timeline and, when the person includes it, its conversation.
type Task struct {
	Task   model.Task
	Runs   []model.Run
	Events []model.TimelineEvent
	// Messages are nil unless the conversation is included.
	Messages []model.Message
	// Text says the person included the task's title, brief and
	// conversation, and the free text of its timeline.
	Text bool
}

// ErrTaskNotFound is a task id that names no task.
var ErrTaskNotFound = fmt.Errorf("task not found")

// ReadTask reads the task id from r: the task, its runs, its latest events,
// and with text its messages. mask is applied to every message as the
// server applies it when it serves them.
func ReadTask(ctx context.Context, r TaskReader, id string, text bool, mask func(string) string) (*Task, error) {
	id = strings.TrimSpace(id)
	task, err := r.GetTask(ctx, id)
	if err != nil || task == nil {
		if !strings.HasPrefix(id, "tsk_") {
			if t, err2 := r.GetTask(ctx, "tsk_"+id); err2 == nil && t != nil {
				task, err = t, nil
			}
		}
	}
	if task == nil {
		if err == nil || strings.Contains(strings.ToLower(err.Error()), "not found") {
			return nil, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
		}
		return nil, fmt.Errorf("read task %s: %w", id, err)
	}
	runs, err := r.ListRuns(ctx, task.ID)
	if err != nil {
		return nil, fmt.Errorf("read runs of %s: %w", task.ID, err)
	}
	events, err := r.ListEvents(ctx, task.ID, maxEvents)
	if err != nil {
		return nil, fmt.Errorf("read events of %s: %w", task.ID, err)
	}
	out := &Task{Task: *task, Runs: runs, Events: events, Text: text}
	if !text {
		return out, nil
	}
	out.Messages = []model.Message{}
	for i := len(runs) - 1; i >= 0 && len(out.Messages) < maxMessages; i-- {
		msgs, err := runMessages(ctx, r, runs[i].ID, maxMessages-len(out.Messages))
		if err != nil {
			return nil, err
		}
		if mask != nil {
			for j := range msgs {
				msgs[j].Content = mask(msgs[j].Content)
			}
		}
		out.Messages = append(msgs, out.Messages...)
	}
	return out, nil
}

// runMessages reads a run's messages, at most limit of its latest.
func runMessages(ctx context.Context, r TaskReader, runID string, limit int) ([]model.Message, error) {
	var all []model.Message
	var after int64
	for {
		page, next, err := r.ListMessages(ctx, runID, after, 1000)
		if err != nil {
			return nil, fmt.Errorf("read messages of run %s: %w", runID, err)
		}
		all = append(all, page...)
		if len(all) > limit {
			all = all[len(all)-limit:]
		}
		if len(page) == 0 || next <= after {
			return all, nil
		}
		after = next
	}
}

// taskRecord is task.json: the task's settings and outcome, and its runs.
// The fields are listed one by one, so a field added to model.Task stays out
// until someone decides it belongs here.
type taskRecord struct {
	ID             string        `json:"id"`
	Status         string        `json:"status"`
	Title          string        `json:"title,omitempty"`
	Prompt         string        `json:"prompt,omitempty"`
	PromptChars    int           `json:"prompt_chars"`
	ContextChars   int           `json:"context_chars"`
	Project        string        `json:"project,omitempty"`
	Repo           string        `json:"repo,omitempty"`
	AgentKind      string        `json:"agent_kind"`
	AgentModel     string        `json:"agent_model,omitempty"`
	AgentEffort    string        `json:"agent_effort,omitempty"`
	PermissionMode string        `json:"permission_mode,omitempty"`
	Worktree       bool          `json:"worktree"`
	AutoStart      bool          `json:"auto_start,omitempty"`
	UsageLimited   bool          `json:"usage_limited,omitempty"`
	OnRunner       bool          `json:"on_runner,omitempty"`
	RunnerPool     bool          `json:"runner_pool,omitempty"`
	FromSchedule   bool          `json:"from_schedule,omitempty"`
	FromTrigger    bool          `json:"from_trigger,omitempty"`
	Subtask        bool          `json:"subtask,omitempty"`
	HasRubric      bool          `json:"has_rubric,omitempty"`
	QueueHold      string        `json:"queue_hold,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	FinishedAt     *time.Time    `json:"finished_at,omitempty"`
	Error          string        `json:"error,omitempty"`
	Runs           []runRecord   `json:"runs"`
	Withheld       []string      `json:"withheld,omitempty"`
	Counts         recordCounts  `json:"counts"`
	Includes       recordInclude `json:"includes"`
}

type recordCounts struct {
	Runs     int `json:"runs"`
	Events   int `json:"events"`
	Messages int `json:"messages,omitempty"`
}

type recordInclude struct {
	Conversation bool `json:"conversation"`
}

type runRecord struct {
	ID             string     `json:"id"`
	Attempt        int        `json:"attempt"`
	AgentKind      string     `json:"agent_kind"`
	AgentVersion   string     `json:"agent_version,omitempty"`
	AgentModel     string     `json:"agent_model,omitempty"`
	ModelChoice    string     `json:"agent_model_choice,omitempty"`
	Status         string     `json:"status"`
	Session        string     `json:"runtime_session,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
	LastActivityAt time.Time  `json:"last_activity_at,omitzero"`
	ExitReason     string     `json:"exit_reason,omitempty"`
	Resumed        bool       `json:"resumed,omitempty"`
	PermissionMode string     `json:"permission_mode,omitempty"`
	Billing        string     `json:"billing,omitempty"`
	OnRunner       bool       `json:"on_runner,omitempty"`
	Worktree       bool       `json:"worktree,omitempty"`
	Handoff        bool       `json:"handoff,omitempty"`
	Usage          *usage     `json:"usage,omitempty"`
}

type usage struct {
	Model      string  `json:"model,omitempty"`
	Input      int64   `json:"input_tokens,omitempty"`
	Output     int64   `json:"output_tokens,omitempty"`
	CacheRead  int64   `json:"cache_read_tokens,omitempty"`
	CacheWrite int64   `json:"cache_write_tokens,omitempty"`
	CostUSD    float64 `json:"cost_usd,omitempty"`
}

func (r *Redactor) taskRecord(t *Task, projectLabel string) taskRecord {
	task := t.Task
	rec := taskRecord{
		ID: task.ID, Status: string(task.Status),
		PromptChars: len([]rune(task.Prompt)), ContextChars: len([]rune(task.Context)),
		Project: projectLabel, AgentKind: task.AgentKind, AgentModel: task.AgentModel,
		AgentEffort: task.AgentEffort, PermissionMode: string(task.PermissionMode),
		Worktree: task.Worktree, AutoStart: task.AutoStart, UsageLimited: task.UsageLimited,
		OnRunner: task.RunnerID != "", RunnerPool: task.RunnerPool,
		FromSchedule: task.ScheduleID != "", FromTrigger: task.TriggerID != "",
		Subtask: task.ParentID != "", HasRubric: task.RubricID != "" || len(task.Rubric) > 0,
		CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt, FinishedAt: task.FinishedAt,
		Error:    r.Text(task.Error),
		Includes: recordInclude{Conversation: t.Text},
		Counts:   recordCounts{Runs: len(t.Runs), Events: len(t.Events), Messages: len(t.Messages)},
	}
	if task.QueueHold != nil {
		rec.QueueHold = task.QueueHold.Reason
	}
	if task.RepoPath != "" {
		rec.Repo = r.Text(task.RepoPath)
	}
	if t.Text {
		rec.Title, rec.Prompt = r.Text(task.Title), r.Text(task.Prompt)
	} else {
		rec.Withheld = []string{"title", "prompt", "context"}
	}
	rec.Runs = make([]runRecord, 0, len(t.Runs))
	for _, run := range t.Runs {
		rr := runRecord{
			ID: run.ID, Attempt: run.Attempt, AgentKind: run.AgentKind, AgentVersion: run.AgentVersion,
			AgentModel: run.AgentModel, ModelChoice: run.AgentModelChoice,
			Status: string(run.Status), Session: r.Text(run.HerdrSession), StartedAt: run.StartedAt,
			EndedAt: run.EndedAt, LastActivityAt: run.LastActivityAt, ExitReason: r.Text(run.ExitReason),
			Resumed: run.Resumed, PermissionMode: string(run.PermissionMode), Billing: run.Billing,
			OnRunner: run.RunnerID != "", Worktree: run.WorktreePath != "", Handoff: run.Handoff != "",
		}
		if u := run.Usage; u != nil {
			rr.Usage = &usage{Model: u.Model, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead,
				CacheWrite: u.CacheWrite, CostUSD: u.CostUSD}
		}
		rec.Runs = append(rec.Runs, rr)
	}
	return rec
}

// eventRecord is one line of events.jsonl.
type eventRecord struct {
	ID        int64          `json:"id"`
	RunID     string         `json:"run_id,omitempty"`
	Type      string         `json:"type"`
	CreatedAt time.Time      `json:"created_at"`
	ByPerson  bool           `json:"by_person,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// textKeys hold what a person or an agent wrote, or what was on an agent's
// screen: withheld whatever they look like unless the person includes the
// conversation. A branch is named after the task's title.
var textKeys = map[string]bool{
	"title": true, "prompt": true, "text": true, "body": true, "content": true,
	"question": true, "answer": true, "comment": true, "description": true,
	"summary": true, "screen": true, "input": true, "tool_input": true,
	"argv": true, "command": true, "brief": true, "reply": true, "notes": true,
	"branch": true, "label": true, "name": true, "actor_name": true,
	"user": true, "username": true, "email": true,
}

// diagnosticKeys hold what Delta Agent or a program said went wrong: kept,
// redacted, even when they are sentences.
var diagnosticKeys = map[string]bool{
	"error": true, "err": true, "reason": true, "detail": true, "problem": true,
	"problems": true, "exit_reason": true, "hint": true, "status": true,
}

// maxWordChars is the longest single word kept outside diagnosticKeys: ids,
// states, kinds, versions and paths are words; a sentence is not.
const maxWordChars = 160

func (r *Redactor) eventRecord(e model.TimelineEvent, text bool) eventRecord {
	rec := eventRecord{ID: e.ID, RunID: e.RunID, Type: e.Type, CreatedAt: e.CreatedAt, ByPerson: e.ActorID != ""}
	if len(e.Payload) > 0 {
		rec.Payload, _ = r.payloadValue("", e.Payload, text).(map[string]any)
	}
	return rec
}

// payloadValue redacts one value of an event's payload. key is the nearest
// map key above it.
func (r *Redactor) payloadValue(key string, v any, text bool) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			out[k] = r.payloadValue(strings.ToLower(k), child, text)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = r.payloadValue(key, child, text)
		}
		return out
	case string:
		switch {
		case t == "":
			return t
		case secretKey(key):
			return Redacted
		case text || diagnosticKeys[key]:
			return r.Text(t)
		case textKeys[key] || !oneWord(t):
			return withheld(t)
		}
		return r.Text(t)
	}
	return v
}

// oneWord reports whether s is short and holds no space: an id, a state, a
// path, a version.
func oneWord(s string) bool {
	return len(s) <= maxWordChars && strings.IndexFunc(s, unicode.IsSpace) < 0
}

// withheld is what a left-out text becomes: its length, so a maintainer can
// tell an empty answer from a long one.
func withheld(s string) string {
	return "[withheld: " + strconv.Itoa(len([]rune(s))) + " characters]"
}

// messageRecord is one line of messages.jsonl, written only when the person
// includes the conversation.
type messageRecord struct {
	RunID     string    `json:"run_id"`
	Seq       int64     `json:"seq"`
	Role      string    `json:"role"`
	Kind      string    `json:"kind,omitempty"`
	ToolName  string    `json:"tool_name,omitempty"`
	Partial   bool      `json:"partial,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Content   string    `json:"content"`
}

func (r *Redactor) messageRecord(m model.Message) messageRecord {
	return messageRecord{
		RunID: m.RunID, Seq: m.Seq, Role: string(m.Role), Kind: string(m.Kind), ToolName: m.ToolName,
		Partial: m.Partial, CreatedAt: m.CreatedAt, Content: r.Text(m.Content),
	}
}
