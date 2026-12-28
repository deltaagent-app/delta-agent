package model

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"time"
)

// IssueStatus is where a work item stands in the project's workflow. It is
// separate from TaskStatus: a task is one agent attempt, an issue is the work
// behind any number of them.
type IssueStatus string

const (
	// IssueTriage holds proposals an agent or a trigger filed. They wait for
	// the human to accept (into backlog or todo) or dismiss them.
	IssueTriage IssueStatus = "triage"
	// IssueDeferred stores work the human put off: out of the backlog and the
	// board until the human moves it on (into backlog or todo) or dismisses it.
	IssueDeferred   IssueStatus = "deferred"
	IssueBacklog    IssueStatus = "backlog"
	IssueTodo       IssueStatus = "todo"
	IssueInProgress IssueStatus = "in_progress"
	IssueInReview   IssueStatus = "in_review"
	// IssueDone is only ever set by the human.
	IssueDone      IssueStatus = "done"
	IssueCancelled IssueStatus = "cancelled"
)

// IssueStatuses lists the workflow in board order.
var IssueStatuses = []IssueStatus{
	IssueTriage, IssueDeferred, IssueBacklog, IssueTodo, IssueInProgress, IssueInReview,
	IssueDone, IssueCancelled,
}

// Valid reports whether s is a known workflow status.
func (s IssueStatus) Valid() bool {
	for _, known := range IssueStatuses {
		if s == known {
			return true
		}
	}
	return false
}

// Closed reports whether the issue is finished: done or cancelled. Task
// activity never moves a closed issue; only the human reopens it.
func (s IssueStatus) Closed() bool {
	return s == IssueDone || s == IssueCancelled
}

// Parked reports whether the issue waits outside the workflow for the human:
// in triage or deferred. Only the human moves it on, so task activity and
// agents leave it where it is and the external tracker does not get it.
func (s IssueStatus) Parked() bool {
	return s == IssueTriage || s == IssueDeferred
}

// Issue priorities. Zero is "no priority".
const (
	PriorityNone   = 0
	PriorityUrgent = 1
	PriorityHigh   = 2
	PriorityMedium = 3
	PriorityLow    = 4
)

// PriorityQueueRank orders queued tasks by their issue's priority: urgent,
// then high, then normal work, then low. Medium, no priority and a task
// without an issue are all normal, so plain tasks keep their place.
func PriorityQueueRank(priority int) int {
	switch priority {
	case PriorityUrgent:
		return 0
	case PriorityHigh:
		return 1
	case PriorityLow:
		return 3
	}
	return 2
}

// Issue assignees other than an agent profile id.
const (
	AssigneeNone = ""
	// AssigneeMe is the human operator of an instance without user
	// accounts, where "me" is everyone who holds the token. Once accounts
	// exist, a signed-in person who assigns "me" stores their own user id,
	// and a filter on "me" means the person asking; a stored "me"
	// stays the operator token's.
	AssigneeMe = "me"
	// AssigneeUserPrefix starts an assignee that names a user account: the
	// user's id.
	AssigneeUserPrefix = "usr_"
)

// IsUserAssignee reports whether assignee names a user account.
func IsUserAssignee(assignee string) bool {
	return strings.HasPrefix(assignee, AssigneeUserPrefix)
}

// Issue sources: who filed it.
const (
	IssueSourceHuman   = "human"
	IssueSourceAgent   = "agent"
	IssueSourceTrigger = "trigger"
	// IssueSourceTracker is an issue imported from the project's external
	// tracker.
	IssueSourceTracker = "tracker"
	// IssueSourceAgentThread is a proposal a person filed from a private
	// Agent thread. The issue names no thread, task or message: the mapping
	// stays with the thread, visible to its owner only.
	IssueSourceAgentThread = "agent_thread"
)

