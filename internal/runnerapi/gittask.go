package runnerapi

import "deltaagent.app/delta-agent/internal/gitguard"

// PathGitTask works on the Git folder a task in the sandbox has of its own
// (gitguard.TaskRepo). PathContainerPrepare makes it.
const PathGitTask = "/v1/git/task"

// FeatureGitTask is announced by a runner that serves PathGitTask and gives a
// run whose recipe says so a Git folder of its own.
const FeatureGitTask = "git-task-1"

// What PathGitTask does.
const (
	// GitTaskTake brings the commits of the task's branch into the
	// repository, GitTaskOffer brings those of the repository to the task.
	GitTaskTake  = "take"
	GitTaskOffer = "offer"
	// GitTaskRelease takes what is left and removes the folder.
	GitTaskRelease = "release"
	// GitTaskList names the tasks that have a folder.
	GitTaskList = "list"
)

// GitTaskRequest names the task, except for GitTaskList. Force removes a
// folder whose commits cannot be taken.
type GitTaskRequest struct {
	Do    string `json:"do"`
	Task  string `json:"task,omitempty"`
	Force bool   `json:"force,omitempty"`
}

// GitTaskResponse is what was taken, or the tasks.
type GitTaskResponse struct {
	Taken *gitguard.Taken `json:"taken,omitempty"`
	Tasks []string        `json:"tasks,omitempty"`
}
