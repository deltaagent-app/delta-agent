package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestParseRequestURL(t *testing.T) {
	cases := []struct {
		url      string
		provider Provider
		number   int
		host     string
		want     string // owner/repo, GitLab path, or Azure org|project|repo
	}{
		{"https://github.com/acme/shop/pull/42", ProviderGitHub, 42, "github.com", "acme/shop"},
		{"https://github.acme.internal/acme/shop/pull/7/files", ProviderGitHub, 7, "github.acme.internal", "acme/shop"},
		{"https://gitlab.com/acme/shop/-/merge_requests/12", ProviderGitLab, 12, "gitlab.com", "acme/shop"},
		{"https://git.acme.internal:8443/a/b/c/-/merge_requests/3/diffs", ProviderGitLab, 3, "git.acme.internal", "a/b/c"},
		{"https://dev.azure.com/acme/My%20Project/_git/shop/pullrequest/3147", ProviderAzureDevOps, 3147,
			"dev.azure.com", "https://dev.azure.com/acme|My Project|shop"},
		{"https://acme.visualstudio.com/Shop/_git/api/pullrequest/9", ProviderAzureDevOps, 9,
			"acme.visualstudio.com", "https://acme.visualstudio.com|Shop|api"},
		{"https://tfs.acme.internal/tfs/Main/Shop/_git/api/pullrequest/5?_a=files", ProviderAzureDevOps, 5,
			"tfs.acme.internal", "https://tfs.acme.internal/tfs/Main|Shop|api"},
	}
	for _, c := range cases {
		ref, err := ParseRequestURL(c.url)
		if err != nil {
			t.Fatalf("ParseRequestURL(%s): %v", c.url, err)
		}
		got := ref.Owner + "/" + ref.Repo
		switch ref.Provider {
		case ProviderGitLab:
			got = ref.Path
		case ProviderAzureDevOps:
			got = ref.azure.Org + "|" + ref.azure.Project + "|" + ref.azure.Repo
		}
		if ref.Provider != c.provider || ref.Number != c.number || ref.Host != c.host || got != c.want {
			t.Errorf("ParseRequestURL(%s) = %s #%d on %s (%s), want %s #%d on %s (%s)",
				c.url, ref.Provider, ref.Number, ref.Host, got, c.provider, c.number, c.host, c.want)
		}
	}
	for _, bad := range []string{
		"", "not a url", "file:///tmp/pull/1", "https://github.com/acme/shop",
		"https://github.com/acme/shop/pull/0", "https://github.com/acme/shop/pull/x",
		"https://gitlab.com/-/merge_requests/4", "https://example.com/acme/shop/issues/3",
		"https://dev.azure.com/acme/%40secrets/_git/shop/pullrequest/1",
	} {
		if _, err := ParseRequestURL(bad); !errors.Is(err, ErrRequestURL) {
			t.Errorf("ParseRequestURL(%q) = %v, want ErrRequestURL", bad, err)
		}
	}
}

// stubStatusCLI puts a fake CLI first on PATH. Each route is a shell case
// pattern matched against all arguments joined by spaces, and the reply it
// prints on standard output. Arguments are logged one per line, each call
// ended by "--". With STUB_EXIT and STUB_STDERR set, every call fails so, and
// with STUB_UNKNOWN one that no route matches prints that.
func stubStatusCLI(t *testing.T, name string, routes [][2]string) (callsDir string) {
	t.Helper()
	dir := t.TempDir()
	// Each call logs its arguments to a file of its own: az's calls run in
	// parallel, and one shared log would interleave their lines.
	callsDir = filepath.Join(dir, "calls")
	if err := os.Mkdir(callsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nlog=\"" + callsDir + "/$$\"\n")
	b.WriteString("for arg in \"$@\"; do printf '%s\\n' \"$arg\" >> \"$log\"; done\n")
	b.WriteString("printf -- '--\\n' >> \"$log\"\n")
	b.WriteString("if [ -n \"$STUB_EXIT\" ]; then printf '%s\\n' \"$STUB_STDERR\" >&2; exit \"$STUB_EXIT\"; fi\n")
	b.WriteString("case \"$*\" in\n")
	for i, r := range routes {
		reply := filepath.Join(dir, "reply"+string(rune('a'+i))+".json")
		if err := os.WriteFile(reply, []byte(r[1]), 0o644); err != nil {
			t.Fatal(err)
		}
		b.WriteString("  " + r[0] + ") cat \"" + reply + "\"; exit 0 ;;\n")
	}
	b.WriteString("esac\necho \"${STUB_UNKNOWN:-unexpected " + name + " call: $*}\" >&2\nexit 2\n")
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return callsDir
}

