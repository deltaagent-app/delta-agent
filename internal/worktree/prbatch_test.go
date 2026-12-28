package worktree

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func countCalls(t *testing.T, callsDir string) int {
	t.Helper()
	return strings.Count("\n"+readCalls(t, callsDir), "\n--\n")
}

// One gh call reads a host's requests across repositories. gh exits 1 when
// any of them has an error; the others still count.
func TestRequestStatusesGitHubSharesOneCall(t *testing.T) {
	callsDir := stubStatusCLI(t, "gh", [][2]string{{"api\\ graphql*", `{"data":{
	  "r0":{"p9":{"title":"Add the cart","state":"OPEN"},"p10":null,"p11":{"title":"No checks","state":"OPEN","commits":null}},
	  "r1":{"p9":{"title":"Fix the till","state":"MERGED"}},"r2":null},
	  "errors":[{"message":"Could not resolve to a PullRequest with the number of 10.","path":["r0","p10"]},
	    {"message":"Resource not accessible by personal access token","path":["r0","p11","commits"]},
	    {"message":"Could not resolve to a Repository","path":["r2"]}]}`}})
	res := RequestStatuses(context.Background(), []string{
		"https://github.com/acme/shop/pull/9",
		"https://github.com/acme/till/pull/9",
		"https://github.com/acme/shop/pull/10",
		"https://example.com/nothing",
		"https://github.com/acme/shop/pull/11",
		"https://github.com/acme/gone/pull/1",
	}, "")
	if res[0].Err != nil || res[0].Status.Title != "Add the cart" || res[0].Status.Number != 9 ||
		res[1].Err != nil || res[1].Status.Title != "Fix the till" || res[1].Status.State != model.PullRequestMerged ||
		res[1].Status.URL != "https://github.com/acme/till/pull/9" {
		t.Fatalf("read = %+v, %+v", res[0], res[1])
	}
	for i, want := range map[int]string{2: "number of 10", 3: "not a pull or merge request", 4: "not accessible", 5: "resolve to a Repository"} {
		if res[i].Err == nil || !strings.Contains(res[i].Err.Error(), want) {
			t.Errorf("result %d = %+v, want an error with %q", i, res[i], want)
		}
	}
	if n := countCalls(t, callsDir); n != 1 {
		t.Fatalf("%d gh calls, want 1:\n%s", n, readCalls(t, callsDir))
	}
}

func TestRequestStatusesGitHubSplitsAndRetries(t *testing.T) {
	urls := make([]string, RequestBatchSize+1)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://github.com/acme/shop/pull/%d", i+1)
	}
	run := func(stderr string) (int, []StatusResult) {
		callsDir := stubStatusCLI(t, "gh", nil)
		t.Setenv("STUB_EXIT", "1")
		t.Setenv("STUB_STDERR", stderr)
		res := RequestStatuses(context.Background(), urls, "")
		return countCalls(t, callsDir), res
	}
	// A rate limit fails each batch at once, without a call per request.
	n, res := run("gh: API rate limit exceeded for user ID 1.")
	if n != 2 || !errors.Is(res[RequestBatchSize].Err, ErrRequestStatus) {
		t.Fatalf("rate limited: %d calls, %v", n, res[RequestBatchSize].Err)
	}
	// A query that timed out is read once more in smaller batches.
	if n, _ = run("gh: HTTP 502"); n != 2+RequestBatchSize/githubRetrySize {
		t.Fatalf("timed out: %d calls", n)
	}
}

const gitlabGraphQL = `{"data":{"project":{"mergeRequests":{"nodes":[
  {"iid":"13","title":"Fix the till","state":"merged","detailedMergeStatus":"NOT_OPEN","approvalsLeft":0,
   "resolvableDiscussionsCount":0,"resolvedDiscussionsCount":0,"headPipeline":null,"reviewers":{"nodes":[]},"approvedBy":{"nodes":[]}},
  {"iid":"12","title":"Draft: Add the cart","state":"opened","draft":true,"author":{"username":"ada"},
   "sourceBranch":"platform/cart","targetBranch":"main","userNotesCount":4,"detailedMergeStatus":"UNCHECKED","conflicts":true,
   "updatedAt":"2026-11-20T10:00:00Z","approvalsLeft":1,"resolvableDiscussionsCount":3,"resolvedDiscussionsCount":1,
   "headPipeline":{"status":"RUNNING","path":"/acme/shop/-/pipelines/77"},
   "reviewers":{"nodes":[{"username":"ana","mergeRequestInteraction":{"reviewState":"REQUESTED_CHANGES"}},{"username":"bo","mergeRequestInteraction":null}]},
   "approvedBy":{"nodes":[{"username":"cy"}]}}]}}}}`

