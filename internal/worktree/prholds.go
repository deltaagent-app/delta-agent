package worktree

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// RepoPath is the full path of the repository a request is made to.
func (r RequestRef) RepoPath() string {
	if r.Provider == ProviderGitHub {
		return r.Owner + "/" + r.Repo
	}
	return r.Path
}

// requestPages caps how many pages of 100 commits or versions are read.
const requestPages = 10

// RequestHolds reports whether the pull or merge request at rawURL holds
// commit, for one whose last commit is another: somebody added commits to it
// on the host, or rebased it there. A rebase gives every commit a new id, so
// GitLab's own record of its versions decides: commit was the last one of a
// version with exactly the same patch as the last version. Anything else is
// no. It never writes anything.
func RequestHolds(ctx context.Context, rawURL, commit, dir string) (bool, error) {
	ref, err := ParseRequestURL(rawURL)
	if err != nil {
		return false, err
	}
	if ref.Provider != ProviderGitLab && ref.Provider != ProviderGitHub {
		return false, fmt.Errorf("%w: the commits of a request on %s", ErrRequestURL, ref.Provider.Label())
	}
	cli, err := exec.LookPath(ref.Provider.CLI())
	if err != nil {
		missing, _ := providerErrors(ref.Provider)
		return false, fmt.Errorf("%w: install the %s CLI and run %s auth login", missing, ref.Provider.Label(), ref.Provider.CLI())
	}
	type listed struct {
		ID   any    `json:"id"`  // of a GitLab commit; a version has a number
		SHA  string `json:"sha"` // of a GitHub commit
		Head string `json:"head_commit_sha"`
		// Patch is GitLab's git patch-id of a version, the same after a rebase.
		Patch string `json:"patch_id_sha"`
	}
	list := func(what, path string) ([]listed, error) {
		var out []listed
		for page := 1; page <= requestPages; page++ {
			var batch []listed
			if err := statusJSON(ctx, ref.Provider, cli, dir, ref.Provider.CLI()+" api "+what, &batch,
				"api", "--hostname="+ref.Host, path+"?per_page=100&page="+strconv.Itoa(page)); err != nil {
				return nil, err
			}
			out = append(out, batch...)
			if len(batch) < 100 {
				break
			}
		}
		return out, nil
	}
	base := "projects/" + url.PathEscape(ref.Path) + "/merge_requests/" + strconv.Itoa(ref.Number)
	if ref.Provider == ProviderGitHub {
		base = "repos/" + url.PathEscape(ref.Owner) + "/" + url.PathEscape(ref.Repo) + "/pulls/" + strconv.Itoa(ref.Number)
	}
	commits, err := list("commits", base+"/commits")
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(commits, func(c listed) bool { return c.ID == commit || c.SHA == commit }) {
		return true, nil
	}
	if ref.Provider == ProviderGitHub {
		return false, nil
	}
	versions, err := list("versions", base+"/versions") // the newest first
	if err != nil || len(versions) == 0 || strings.TrimSpace(versions[0].Patch) == "" {
		return false, err
	}
	return slices.ContainsFunc(versions, func(v listed) bool {
		return v.Head == commit && v.Patch == versions[0].Patch
	}), nil
}
