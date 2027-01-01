package runnerapi

// PathGitGuard records the repository of a folder before a separate agent
// user gets access to it, and refuses a folder whose repository is not the
// recorded one. A container's folder is recorded by PathContainerPrepare.
const PathGitGuard = "/v1/git/guard"

// FeatureGitGuard is announced by a runner that serves PathGitGuard. A runner
// without it runs a Delta Agent from before repositories were recorded.
const FeatureGitGuard = "git-guard-1"

// GitGuardRequest names the folder.
type GitGuardRequest struct {
	Dir string `json:"dir"`
}

// GitGuardResponse is the Git folder to share with the agent user, "" when
// the folder is in no repository.
type GitGuardResponse struct {
	CommonDir string `json:"common_dir"`
}