func TestRequestStatusesGitLabSharesOneCall(t *testing.T) {
	callsDir := stubStatusCLI(t, "glab", [][2]string{
		// Community Edition has no approvalsLeft: asked again without it.
		{"*approvalsLeft*", `{"errors":[{"message":"Field 'approvalsLeft' doesn't exist on type 'MergeRequest'"}]}`},
		{"api\\ graphql*", gitlabGraphQL},
	})
	const base = "https://gitlab.example.com/acme/shop/-/merge_requests/"
	res := RequestStatuses(context.Background(), []string{base + "12", base + "13", base + "14"}, "")
	st := res[0].Status
	if res[0].Err != nil || st.Number != 12 || st.State != model.PullRequestOpen || !st.Draft || st.Author != "ada" ||
		!st.Conflicts || !st.Blocked || st.Comments != 4 || *st.Unresolved != 2 || st.CI != model.CIPending ||
		st.CIURL != "https://gitlab.example.com/acme/shop/-/pipelines/77" || st.Review != model.ReviewChangesRequested ||
		st.UpdatedAt == nil {
		t.Fatalf("!12 = %+v, %v", st, res[0].Err)
	}
	want := []model.PullRequestReviewer{{Name: "ana", State: "changes_requested"}, {Name: "bo", State: "pending"},
		{Name: "cy", State: "approved"}}
	if len(st.Reviewers) != 3 || st.Reviewers[0] != want[0] || st.Reviewers[1] != want[1] || st.Reviewers[2] != want[2] {
		t.Fatalf("reviewers = %+v, want %+v", st.Reviewers, want)
	}
	if res[1].Err != nil || res[1].Status.State != model.PullRequestMerged || res[1].Status.CI != model.CINone {
		t.Fatalf("!13 = %+v", res[1])
	}
	if res[2].Err == nil || !strings.Contains(res[2].Err.Error(), "no merge request !14") {
		t.Fatalf("!14 = %+v", res[2])
	}
	if n := countCalls(t, callsDir); n != 2 {
		t.Fatalf("%d glab calls, want 2", n)
	}
}

// gitlab.com refuses a query over its limit, which it reckons from the count
// the query asks for. Such a query is split, and REST, with four calls or more
// for each request, is left for the last.
func TestRequestStatusesGitLabStaysWithinItsLimits(t *testing.T) {
	const base = "https://gitlab.example.com/acme/shop/-/merge_requests/"
	tooComplex := `{"errors":[{"message":"Query has complexity of 265, which exceeds max complexity of 250"}]}`
	urls := []string{base + "12", base + "13"}

	callsDir := stubStatusCLI(t, "glab", [][2]string{
		{"*iids*first:\\ 100\\)*", tooComplex},
		{"api\\ graphql*", gitlabGraphQL},
	})
	for i, r := range RequestStatuses(context.Background(), urls, "") {
		if r.Err != nil {
			t.Errorf("request %d: %v", i, r.Err)
		}
	}
	if n := countCalls(t, callsDir); n != 1 {
		t.Fatalf("%d glab calls, want 1:\n%s", n, readCalls(t, callsDir))
	}

	callsDir = stubStatusCLI(t, "glab", [][2]string{
		{"*iids*first:\\ 2\\)*", tooComplex},
		{"api\\ graphql*", gitlabGraphQL},
	})
	if res := RequestStatuses(context.Background(), urls, ""); res[0].Err != nil || res[1].Err != nil ||
		res[0].Status.Number != 12 || res[1].Status.State != model.PullRequestMerged {
		t.Fatalf("split = %+v", res)
	}
	if n := countCalls(t, callsDir); n != 3 {
		t.Fatalf("%d glab calls, want 3", n)
	}

	// Asked too often: the rest is not asked either.
	callsDir = stubStatusCLI(t, "glab", [][2]string{{"api\\ graphql*", `{"errors":[{"message":"Field 'conflicts' doesn't exist"}]}`}})
	t.Setenv("STUB_UNKNOWN", "glab: HTTP 429")
	if res := RequestStatuses(context.Background(), urls, ""); res[0].Err == nil || res[1].Err == nil {
		t.Fatalf("asked too often = %+v", res)
	}
	if n := countCalls(t, callsDir); n != 2 {
		t.Fatalf("%d glab calls, want 2:\n%s", n, readCalls(t, callsDir))
	}
}

func TestRequestGroup(t *testing.T) {
	same := func(a, b string) bool { return RequestGroup(a) == RequestGroup(b) }
	if !same("https://github.com/a/b/pull/1", "https://github.com/c/d/pull/2") ||
		same("https://github.com/a/b/pull/1", "https://github.acme.internal/a/b/pull/1") ||
		same("https://gitlab.com/a/b/-/merge_requests/1", "https://gitlab.com/a/c/-/merge_requests/1") {
		t.Fatal("GitHub groups by host, GitLab by project")
	}
	for _, alone := range []string{"https://dev.azure.com/o/p/_git/r/pullrequest/1", "https://example.com/x"} {
		if g := RequestGroup(alone); g != "" {
			t.Errorf("RequestGroup(%s) = %q, want none", alone, g)
		}
	}
}
