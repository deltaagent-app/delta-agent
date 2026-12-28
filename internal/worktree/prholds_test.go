//go:build unix

package worktree

import (
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

const heldMR = "https://gitlab.com/acme/shop/-/merge_requests/12"

func TestRequestHoldsOnGitLab(t *testing.T) {
	commits := [2]string{"*merge_requests/12/commits*", `[{"id":"bbb2"},{"id":"aaa1"}]`}
	cases := []struct {
		name, commit, versions string
		want                   bool
	}{
		{"a commit of the request", "aaa1", `[]`, true},
		{"rebased on the host", "old9", `[{"id":3,"head_commit_sha":"bbb2","patch_id_sha":"p1"},{"id":2,"head_commit_sha":"old9","patch_id_sha":"p1"}]`, true},
		{"rebased with another change", "old9", `[{"id":3,"head_commit_sha":"bbb2","patch_id_sha":"p2"},{"id":2,"head_commit_sha":"old9","patch_id_sha":"p1"}]`, false},
		{"versions without a patch id", "old9", `[{"id":3,"head_commit_sha":"bbb2"},{"id":2,"head_commit_sha":"old9"}]`, false},
		{"never pushed", "new5", `[{"id":3,"head_commit_sha":"bbb2","patch_id_sha":"p1"}]`, false},
		{"no versions", "new5", `[]`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubStatusCLI(t, "glab", [][2]string{commits, {"*merge_requests/12/versions*", c.versions}})
			got, err := RequestHolds(t.Context(), heldMR, c.commit, "")
			if err != nil || got != c.want {
				t.Fatalf("%v, %v, want %v", got, err, c.want)
			}
		})
	}
}

func TestRequestHoldsOnGitHub(t *testing.T) {
	stubStatusCLI(t, "gh", [][2]string{{"*repos/acme/shop/pulls/4/commits*", `[{"sha":"aaa1"},{"sha":"bbb2"}]`}})
	for commit, want := range map[string]bool{"aaa1": true, "new5": false} {
		if got, err := RequestHolds(t.Context(), "https://github.com/acme/shop/pull/4", commit, ""); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", commit, got, err, want)
		}
	}
}

func TestRequestHoldsNeedsAnAnswer(t *testing.T) {
	stubStatusCLI(t, "glab", nil)
	if got, err := RequestHolds(t.Context(), heldMR, "aaa1", ""); got || err == nil {
		t.Errorf("a host that fails: %v, %v", got, err)
	}
	if got, err := RequestHolds(t.Context(), "https://dev.azure.com/acme/Shop/_git/api/pullrequest/9", "aaa1", ""); got || !errors.Is(err, ErrRequestURL) {
		t.Errorf("Azure DevOps: %v, %v", got, err)
	}
}

// What a merge is judged by: the head, the source repository and the time,
// from the GraphQL reply, from REST when that fails, and from GitHub.
func TestRequestStatusSaysWhatWasMerged(t *testing.T) {
	check := func(t *testing.T, url string) {
		t.Helper()
		st, err := RequestStatus(t.Context(), url, "")
		if err != nil {
			t.Fatal(err)
		}
		if st.State != model.PullRequestMerged || st.HeadCommit != "abc123" || st.SourceRepo != "acme/shop" ||
			st.MergedAt == nil || st.MergedAt.UTC().Format("2006-01-02 15:04") != "2026-07-02 10:30" {
			t.Errorf("%+v", st)
		}
	}
	t.Run("gitlab", func(t *testing.T) {
		stubStatusCLI(t, "glab", [][2]string{{"*graphql*", `{"data":{"project":{"mergeRequests":{"nodes":[{"iid":"12","state":"merged",
			"mergedAt":"2026-07-02T10:30:00Z","diffHeadSha":"abc123","sourceBranch":"fix","targetBranch":"main","sourceProject":{"fullPath":"acme/shop"}}]}}}}`}})
		check(t, heldMR)
	})
	t.Run("gitlab rest", func(t *testing.T) {
		stubStatusCLI(t, "glab", [][2]string{
			{"*graphql*", `{"errors":[{"message":"no such field"}]}`},
			{"*approvals*", `{}`}, {"*discussions*", `[]`}, {"*reviewers*", `[]`},
			{"*merge_requests/12*", `{"iid":12,"state":"merged","merged_at":"2026-07-02T10:30:00Z","sha":"abc123","source_project_id":5,"target_project_id":5}`}})
		check(t, heldMR)
	})
	t.Run("github", func(t *testing.T) {
		stubStatusCLI(t, "gh", [][2]string{{"*graphql*", `{"data":{"r0":{"p4":{"number":4,"state":"MERGED","mergedAt":"2026-07-02T10:30:00Z",
			"headRefOid":"abc123","headRefName":"fix","baseRefName":"main","headRepository":{"nameWithOwner":"acme/shop"}}}}}`}})
		check(t, "https://github.com/acme/shop/pull/4")
	})
}