// Issue is a project's work item: something to do, written down before it is
// ready to brief and kept after its tasks end. Identifier is the project's
// prefix and the issue number ("ABC-42"); numbers are never reused.
type Issue struct {
	ID          string      `json:"id"`
	ProjectID   string      `json:"project_id"`
	Number      int         `json:"number"`
	Identifier  string      `json:"identifier"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Status      IssueStatus `json:"status"`
	Priority    int         `json:"priority"`
	Labels      []string    `json:"labels"`
	// Assignee is "", "me", a user id or an agent profile id. Starting the
	// issue uses an assigned profile as the agent.
	Assignee        string          `json:"assignee"`
	AssigneeProfile *ProfileSummary `json:"assignee_profile,omitempty"`
	// AssigneeUser names the account a user assignee is.
	AssigneeUser *PersonRef `json:"assignee_user,omitempty"`
	ParentID     string     `json:"parent_id,omitempty"`
	// BlockedBy lists the issues that must finish before this one, by id.
	BlockedBy []string `json:"blocked_by"`
	// SortOrder is the manual rank in the backlog; lower comes first.
	SortOrder float64 `json:"sort_order"`
	// Source is human, agent, trigger, tracker or agent_thread. An agent's
	// proposal records the task that filed it, a trigger's the trigger; one
	// filed from a private Agent thread records nothing about the thread.
	Source          string `json:"source"`
	SourceTaskID    string `json:"source_task_id,omitempty"`
	SourceTriggerID string `json:"source_trigger_id,omitempty"`
	// Fingerprint de-duplicates an agent's proposals within one task. It is
	// never sent to clients.
	Fingerprint string     `json:"-"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	// CompletedAt is set when the issue is closed (done or cancelled) and
	// cleared when it reopens.
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	// External links the issue to its copy in the project's external
	// tracker; nil when it has none.
	External *IssueExternal `json:"external,omitempty"`
	// TrackerHeld maps each tracked field an agent changed (title,
	// description, labels, priority) to IssueFieldHash of the value it set.
	// Never sent to clients; HeldFields is the part still in force.
	TrackerHeld map[string]string `json:"-"`
	// HeldFields lists the fields whose agent-made value waits for the
	// human's push before it may reach the external tracker.
	HeldFields []string `json:"held_fields,omitempty"`

	// Aggregates on list and detail responses.
	Tasks       IssueTaskCounts   `json:"tasks"`
	LatestTask  *IssueTaskSummary `json:"latest_task,omitempty"`
	SubIssues   IssueChildCounts  `json:"sub_issues"`
	BlockedOpen int               `json:"blocked_open,omitempty"`
}

// IssueTaskCounts summarizes an issue's tasks by what they wait on.
type IssueTaskCounts struct {
	Total int `json:"total"`
	// Active counts queued, starting, running, needs_input and waiting tasks.
	Active     int `json:"active"`
	NeedsInput int `json:"needs_input"`
	Review     int `json:"review"`
	Done       int `json:"done"`
	Failed     int `json:"failed"`
}

// IssueChildCounts is the sub-issue progress a parent row shows.
type IssueChildCounts struct {
	Total  int `json:"total"`
	Closed int `json:"closed"`
}

// IssueRef is the compact issue shape embedded in tasks and relations.
type IssueRef struct {
	ID         string      `json:"id"`
	Identifier string      `json:"identifier"`
	Title      string      `json:"title"`
	Status     IssueStatus `json:"status"`
	Priority   int         `json:"priority"`
}

