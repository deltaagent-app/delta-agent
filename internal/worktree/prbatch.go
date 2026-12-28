package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// RequestBatchSize is the most requests one GraphQL call reads. GitLab
	// scores such a query about 100 of the 250 it allows; GitHub cancels a
	// query that runs over ten seconds.
	RequestBatchSize = 25
	// githubRetrySize is the batch a GitHub query that timed out is read
	// again in.
	githubRetrySize = 5
)

// StatusResult is what reading one request came to: its status, or why it
// could not be read.
type StatusResult struct {
	Status *model.PullRequestStatus
	Err    error
}

// RequestGroup names the requests that one provider call can read together:
// a GitHub host's, or a GitLab project's. It is empty for a request that is
// read alone (Azure DevOps has no call for several) or not at all.
func RequestGroup(rawURL string) string {
	ref, err := ParseRequestURL(rawURL)
	if err != nil {
		return ""
	}
	return ref.group()
}

func (r RequestRef) group() string {
	switch r.Provider {
	case ProviderGitHub:
		return "github " + r.Host
	case ProviderGitLab:
		return "gitlab " + r.Host + " " + r.Path
	}
	return ""
}

// RequestStatuses reads requests' state, reviews, comments and CI through
// their providers' CLIs, and answers one result per URL in the order given.
// Requests of one RequestGroup share a call, RequestBatchSize at a time: gh
// api graphql for a GitHub host, glab api graphql for a GitLab project (four
// or more REST calls each on a server whose schema is too old). An Azure
// DevOps request takes three az calls run side by side. dir is where the CLI
// runs, normally a checkout of the repository; every call names the host and
// repository itself, so any directory works. It never writes anything.
func RequestStatuses(ctx context.Context, urls []string, dir string) []StatusResult {
	out := make([]StatusResult, len(urls))
	refs := make([]RequestRef, len(urls))
	var batches [][]int
	open := map[string]int{} // group -> its batch that still has room
	for i, raw := range urls {
		ref, err := ParseRequestURL(raw)
		if err == nil && ref.Provider.UsesAPI() {
			err = fmt.Errorf("%w: check status on %s", ErrRequestURL, ref.Provider.Label())
		}
		if err != nil {
			out[i].Err = err
			continue
		}
		refs[i] = ref
		group := ref.group()
		if at, ok := open[group]; ok && group != "" && len(batches[at]) < RequestBatchSize {
			batches[at] = append(batches[at], i)
			continue
		}
		open[group] = len(batches)
		batches = append(batches, []int{i})
	}
	for _, batch := range batches {
		members := make([]RequestRef, len(batch))
		for n, i := range batch {
			members[n] = refs[i]
		}
		for n, res := range readBatch(ctx, members, dir) {
			if res.Err == nil {
				ref := members[n]
				res.Status.URL, res.Status.Provider, res.Status.Number = ref.URL, string(ref.Provider), ref.Number
			}
			out[batch[n]] = res
		}
	}
	return out
}

// readBatch reads requests of one group. Of those that ran out of time it says
// so when the sign-in to their host is what does not answer.
func readBatch(ctx context.Context, refs []RequestRef, dir string) []StatusResult {
	p := refs[0].Provider
	cli, err := exec.LookPath(p.CLI())
	if err != nil {
		missing, _ := providerErrors(p)
		if p == ProviderAzureDevOps {
			return allFailed(refs, fmt.Errorf("%w: install the Azure CLI and its %s extension, then run az login",
				missing, AzureExtension))
		}
		return allFailed(refs, fmt.Errorf("%w: install the %s CLI and run %s auth login", missing, p.Label(), p.CLI()))
	}
	out := readStatuses(ctx, p, cli, dir, refs)
	at := slices.IndexFunc(out, func(r StatusResult) bool { return errors.Is(r.Err, errTimedOut) })
	if at < 0 || !cliSignInHung(ctx, p, cli, dir, refs[at].Host, out[at].Err) {
		return out
	}
	for i := range out {
		if errors.Is(out[i].Err, errTimedOut) {
			out[i].Err = signInNoAnswer(refs[i].Host, "")
		}
	}
	return out
}

func readStatuses(ctx context.Context, p Provider, cli, dir string, refs []RequestRef) []StatusResult {
	switch p {
	case ProviderGitLab:
		return gitlabStatuses(ctx, cli, dir, refs)
	case ProviderAzureDevOps:
		out := make([]StatusResult, len(refs))
		for i, ref := range refs {
			if out[i].Status, out[i].Err = azureStatus(ctx, cli, dir, ref); errors.Is(out[i].Err, errTimedOut) {
				copy(out[i:], allFailed(refs[i:], out[i].Err))
				break
			}
		}
		return out
	default:
		return githubStatuses(ctx, cli, dir, refs)
	}
}