// readCalls joins the calls a stub logged, one call's arguments after another.
func readCalls(t *testing.T, callsDir string) string {
	t.Helper()
	files, err := os.ReadDir(callsDir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(callsDir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

const githubReply = `{"data":{"r0":{"p9":{
  "title":"Add the cart","state":"OPEN","isDraft":false,"updatedAt":"2026-11-20T10:00:00Z",
  "mergeable":"CONFLICTING","headRefName":"platform/cart","baseRefName":"main","reviewDecision":"REVIEW_REQUIRED",
  "author":{"login":"ada"},
  "reviewRequests":{"nodes":[{"requestedReviewer":{"login":"ana"}},{"requestedReviewer":{"name":"backend"}},{"requestedReviewer":{}}]},
  "latestReviews":{"nodes":[{"state":"COMMENTED","author":{"login":"bo"}},{"state":"APPROVED","author":{"login":"ana"}},{"state":"PENDING","author":{"login":"cy"}}]},
  "comments":{"totalCount":2},
  "reviewThreads":{"nodes":[{"isResolved":true,"comments":{"totalCount":3}},{"isResolved":false,"comments":{"totalCount":1}}]},
  "commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE"}}}]}
}}}}`

func TestRequestStatusGitHub(t *testing.T) {
	callsDir := stubStatusCLI(t, "gh", [][2]string{{"api\\ graphql*", githubReply}})
	st, err := RequestStatus(context.Background(), "https://github.acme.internal/acme/shop/pull/9", t.TempDir())
	if err != nil {
		t.Fatalf("RequestStatus: %v", err)
	}
	if st.URL != "https://github.acme.internal/acme/shop/pull/9" || st.Provider != "github" || st.Number != 9 ||
		st.Title != "Add the cart" || st.State != model.PullRequestOpen || st.Author != "ada" ||
		st.SourceBranch != "platform/cart" || st.TargetBranch != "main" || !st.Conflicts || st.UpdatedAt == nil {
		t.Fatalf("status = %+v", st)
	}
	// ana was asked again after approving, so she is pending; backend is a
	// team; cy's own pending review is a draft nobody else sees.
	want := []model.PullRequestReviewer{{Name: "ana", State: "pending"}, {Name: "backend", State: "pending"},
		{Name: "bo", State: "commented"}}
	if len(st.Reviewers) != len(want) {
		t.Fatalf("reviewers = %+v, want %+v", st.Reviewers, want)
	}
	for i := range want {
		if st.Reviewers[i] != want[i] {
			t.Fatalf("reviewers = %+v, want %+v", st.Reviewers, want)
		}
	}
	if st.Review != model.ReviewRequired || st.Comments != 6 || st.Unresolved == nil || *st.Unresolved != 1 ||
		st.CI != model.CIFailure {
		t.Fatalf("review %s, comments %d, unresolved %v, ci %s", st.Review, st.Comments, st.Unresolved, st.CI)
	}
	calls := readCalls(t, callsDir)
	for _, arg := range []string{"--hostname=github.acme.internal", "--raw-field=o0=acme",
		"--raw-field=n0=shop"} {
		if !strings.Contains(calls, "\n"+arg+"\n") {
			t.Fatalf("gh calls lack %s:\n%s", arg, calls)
		}
	}
}

func TestGitHubSummaryWithoutRequiredReviews(t *testing.T) {
	pr := &ghPullRequest{State: "MERGED"}
	if st := githubSummary(pr); st.State != model.PullRequestMerged || st.Review != model.ReviewNone ||
		st.CI != model.CINone || *st.Unresolved != 0 {
		t.Fatalf("bare merged = %+v", st)
	}
	pr = &ghPullRequest{State: "OPEN"}
	pr.LatestReviews.Nodes = append(pr.LatestReviews.Nodes, struct {
		State  string   `json:"state"`
		Author *ghLogin `json:"author"`
	}{"APPROVED", &ghLogin{Login: "ana"}})
	if st := githubSummary(pr); st.Review != model.ReviewApproved {
		t.Fatalf("approved without a required review = %s", st.Review)
	}
	pr.LatestReviews.Nodes = append(pr.LatestReviews.Nodes, struct {
		State  string   `json:"state"`
		Author *ghLogin `json:"author"`
	}{"CHANGES_REQUESTED", &ghLogin{Login: "bo"}})
	if st := githubSummary(pr); st.Review != model.ReviewChangesRequested {
		t.Fatalf("changes requested = %s", st.Review)
	}
}

const gitlabMR = `{"iid":12,"title":"Draft: Add the cart","state":"opened","draft":true,
  "author":{"username":"ada"},"source_branch":"platform/cart","target_branch":"main","user_notes_count":4,
  "head_pipeline":{"status":"running","web_url":"https://gitlab.com/acme/shop/-/pipelines/77"},
  "reviewers":[{"username":"ana"},{"username":"bo"}],"detailed_merge_status":"not_approved",
  "has_conflicts":false,"updated_at":"2026-11-20T10:00:00.000Z"}`

const gitlabApprovals = `{"approvals_left":1,"approved_by":[{"user":{"username":"ana"}},{"user":{"username":"cy"}}]}`

const gitlabDiscussions = `[
  {"notes":[{"system":true,"resolvable":false,"resolved":false}]},
  {"notes":[{"system":false,"resolvable":true,"resolved":true},{"system":false,"resolvable":true,"resolved":true}]},
  {"notes":[{"system":false,"resolvable":true,"resolved":false}]},
  {"notes":[{"system":false,"resolvable":false,"resolved":false}]}
]`

// gitlabReviewers is what gitlab.com's /reviewers returns: the reviewer's
// own state, which the merge request's reviewers list leaves out.
const gitlabReviewers = `[{"user":{"username":"ana"},"state":"approved"},{"user":{"username":"bo"},"state":"unreviewed"}]`

const gitlabNoSchema = `{"errors":[{"message":"Field 'mergeRequests' doesn't exist on type 'Project'"}]}`

func TestRequestStatusGitLab(t *testing.T) {
	callsDir := stubStatusCLI(t, "glab", [][2]string{
		// A server whose schema lacks what the GraphQL read asks for.
		{"api\\ graphql*", gitlabNoSchema},
		{"*/approvals", gitlabApprovals},
		{"*/reviewers", gitlabReviewers},
		{"*/discussions?per_page=100*page=1", gitlabDiscussions},
		{"*/merge_requests/12", gitlabMR},
	})
	st, err := RequestStatus(context.Background(), "https://gitlab.com/acme/shop/-/merge_requests/12", "")
	if err != nil {
		t.Fatalf("RequestStatus: %v", err)
	}
	if st.Provider != "gitlab" || st.Number != 12 || st.State != model.PullRequestOpen || !st.Draft ||
		st.Author != "ada" || st.Comments != 4 || st.Unresolved == nil || *st.Unresolved != 1 ||
		st.CI != model.CIPending || st.CIURL != "https://gitlab.com/acme/shop/-/pipelines/77" ||
		st.Review != model.ReviewRequired {
		t.Fatalf("status = %+v", st)
	}
	want := []model.PullRequestReviewer{{Name: "ana", State: "approved"}, {Name: "bo", State: "pending"},
		{Name: "cy", State: "approved"}}
	if len(st.Reviewers) != 3 || st.Reviewers[0] != want[0] || st.Reviewers[1] != want[1] || st.Reviewers[2] != want[2] {
		t.Fatalf("reviewers = %+v, want %+v", st.Reviewers, want)
	}
	calls := readCalls(t, callsDir)
	if !strings.Contains(calls, "api\n--hostname=gitlab.com\nprojects/acme%2Fshop/merge_requests/12\n--\n") {
		t.Fatalf("glab calls:\n%s", calls)
	}
}

func TestGitLabSummaryReviewAndPipeline(t *testing.T) {
	mr := &glMergeRequest{State: "merged", Pipeline: &glPipeline{Status: "success"}}
	approvals := &glApprovals{}
	approvals.ApprovedBy = append(approvals.ApprovedBy, struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}{})
	approvals.ApprovedBy[0].User.Username = "ana"
	if st := gitlabSummary(mr, approvals, nil, 0); st.State != model.PullRequestMerged ||
		st.Review != model.ReviewApproved || st.CI != model.CISuccess {
		t.Fatalf("merged = %+v", st)
	}
	mr = &glMergeRequest{State: "opened", DetailedMergeStatus: "requested_changes",
		HeadPipeline: &glPipeline{Status: "canceled"}}
	if st := gitlabSummary(mr, &glApprovals{}, nil, 0); st.Review != model.ReviewChangesRequested || st.CI != model.CIFailure {
		t.Fatalf("changes = %+v", st)
	}
	if st := gitlabSummary(&glMergeRequest{State: "closed"}, &glApprovals{}, nil, 0); st.State != model.PullRequestClosed ||
		st.Review != model.ReviewNone || st.CI != model.CINone {
		t.Fatalf("closed = %+v", st)
	}
}

// A merge request is blocked when somebody has to act on it, not while GitLab
// still looks or a pipeline runs.
func TestGitLabSummaryBlocked(t *testing.T) {
	for status, want := range map[string]bool{
		"blocked_status": true, "ci_must_pass": true, "discussions_not_resolved": true, "not_approved": true, "requested_changes": true,
		"need_rebase": true, "conflict": true, "mergeable": false, "ci_still_running": false, "checking": false, "unchecked": false,
		"draft_status": false, "": false,
	} {
		if st := gitlabSummary(&glMergeRequest{State: "opened", DetailedMergeStatus: status}, &glApprovals{}, nil, 0); st.Blocked != want {
			t.Errorf("%s: blocked = %t", status, st.Blocked)
		}
	}
	if st := gitlabSummary(&glMergeRequest{State: "opened", HasConflicts: true}, &glApprovals{}, nil, 0); !st.Blocked {
		t.Error("conflicts do not block")
	}
	for _, state := range []string{"merged", "closed"} {
		if st := gitlabSummary(&glMergeRequest{State: state, DetailedMergeStatus: "not_approved"}, &glApprovals{}, nil, 0); st.Blocked {
			t.Errorf("a %s request is blocked", state)
		}
	}
}

// On gitlab.com detailed_merge_status is mostly "unchecked", even on a
// merge request whose reviewer asked for changes; only the reviewer's own
// state says so (gitlab-org/gitlab!275096 read live, 2026-11-26).
func TestGitLabSummaryReviewerStates(t *testing.T) {
	mr := &glMergeRequest{State: "opened", DetailedMergeStatus: "unchecked",
		HeadPipeline: &glPipeline{Status: "success"}}
	var reviewers []glReviewer
	if err := json.Unmarshal([]byte(`[{"user":{"username":"ana"},"state":"requested_changes"},
		{"user":{"username":"bo"},"state":"reviewed"},{"user":{"username":"cy"},"state":"unapproved"}]`), &reviewers); err != nil {
		t.Fatal(err)
	}
	st := gitlabSummary(mr, &glApprovals{ApprovalsLeft: 1}, reviewers, 0)
	if st.Review != model.ReviewChangesRequested {
		t.Fatalf("review = %s, want changes_requested", st.Review)
	}
	want := []model.PullRequestReviewer{{Name: "ana", State: model.ReviewerChangesRequested},
		{Name: "bo", State: model.ReviewerCommented}, {Name: "cy", State: model.ReviewerPending}}
	if len(st.Reviewers) != 3 || st.Reviewers[0] != want[0] || st.Reviewers[1] != want[1] || st.Reviewers[2] != want[2] {
		t.Fatalf("reviewers = %+v, want %+v", st.Reviewers, want)
	}
	// Waiting for review: an approval rule still unmet, nobody objecting.
	if err := json.Unmarshal([]byte(`[{"user":{"username":"ana"},"state":"unreviewed"}]`), &reviewers); err != nil {
		t.Fatal(err)
	}
	if st := gitlabSummary(mr, &glApprovals{ApprovalsLeft: 2}, reviewers, 0); st.Review != model.ReviewRequired {
		t.Fatalf("waiting = %s", st.Review)
	}
	// Approved: the rule is met though another reviewer has not looked yet.
	if err := json.Unmarshal([]byte(`[{"user":{"username":"ana"},"state":"approved"},{"user":{"username":"bo"},"state":"unreviewed"}]`), &reviewers); err != nil {
		t.Fatal(err)
	}
	approvals := &glApprovals{}
	if err := json.Unmarshal([]byte(`{"approvals_left":0,"approved_by":[{"user":{"username":"ana"}}]}`), approvals); err != nil {
		t.Fatal(err)
	}
	if st := gitlabSummary(mr, approvals, reviewers, 0); st.Review != model.ReviewApproved {
		t.Fatalf("approved = %s", st.Review)
	}
}

// Discussions are read 100 to a page until a short page, so a busy merge
// request's unresolved threads past the first hundred still count.
func TestRequestStatusGitLabPagesDiscussions(t *testing.T) {
	open := `{"notes":[{"system":false,"resolvable":true,"resolved":false}]}`
	full := "[" + strings.TrimSuffix(strings.Repeat(open+",", 100), ",") + "]"
	callsDir := stubStatusCLI(t, "glab", [][2]string{
		{"api\\ graphql*", gitlabNoSchema},
		{"*/approvals", `{"approvals_left":0,"approved_by":[]}`},
		// An old server without /reviewers: fall back to the request's list.
		{"*/discussions?per_page=100*page=1", full},
		{"*/discussions?per_page=100*page=2", "[" + open + "," + open + "]"},
		{"*/merge_requests/9", `{"iid":9,"state":"opened","reviewers":[{"username":"ana"}],"head_pipeline":{"status":"failed"}}`},
	})
	st, err := RequestStatus(context.Background(), "https://gitlab.example.com/a/b/-/merge_requests/9", "")
	if err != nil {
		t.Fatalf("RequestStatus: %v", err)
	}
	if st.Unresolved == nil || *st.Unresolved != 102 {
		t.Fatalf("unresolved = %v, want 102", st.Unresolved)
	}
	if st.Review != model.ReviewRequired || len(st.Reviewers) != 1 || st.Reviewers[0].State != model.ReviewerPending ||
		st.CI != model.CIFailure {
		t.Fatalf("status = %+v", st)
	}
	if calls := readCalls(t, callsDir); strings.Contains(calls, "page=3") {
		t.Fatalf("read past the short page:\n%s", calls)
	}
}

const azurePR = `{"pullRequestId":3147,"title":"Write the access line","status":"active","isDraft":false,
  "createdBy":{"displayName":"Ada"},"sourceRefName":"refs/heads/feature/log","targetRefName":"refs/heads/main",
  "reviewers":[{"displayName":"Riley","vote":5,"isRequired":null},{"displayName":"[Shop]\\Team","vote":0,"isRequired":true}],
  "mergeStatus":"conflicts","creationDate":"2026-11-26T11:02:55.664114+00:00","closedDate":"0001-01-01T00:00:00"}`

const azurePolicies = `[
  {"status":"rejected","configuration":{"isEnabled":true,"type":{"id":"c6a1889d-b943-4856-b76f-9e46bb6b0df2","displayName":"Comment requirements"}},"context":null},
  {"status":"approved","configuration":{"isEnabled":true,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241","displayName":"Build"}},"context":{"buildId":810}},
  {"status":"rejected","configuration":{"isEnabled":true,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241","displayName":"Build"}},"context":{"buildId":811}},
  {"status":"rejected","configuration":{"isEnabled":false,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241","displayName":"Build"}},"context":{"buildId":812}}
]`

const azureThreads = `{"count":3,"value":[
  {"status":"active","isDeleted":false,"lastUpdatedDate":"2026-11-26T11:27:41.403Z","comments":[{"commentType":"text"},{"commentType":"text"}]},
  {"status":"fixed","isDeleted":false,"lastUpdatedDate":"2026-11-26T11:20:00Z","comments":[{"commentType":"text"}]},
  {"status":null,"isDeleted":false,"lastUpdatedDate":"2026-11-26T11:28:00Z","comments":[{"commentType":"system"}]},
  {"status":"active","isDeleted":true,"comments":[{"commentType":"text"}]}
]}`

func TestRequestStatusAzureDevOps(t *testing.T) {
	// Windows az under WSL prints this ahead of the JSON when a value has a
	// character outside cp1252.
	const cp1252 = "WARNING: Unable to encode the output with cp1252 encoding. Unsupported characters are discarded.\n"
	callsDir := stubStatusCLI(t, "az", [][2]string{
		{"repos\\ pr\\ show*", azurePR},
		{"repos\\ pr\\ policy\\ list*", cp1252 + azurePolicies},
		{"devops\\ invoke*", cp1252 + azureThreads},
	})
	st, err := RequestStatus(context.Background(),
		"https://dev.azure.com/acme/My%20Project/_git/shop/pullrequest/3147", "")
	if err != nil {
		t.Fatalf("RequestStatus: %v", err)
	}
	if st.Provider != "azure-devops" || st.Number != 3147 || st.Title != "Write the access line" ||
		st.State != model.PullRequestOpen || st.Author != "Ada" || st.SourceBranch != "feature/log" ||
		st.TargetBranch != "main" || !st.Conflicts {
		t.Fatalf("status = %+v", st)
	}
	// The required team has not voted, so the request still waits on it.
	if st.Review != model.ReviewRequired || len(st.Reviewers) != 2 ||
		st.Reviewers[0] != (model.PullRequestReviewer{Name: "Riley", State: "approved"}) ||
		st.Reviewers[1] != (model.PullRequestReviewer{Name: `[Shop]\Team`, State: "pending", Required: true}) {
		t.Fatalf("review %s, reviewers %+v", st.Review, st.Reviewers)
	}
	if st.Comments != 3 || st.Unresolved == nil || *st.Unresolved != 1 {
		t.Fatalf("comments %d, unresolved %v", st.Comments, st.Unresolved)
	}
	if st.CI != model.CIFailure || st.CIURL != "https://dev.azure.com/acme/My%20Project/_build/results?buildId=811" {
		t.Fatalf("ci %s at %s", st.CI, st.CIURL)
	}
	if st.UpdatedAt == nil || st.UpdatedAt.Format("15:04") != "11:28" {
		t.Fatalf("updated_at = %v", st.UpdatedAt)
	}
	calls := readCalls(t, callsDir)
	for _, want := range []string{
		"repos\npr\nshow\n--id=3147\n--organization=https://dev.azure.com/acme\n--detect=false\n",
		"repos\npr\npolicy\nlist\n--id=3147\n",
		"--route-parameters\nproject=My Project\nrepositoryId=shop\npullRequestId=3147\n",
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("az calls lack %q:\n%s", want, calls)
		}
	}
}

func TestAzureSummaryVotesAndPolicies(t *testing.T) {
	repo := azureRepo{Org: "https://dev.azure.com/acme", Project: "Shop", Repo: "api"}
	pr := &azPullRequest{Status: "active"}
	pr.Reviewers = append(pr.Reviewers, struct {
		DisplayName string `json:"displayName"`
		Vote        int    `json:"vote"`
		IsRequired  bool   `json:"isRequired"`
		HasDeclined bool   `json:"hasDeclined"`
	}{DisplayName: "Ana", Vote: -5})
	if st := azureSummary(pr, nil, &azThreads{}, repo); st.Review != model.ReviewChangesRequested ||
		st.Reviewers[0].State != model.ReviewerChangesRequested || st.CI != model.CINone {
		t.Fatalf("waiting for author = %+v", st)
	}
	pr.Reviewers[0].Vote = 10
	var minimum azPolicyEvaluation
	minimum.Status = "queued"
	minimum.Configuration.IsEnabled = true
	minimum.Configuration.Type.ID = azPolicyMinReviewers
	if st := azureSummary(pr, []azPolicyEvaluation{minimum}, &azThreads{}, repo); st.Review != model.ReviewRequired {
		t.Fatalf("approved below the minimum = %s", st.Review)
	}
	minimum.Status = "approved"
	if st := azureSummary(pr, []azPolicyEvaluation{minimum}, &azThreads{}, repo); st.Review != model.ReviewApproved {
		t.Fatalf("approved = %s", st.Review)
	}
	pr = &azPullRequest{Status: "completed"}
	if st := azureSummary(pr, nil, &azThreads{}, repo); st.State != model.PullRequestMerged || st.Review != model.ReviewNone {
		t.Fatalf("completed = %+v", st)
	}
	pr.Status = "abandoned"
	if st := azureSummary(pr, nil, &azThreads{}, repo); st.State != model.PullRequestClosed {
		t.Fatalf("abandoned = %+v", st)
	}
}

func TestRequestStatusErrorsNameTheFix(t *testing.T) {
	cases := []struct {
		cli, url, exit, stderr string
		want                   error
		code                   string
	}{
		{"gh", "https://github.com/a/b/pull/1", "4", "To get started with GitHub CLI, please run:  gh auth login",
			ErrGHAuth, "gh_unauthenticated"},
		{"gh", "https://github.com/a/b/pull/1", "1", "GraphQL: Could not resolve to a PullRequest with the number of 1.",
			ErrRequestStatus, "failed"},
		{"glab", "https://gitlab.com/a/b/-/merge_requests/1", "1", "glab: 401 Unauthorized (HTTP 401)",
			ErrGLabAuth, "glab_unauthenticated"},
		{"az", "https://dev.azure.com/o/p/_git/r/pullrequest/1", "1",
			"ERROR: Before you can run Azure DevOps commands, you need to run the login command (az login if using AAD/MSA identity else az devops login if using PAT token) to setup credentials.",
			ErrAzAuth, "az_unauthenticated"},
		{"az", "https://dev.azure.com/o/p/_git/r/pullrequest/1", "2",
			"ERROR: 'repos' is misspelled or not recognized by the system.", ErrAzMissing, "az_missing"},
	}
	for _, c := range cases {
		t.Run(c.cli+"-"+c.code, func(t *testing.T) {
			stubStatusCLI(t, c.cli, nil)
			t.Setenv("STUB_EXIT", c.exit)
			t.Setenv("STUB_STDERR", c.stderr)
			_, err := RequestStatus(context.Background(), c.url, "")
			if !errors.Is(err, c.want) || RequestStatusCode(err) != c.code {
				t.Fatalf("err = %v (code %s), want %v (%s)", err, RequestStatusCode(err), c.want, c.code)
			}
		})
	}

	pathWithoutGH(t)
	if _, err := RequestStatus(context.Background(), "https://github.com/a/b/pull/1", ""); !errors.Is(err, ErrGHMissing) ||
		RequestStatusCode(err) != "gh_missing" {
		t.Fatalf("without gh = %v", err)
	}
	if _, err := RequestStatus(context.Background(), "https://example.com/a/b", ""); RequestStatusCode(err) != "unsupported" {
		t.Fatalf("unknown address = %v", err)
	}
}
