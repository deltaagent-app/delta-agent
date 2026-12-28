package model

import "time"

// MergeFollow is what follows from the pull or merge request of a task that a
// person merged on its Git host: the merge itself, a person's choice to keep
// the task open after it, and what keeps Delta Agent from marking the task done
// (Project.CloseMergedTasks).
type MergeFollow struct {
	// KeepOpen is a person's choice: the task stays open after its merge.
	KeepOpen bool `json:"keep_open,omitempty"`
	// Merge is the merge Delta Agent noticed, nil for none.
	Merge *TaskMerge `json:"merge,omitempty"`
	// Held is the condition that is not met (the MergeHeld constants), "" for
	// none, and What names what it is about: a number of criteria.
	Held string `json:"held,omitempty"`
	What string `json:"what,omitempty"`
}

// KeptOpen reports whether a person keeps the task open after its merge.
func (f *MergeFollow) KeptOpen() bool { return f != nil && f.KeepOpen }

// TaskMerge is a merged request as its Git host reported it.
type TaskMerge struct {
	URL      string `json:"url"`
	Provider string `json:"provider,omitempty"`
	Number   int    `json:"number,omitempty"`
	// Branch went into Target. Commit is the last commit of the request at
	// the time of the merge, not the commit the merge made.
	Branch   string    `json:"branch,omitempty"`
	Target   string    `json:"target,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	MergedAt time.Time `json:"merged_at"`
}

// The conditions of marking a task done after its merge, by what is wrong when
// one is not met. The panel words each one, and msgMergeHeld the same.
const (
	// MergeHeldHost: the Git host did not say what became of the request.
	MergeHeldHost = "host_unreadable"
	// MergeHeldUnsupported: the host does not say which commit was merged, as
	// Azure DevOps and a runner of an older build.
	MergeHeldUnsupported = "unsupported"
	// MergeHeldRequest: the request is of another branch or repository.
	MergeHeldRequest = "other_request"
	// MergeHeldCommit: the task's last commit is not in the merged request.
	MergeHeldCommit = "later_commit"
	// MergeHeldUncommitted: something in the task's folder is not committed.
	MergeHeldUncommitted = "uncommitted"
	// MergeHeldWorktree: the task has no folder and branch of its own.
	MergeHeldWorktree = "no_worktree"
	// MergeHeldWorking: its turn is not over, or its agent is out of reach.
	MergeHeldWorking = "working"
	// MergeHeldSecret: it waits for an answer about a secret.
	MergeHeldSecret = "secret_request"
	// MergeHeldSubtasks: a subtask has not ended.
	MergeHeldSubtasks = "subtasks"
	// MergeHeldRubric: a criterion is not confirmed by a person since the
	// turn settled.
	MergeHeldRubric = "rubric"
	// MergeHeldUnreadable: the task's folder, branch or records could not be
	// read.
	MergeHeldUnreadable = "unreadable"
)

// MergedTasks is GET /api/projects/{id}/merged-tasks: what switching
// Project.CloseMergedTasks on would do to the tasks in review now, when it
// includes them.
type MergedTasks struct {
	// Tasks would be marked done.
	Tasks []MergedTask `json:"tasks"`
	// Held counts tasks whose request is merged and that would stay open for
	// another reason, and Unread those whose request could not be read.
	Held   int `json:"held"`
	Unread int `json:"unread"`
}

// MergedTask is one task whose request is merged.
type MergedTask struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Merge TaskMerge `json:"merge"`
}