// allFailed is the same failure for every request of a batch.
func allFailed(refs []RequestRef, err error) []StatusResult {
	out := make([]StatusResult, len(refs))
	for i := range out {
		out[i].Err = err
	}
	return out
}

// graphQLError is one entry of a GraphQL reply's errors. Path starts with
// the aliases of the fields it is about.
type graphQLError struct {
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// graphQLJSON runs one GraphQL call and decodes its data into v. Both CLIs
// exit non-zero when the reply carries any error, though the rest of its data
// is good, so a reply with data succeeds and its errors are returned beside
// it. Errors without data come back with an error too.
func graphQLJSON(ctx context.Context, p Provider, cli, dir string, v any, args ...string) ([]graphQLError, error) {
	call := p.CLI() + " api graphql"
	stdout, stderr, err := runCLISplit(ctx, p, cli, dir, append([]string{"api", "graphql"}, args...)...)
	if ctx.Err() != nil && !errors.Is(err, errTimedOut) {
		return nil, fmt.Errorf("%w: %s: %v", ErrRequestStatus, call, ctx.Err())
	}
	var reply struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	perr := json.Unmarshal([]byte(jsonPart(stdout, '{', '}')), &reply)
	if perr == nil && len(reply.Data) > 0 && string(reply.Data) != "null" {
		if perr = json.Unmarshal(reply.Data, v); perr == nil {
			return reply.Errors, nil
		}
	}
	switch {
	case err != nil:
		return reply.Errors, statusFailure(p, call, stderr, err)
	case len(reply.Errors) > 0:
		return reply.Errors, fmt.Errorf("%w: %s: %s", ErrRequestStatus, call, reply.Errors[0].Message)
	case perr != nil:
		return nil, fmt.Errorf("%w: %s printed no readable JSON (%v)", ErrRequestStatus, call, perr)
	}
	return nil, fmt.Errorf("%w: %s answered without data", ErrRequestStatus, call)
}

// githubStatuses reads pull requests of one host, of any repositories, in one
// GraphQL call. One that timed out is read again in smaller batches.
func githubStatuses(ctx context.Context, gh, dir string, refs []RequestRef) []StatusResult {
	// Owners and names go in as variables: raw fields reach gh as strings,
	// never as @file references. The numbers are integers.
	repoAlias := map[string]string{}
	pulls := map[string]*strings.Builder{}
	asked := map[string]bool{}
	var order, params, fields []string
	alias := func(ref RequestRef) (repo, pull string) {
		return repoAlias[ref.Owner+"/"+ref.Repo], "p" + strconv.Itoa(ref.Number)
	}
	for _, ref := range refs {
		name := ref.Owner + "/" + ref.Repo
		if repoAlias[name] == "" {
			n := strconv.Itoa(len(order))
			repoAlias[name] = "r" + n
			pulls[name] = &strings.Builder{}
			order = append(order, name)
			params = append(params, "$o"+n+": String!, $n"+n+": String!")
			fields = append(fields, "--raw-field=o"+n+"="+ref.Owner, "--raw-field=n"+n+"="+ref.Repo)
		}
		repo, pull := alias(ref)
		if key := repo + pull; !asked[key] {
			asked[key] = true
			fmt.Fprintf(pulls[name], " %s: pullRequest(number: %d) { ...Status }", pull, ref.Number)
		}
	}
	var query strings.Builder
	query.WriteString("query(" + strings.Join(params, ", ") + ") {\n")
	for i, name := range order {
		fmt.Fprintf(&query, "  r%d: repository(owner: $o%d, name: $n%d) {%s }\n", i, i, i, pulls[name])
	}
	query.WriteString("}\n" + githubStatusFields)

	var data map[string]map[string]*ghPullRequest
	errs, err := graphQLJSON(ctx, ProviderGitHub, gh, dir, &data,
		append([]string{"--hostname=" + refs[0].Host, "--raw-field=query=" + query.String()}, fields...)...)
	if err != nil {
		if len(refs) > githubRetrySize && ctx.Err() == nil && githubTimedOut(err) {
			var out []StatusResult
			for len(refs) > 0 {
				n := min(githubRetrySize, len(refs))
				out = append(out, githubStatuses(ctx, gh, dir, refs[:n])...)
				refs = refs[n:]
			}
			return out
		}
		return allFailed(refs, err)
	}
	out := make([]StatusResult, len(refs))
	for i, ref := range refs {
		repo, pull := alias(ref)
		pr := data[repo][pull]
		// An error under the request's own path fails it even with data: a
		// token that may not read checks must not show as "no checks".
		if msg := graphQLErrorFor(errs, repo, pull, pr == nil); msg != "" {
			out[i].Err = fmt.Errorf("%w: gh api graphql: %s", ErrRequestStatus, msg)
			continue
		}
		if pr == nil {
			out[i].Err = fmt.Errorf("%w: gh found no pull request #%d in %s/%s", ErrRequestStatus,
				ref.Number, ref.Owner, ref.Repo)
			continue
		}
		out[i].Status = githubSummary(pr)
	}
	return out
}

// graphQLErrorFor is the message of the first error about the field pull of
// repo, or about repo as a whole; with missing set one that names no field
// counts too.
func graphQLErrorFor(errs []graphQLError, repo, pull string, missing bool) string {
	for _, e := range errs {
		switch {
		case len(e.Path) == 0:
			if missing {
				return e.Message
			}
		case e.Path[0] == repo && (len(e.Path) == 1 || e.Path[1] == pull):
			return e.Message
		}
	}
	return ""
}

// githubTimedOut reports a query GitHub gave up on: a gateway error, or its
// "may be the result of a timeout" reply.
func githubTimedOut(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 502") || strings.Contains(msg, "http 504") || strings.Contains(msg, "timeout")
}

// gitlabStatusQuery reads merge requests of one project. The verbs take their
// numbers, how many they are, and approvalsLeft, which only GitLab's
// Enterprise builds (gitlab.com included) know. GitLab prices a query by the
// count it asks for, not by what it finds, and refuses one over its limit: a
// fixed count of 100 is refused whatever the number of requests.
const gitlabStatusQuery = `query($path: ID!) {
  project(fullPath: $path) {
    mergeRequests(iids: [%s], first: %d) {
      nodes {
        iid title state draft updatedAt mergedAt diffHeadSha sourceBranch targetBranch userNotesCount detailedMergeStatus conflicts
        resolvableDiscussionsCount resolvedDiscussionsCount %s
        author { username }
        sourceProject { fullPath }
        headPipeline { status path }
        reviewers(first: 50) { nodes { username mergeRequestInteraction { reviewState } } }
        approvedBy(first: 50) { nodes { username } }
      }
    }
  }
}`

type glUser struct {
	Username    string `json:"username"`
	Interaction *struct {
		ReviewState string `json:"reviewState"`
	} `json:"mergeRequestInteraction"`
}

type glGraphQLRequest struct {
	IID           string    `json:"iid"`
	Title         string    `json:"title"`
	State         string    `json:"state"`
	Draft         bool      `json:"draft"`
	UpdatedAt     looseTime `json:"updatedAt"`
	MergedAt      looseTime `json:"mergedAt"`
	DiffHeadSHA   string    `json:"diffHeadSha"`
	SourceProject *struct {
		FullPath string `json:"fullPath"`
	} `json:"sourceProject"`
	SourceBranch        string  `json:"sourceBranch"`
	TargetBranch        string  `json:"targetBranch"`
	UserNotesCount      int     `json:"userNotesCount"`
	DetailedMergeStatus string  `json:"detailedMergeStatus"`
	Conflicts           bool    `json:"conflicts"`
	Resolvable          int     `json:"resolvableDiscussionsCount"`
	Resolved            int     `json:"resolvedDiscussionsCount"`
	ApprovalsLeft       int     `json:"approvalsLeft"`
	Author              *glUser `json:"author"`
	HeadPipeline        *struct {
		Status string `json:"status"`
		Path   string `json:"path"`
	} `json:"headPipeline"`
	Reviewers struct {
		Nodes []glUser `json:"nodes"`
	} `json:"reviewers"`
	ApprovedBy struct {
		Nodes []glUser `json:"nodes"`
	} `json:"approvedBy"`
}

// gitlabStatuses reads merge requests of one project in one GraphQL call, or
// each through REST when the server's GraphQL API refuses the query. REST is
// the last resort: it takes four calls or more for each request, and a free
// gitlab.com account may make about a hundred a minute for everything it does.
func gitlabStatuses(ctx context.Context, glab, dir string, refs []RequestRef) []StatusResult {
	iids := make([]string, len(refs))
	for i, ref := range refs {
		iids[i] = strconv.Quote(strconv.Itoa(ref.Number))
	}
	var data struct {
		Project *struct {
			MergeRequests struct {
				Nodes []glGraphQLRequest `json:"nodes"`
			} `json:"mergeRequests"`
		} `json:"project"`
	}
	read := func(extra string) ([]graphQLError, error) {
		return graphQLJSON(ctx, ProviderGitLab, glab, dir, &data, "--hostname="+refs[0].Host,
			"--raw-field=query="+fmt.Sprintf(gitlabStatusQuery, strings.Join(iids, ", "), len(iids), extra),
			"--raw-field=path="+refs[0].Path)
	}
	errs, err := read("approvalsLeft")
	if err != nil && len(errs) > 0 && strings.Contains(errs[0].Message, "approvalsLeft") {
		errs, err = read("")
	}
	if err != nil && len(errs) > 0 && len(refs) > 1 && strings.Contains(errs[0].Message, "complexity") {
		half := len(refs) / 2
		return append(gitlabStatuses(ctx, glab, dir, refs[:half]), gitlabStatuses(ctx, glab, dir, refs[half:])...)
	}
	if len(errs) > 0 || (err != nil && strings.Contains(err.Error(), "HTTP 404")) {
		out := make([]StatusResult, len(refs))
		for i, ref := range refs {
			out[i].Status, out[i].Err = gitlabRESTStatus(ctx, glab, dir, ref)
			// Signed out, out of time or asked too often: the others would
			// fail alike.
			if out[i].Err != nil && (ctx.Err() != nil || errors.Is(out[i].Err, ErrGLabAuth) ||
				errors.Is(out[i].Err, errTimedOut) ||
				strings.Contains(out[i].Err.Error(), "HTTP 429")) {
				copy(out[i:], allFailed(refs[i:], out[i].Err))
				break
			}
		}
		return out
	}
	if err != nil {
		return allFailed(refs, err)
	}
	found := map[string]*glGraphQLRequest{}
	if data.Project != nil {
		for i := range data.Project.MergeRequests.Nodes {
			mr := &data.Project.MergeRequests.Nodes[i]
			found[mr.IID] = mr
		}
	}
	out := make([]StatusResult, len(refs))
	for i, ref := range refs {
		mr := found[strconv.Itoa(ref.Number)]
		if mr == nil {
			out[i].Err = fmt.Errorf("%w: glab found no merge request !%d in %s", ErrRequestStatus, ref.Number, ref.Path)
			continue
		}
		out[i].Status = mr.summary(ref)
	}
	return out
}

// summary normalises a GraphQL merge request through the REST shapes: GraphQL
// writes the same states in capitals and a pipeline's address as a path.
func (m *glGraphQLRequest) summary(ref RequestRef) *model.PullRequestStatus {
	mr := &glMergeRequest{
		Title: m.Title, State: m.State, Draft: m.Draft, SourceBranch: m.SourceBranch, TargetBranch: m.TargetBranch,
		UserNotesCount: m.UserNotesCount, DetailedMergeStatus: strings.ToLower(m.DetailedMergeStatus),
		HasConflicts: m.Conflicts, UpdatedAt: m.UpdatedAt, MergedAt: m.MergedAt, SHA: m.DiffHeadSHA,
	}
	if m.SourceProject != nil {
		mr.sourceRepo = m.SourceProject.FullPath
	}
	if m.HeadPipeline != nil {
		mr.HeadPipeline = &glPipeline{Status: strings.ToLower(m.HeadPipeline.Status)}
		if u, err := url.Parse(ref.URL); err == nil && strings.HasPrefix(m.HeadPipeline.Path, "/") {
			mr.HeadPipeline.WebURL = u.Scheme + "://" + u.Host + m.HeadPipeline.Path
		}
	}
	reviewers := make([]glReviewer, len(m.Reviewers.Nodes))
	for i, r := range m.Reviewers.Nodes {
		reviewers[i].User.Username = r.Username
		if r.Interaction != nil {
			reviewers[i].State = strings.ToLower(r.Interaction.ReviewState)
		}
	}
	approvers := make([]string, len(m.ApprovedBy.Nodes))
	for i, a := range m.ApprovedBy.Nodes {
		approvers[i] = a.Username
	}
	st := gitlabSummary(mr, newGLApprovals(m.ApprovalsLeft, approvers), reviewers, max(0, m.Resolvable-m.Resolved))
	if m.Author != nil {
		st.Author = m.Author.Username
	}
	return st
}
