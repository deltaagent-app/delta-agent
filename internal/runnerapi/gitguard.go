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

// PathGitLook says what the Git a person runs on the runner would meet in the
// repository of a folder an isolated agent works in (gitguard.Store.Look).
const PathGitLook = "/v1/git/look"

// FeatureGitLook is announced by a runner that serves PathGitLook. Runs on a
// runner without it are not looked at.
const FeatureGitLook = "git-look-1"

// GitLookRequest names a run and the folder it works in. Start says that its
// container is about to start, which records what is mounted read-only; End
// that the run is over, which drops that record.
type GitLookRequest struct {
	RunID string `json:"run_id"`
	Dir   string `json:"dir"`
	Start bool   `json:"start,omitempty"`
	End   bool   `json:"end,omitempty"`
}

// GitLookResponse is a gitguard.Look; empty for a start.
type GitLookResponse struct {
	Replaced []string `json:"replaced,omitempty"`
	Programs []string `json:"programs,omitempty"`
	Moved    bool     `json:"moved,omitempty"`
}