// IssueTaskSummary is one task linked to an issue.
type IssueTaskSummary struct {
	ID         string          `json:"id"`
	Title      string          `json:"title"`
	Status     TaskStatus      `json:"status"`
	AgentKind  string          `json:"agent_kind"`
	ParentID   string          `json:"parent_id,omitempty"`
	SubtaskKey string          `json:"subtask_key,omitempty"`
	Profile    *ProfileSummary `json:"profile,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// IssueDetail is one issue with everything its page shows.
type IssueDetail struct {
	Issue
	Parent *IssueRef `json:"parent,omitempty"`
	// Children are the sub-issues in rank order.
	Children []IssueRef `json:"children"`
	// BlockedByIssues and Blocking resolve the relation in both directions.
	BlockedByIssues []IssueRef `json:"blocked_by_issues"`
	Blocking        []IssueRef `json:"blocking"`
	// TaskList is every linked task, newest first.
	TaskList []IssueTaskSummary `json:"task_list"`
	// SourceTask is the task whose agent filed the issue, when it still exists.
	SourceTask *IssueTaskSummary `json:"source_task,omitempty"`
	// Events is the issue's activity, oldest first.
	Events []TimelineEvent `json:"events"`
	// Comments are the issue's comments, oldest first: written in Delta Agent
	// or pulled from the tracker. An issue.comment or issue.fix event names
	// its comment by id.
	Comments []IssueComment `json:"comments"`
}

// Comment sources.
const (
	// CommentSourcePlatform is a comment written in Delta Agent: by the human,
	// or the fix recorded when a task on a linked issue was marked done.
	CommentSourcePlatform = "platform"
	// CommentSourceTracker is a comment pulled from the external tracker.
	CommentSourceTracker = "tracker"
)

// IssueComment is one comment on an issue. Comments on a linked issue are
// mirrored with the tracker both ways: a tracker comment is pulled in, and a
// Delta Agent comment is posted there.
type IssueComment struct {
	ID      string `json:"id"`
	IssueID string `json:"issue_id"`
	// Source is platform or tracker.
	Source string `json:"source"`
	// Author is the tracker's user name on a pulled comment; empty on a
	// Delta Agent comment.
	Author string `json:"author,omitempty"`
	Body   string `json:"body"`
	// TaskID names the task whose fix this comment records.
	TaskID string `json:"task_id,omitempty"`
	// External names the comment's copy in the tracker: always set on a
	// pulled comment, and on a Delta Agent comment once it was posted.
	External *CommentExternal `json:"external,omitempty"`
	// PushedAt is when Delta Agent posted it to the tracker.
	PushedAt  *time.Time `json:"pushed_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// CommentExternal is a comment's copy in the tracker.
type CommentExternal struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	URL      string `json:"url,omitempty"`
}

