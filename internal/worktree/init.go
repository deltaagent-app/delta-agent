package worktree

import (
	"context"
	"strings"
)

// Author is a commit's name and email.
type Author struct {
	Name  string
	Email string
}

// InitRepository makes dir a git repository on the branch main with every
// file it holds in one commit by author; the commit is empty for a folder
// that is (a new project), so that a worktree has something to start from.
// The commit is Delta Agent's, not the person's: it needs no
// git identity configured, and it skips the signing and the hooks their own
// git config may ask for, which could otherwise prompt or fail.
func InitRepository(ctx context.Context, dir, message string, author Author) error {
	if _, err := git(ctx, dir, "init", "--quiet"); err != nil {
		return err
	}
	// git init -b needs git 2.28; naming HEAD works with any git.
	if _, err := git(ctx, dir, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "add", "--all"); err != nil {
		return err
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + author.Name,
		"GIT_AUTHOR_EMAIL=" + author.Email,
		"GIT_COMMITTER_NAME=" + author.Name,
		"GIT_COMMITTER_EMAIL=" + author.Email,
		"GIT_TERMINAL_PROMPT=0",
	}
	_, err := gitEnv(ctx, dir, env,
		"-c", "commit.gpgsign=false",
		"commit", "--quiet", "--no-verify", "--allow-empty", "-m", strings.TrimSpace(message))
	return err
}