// IssueView is a saved board or backlog view.
type IssueView struct {
	ID        string           `json:"id"`
	ProjectID string           `json:"project_id"`
	Name      string           `json:"name"`
	Layout    string           `json:"layout"`   // list|board
	GroupBy   string           `json:"group_by"` // status|priority|assignee|label|none
	Filters   IssueViewFilters `json:"filters"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
}

// IssueViewFilters narrows a saved view. Empty lists mean no constraint.
type IssueViewFilters struct {
	Statuses   []IssueStatus `json:"status,omitempty"`
	Priorities []int         `json:"priority,omitempty"`
	Labels     []string      `json:"labels,omitempty"`
	Assignees  []string      `json:"assignee,omitempty"`
	Query      string        `json:"q,omitempty"`
	// ShowClosed includes done and cancelled issues.
	ShowClosed bool `json:"show_closed,omitempty"`
}

// IssueLabel is a label in use in a project and how many issues carry it.
type IssueLabel struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// IssueSettings is a project's issue numbering.
type IssueSettings struct {
	ProjectID string `json:"project_id"`
	// Prefix starts every identifier: "ABC" makes "ABC-42".
	Prefix string `json:"prefix"`
	// NextNumber is the number the next issue gets.
	NextNumber int `json:"next_number"`
}

// IssueExternal is an issue's link to the project's external tracker.
type IssueExternal struct {
	// Provider is github, gitlab, linear or jira.
	Provider string `json:"provider"`
	// ID is the tracker's stable id: GitHub's issue number, GitLab's iid,
	// Linear's issue UUID or Jira's numeric issue ID.
	ID string `json:"id"`
	// Key is what people call it there: "#12" or "ENG-42".
	Key string `json:"key"`
	URL string `json:"url,omitempty"`
	// SyncedAt is the last time Delta Agent and the tracker agreed.
	SyncedAt *time.Time `json:"synced_at,omitempty"`
	// Snapshot is the remote state last seen, as JSON, which tells which
	// side changed a field. Never sent to clients.
	Snapshot string `json:"-"`
}

// IssueTracker links a project's issues to an external tracker. Delta Agent
// keeps its own issues (identifiers, task links, triage) and mirrors the
// linked ones both ways. The token is never stored here: TokenSecret names a
// Delta Agent secret that holds it, and an empty name borrows the gh or glab
// login on this machine.
type IssueTracker struct {
	ProjectID string `json:"project_id"`
	// Provider is github, gitlab, linear or jira.
	Provider string `json:"provider"`
	// Repo is GitHub's owner/name, GitLab's project path, Linear's team
	// key or Jira's project key.
	Repo string `json:"repo"`
	// BaseURL is a self-hosted GitHub or GitLab, or the Jira Cloud site.
	BaseURL     string `json:"base_url,omitempty"`
	TokenSecret string `json:"token_secret,omitempty"`
	// Import files the tracker's open issues in Delta Agent and keeps doing so
	// for new ones.
	Import bool `json:"import"`
	// ImportStatus is where an imported issue lands when the tracker has no
	// finer status than open: triage, backlog or todo.
	ImportStatus IssueStatus `json:"import_status"`
	// Export creates a tracker issue for every issue the human files or
	// accepts from triage after the link was made.
	Export bool `json:"export"`
	// Enabled pauses the sync without forgetting the links.
	Enabled bool `json:"enabled"`
	// Cursor is the newest remote update the last pull saw.
	Cursor *time.Time `json:"cursor,omitempty"`
	// CommentCursor is the newest remote comment update the last pull saw;
	// nil until comments were first pulled.
	CommentCursor *time.Time `json:"comment_cursor,omitempty"`
	LastSyncAt    *time.Time `json:"last_sync_at,omitempty"`
	// LastError is why the last sync failed; empty after a clean one.
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IssueTrackerSync is the outcome of one sync with the tracker.
type IssueTrackerSync struct {
	Imported int `json:"imported"`
	// Updated counts Delta Agent issues the tracker's changes moved.
	Updated int `json:"updated"`
	// Pushed counts issues Delta Agent created or changed in the tracker.
	Pushed int `json:"pushed"`
	// Comments counts tracker comments pulled into Delta Agent; comments posted
	// to the tracker count in Pushed.
	Comments int       `json:"comments"`
	Errors   []string  `json:"errors"`
	At       time.Time `json:"at"`
}

// IssueTrackedFields are the fields Delta Agent sends to an external tracker
// as text an agent could write. Status is not among them: it is an enum, and
// task activity moves it.
var IssueTrackedFields = []string{"title", "description", "labels", "priority"}

// IssueFieldHash is a short digest of one tracked field's value, normalised
// the way the tracker sync compares it (labels ignore case and order). An
// unknown field hashes to "".
func IssueFieldHash(iss *Issue, field string) string {
	var v string
	switch field {
	case "title":
		v = iss.Title
	case "description":
		v = iss.Description
	case "labels":
		labels := make([]string, len(iss.Labels))
		for i, l := range iss.Labels {
			labels[i] = strings.ToLower(l)
		}
		sort.Strings(labels)
		v = strings.Join(labels, "\x00")
	case "priority":
		v = strconv.Itoa(iss.Priority)
	default:
		return ""
	}
	sum := sha256.Sum256([]byte(field + "\x00" + v))
	return hex.EncodeToString(sum[:12])
}

// ActiveHeldFields returns the tracked fields that still hold the value an
// agent set, in IssueTrackedFields order. A field changed since by the
// human or the tracker no longer matches its hash and is free again.
func (iss *Issue) ActiveHeldFields() []string {
	var out []string
	for _, f := range IssueTrackedFields {
		if h, ok := iss.TrackerHeld[f]; ok && h != "" && h == IssueFieldHash(iss, f) {
			out = append(out, f)
		}
	}
	return out
}
