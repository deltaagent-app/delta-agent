package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

const (
	prGitHub = "https://github.com/acme/shop/pull/9"
	prAzure  = "https://dev.azure.com/acme/Shop/_git/api/pullrequest/31"
)

// readEach is a status reader that reads the urls of a batch one by one.
func readEach(read func(ctx context.Context, url, dir string) (*model.PullRequestStatus, error)) prStatusReader {
	return func(ctx context.Context, urls []string, dir string) []worktree.StatusResult {
		out := make([]worktree.StatusResult, len(urls))
		for i, url := range urls {
			out[i].Status, out[i].Err = read(ctx, url, dir)
		}
		return out
	}
}

// seedPullRequests files two requests in one project, recorded by three runs
// of two tasks, and one request in another project.
func seedPullRequests(t *testing.T) (*Orchestrator, string) {
	t.Helper()
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateProject(ctx, model.Project{Name: "other", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	for _, task := range []struct {
		id, project string
		runs        []model.Run
	}{
		{"tsk_cart", project.ID, []model.Run{
			{ID: "run_cart1", Attempt: 1, Branch: "platform/cart", BaseBranch: "main", PRURL: prGitHub, StartedAt: base},
			{ID: "run_cart2", Attempt: 2, Branch: "platform/cart", BaseBranch: "main", PRURL: prGitHub,
				StartedAt: base.Add(10 * time.Minute)},
		}},
		{"tsk_log", project.ID, []model.Run{
			{ID: "run_log1", Attempt: 1, CheckoutBranch: "feature/log", PRURL: prAzure, StartedAt: base.Add(20 * time.Minute)},
		}},
		{"tsk_none", project.ID, []model.Run{
			{ID: "run_none1", Attempt: 1, Branch: "platform/none", StartedAt: base.Add(30 * time.Minute)},
		}},
		{"tsk_other", other.ID, []model.Run{
			{ID: "run_other1", Attempt: 1, Branch: "x", PRURL: "https://github.com/acme/other/pull/1", StartedAt: base},
		}},
	} {
		if err := st.CreateTask(ctx, model.Task{
			ID: task.id, ProjectID: task.project, Title: "task " + task.id, Prompt: "p",
			RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskReview,
		}); err != nil {
			t.Fatal(err)
		}
		for _, r := range task.runs {
			r.TaskID, r.HerdrSession, r.AgentKind, r.Status = task.id, "test", "claude", model.RunEnded
			if err := st.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	return o, project.ID
}

func TestPullRequestsListsTheProjectsRequests(t *testing.T) {
	o, projectID := seedPullRequests(t)
	report, err := o.PullRequests(context.Background(), projectID)
	if err != nil {
		t.Fatalf("PullRequests: %v", err)
	}
	if report.ProjectID != projectID || len(report.PullRequests) != 2 {
		t.Fatalf("report = %+v", report)
	}
	azure, github := report.PullRequests[0], report.PullRequests[1]
	if azure.URL != prAzure || azure.Provider != "azure-devops" || azure.Number != 31 ||
		azure.Branch != "feature/log" || len(azure.Tasks) != 1 || azure.Tasks[0].Isolated || azure.Status != nil {
		t.Fatalf("azure entry = %+v", azure)
	}
	// Two runs of one task recorded it: one task row, from the newest run.
	if github.URL != prGitHub || github.Provider != "github" || github.Number != 9 ||
		github.Branch != "platform/cart" || github.Base != "main" || len(github.Tasks) != 1 ||
		github.Tasks[0].ID != "tsk_cart" || github.Tasks[0].RunID != "run_cart2" || !github.Tasks[0].Isolated {
		t.Fatalf("github entry = %+v", github)
	}
	if _, err := o.PullRequests(context.Background(), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("PullRequests(no project) = %v, want invalid", err)
	}
	if _, err := o.PullRequests(context.Background(), "prj_missing"); err == nil {
		t.Fatal("PullRequests(missing project) succeeded")
	}
}

func TestPullRequestStatusCachesAndRefreshes(t *testing.T) {
	o, projectID := seedPullRequests(t)
	ctx := context.Background()
	var reads atomic.Int32
	o.prStatus.read = readEach(func(_ context.Context, url, _ string) (*model.PullRequestStatus, error) {
		reads.Add(1)
		return &model.PullRequestStatus{Title: "Add the cart", State: model.PullRequestOpen, CI: model.CISuccess}, nil
	})
	st, err := o.PullRequestStatus(ctx, projectID, prGitHub, false)
	if err != nil {
		t.Fatalf("PullRequestStatus: %v", err)
	}
	if st.URL != prGitHub || st.Provider != "github" || st.Number != 9 || st.Title != "Add the cart" ||
		st.CheckedAt.IsZero() || reads.Load() != 1 {
		t.Fatalf("status = %+v after %d reads", st, reads.Load())
	}
	if _, err := o.PullRequestStatus(ctx, projectID, prGitHub, false); err != nil || reads.Load() != 1 {
		t.Fatalf("a fresh status was read again (%d reads, %v)", reads.Load(), err)
	}
	if _, err := o.PullRequestStatus(ctx, projectID, prGitHub, true); err != nil || reads.Load() != 2 {
		t.Fatalf("refresh did not read again (%d reads, %v)", reads.Load(), err)
	}
	report, err := o.PullRequests(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.PullRequests[1]; got.Status == nil || got.Status.Title != "Add the cart" || got.StatusStale {
		t.Fatalf("listed entry = %+v", got)
	}

	// An old status is listed as stale and read again.
	o.prStatus.mu.Lock()
	o.prStatus.entries[prGitHub].status.CheckedAt = time.Now().Add(-prStatusFresh - time.Second)
	o.prStatus.mu.Unlock()
	if report, _ = o.PullRequests(ctx, projectID); !report.PullRequests[1].StatusStale {
		t.Fatalf("old status not stale: %+v", report.PullRequests[1])
	}
	if _, err := o.PullRequestStatus(ctx, projectID, prGitHub, false); err != nil || reads.Load() != 3 {
		t.Fatalf("stale status not read again (%d reads, %v)", reads.Load(), err)
	}

	// Only a request the project's tasks recorded is ever read.
	for _, url := range []string{"https://github.com/acme/other/pull/1", "https://github.com/evil/x/pull/1"} {
		if _, err := o.PullRequestStatus(ctx, projectID, url, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("PullRequestStatus(%s) = %v, want not found", url, err)
		}
	}
	if _, err := o.PullRequestStatus(ctx, projectID, " ", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("PullRequestStatus(no url) = %v, want invalid", err)
	}
	if reads.Load() != 3 {
		t.Fatalf("refused URLs were read: %d reads", reads.Load())
	}
}

func TestPullRequestStatusReportsAFailureInline(t *testing.T) {
	o, projectID := seedPullRequests(t)
	o.prStatus.read = readEach(func(context.Context, string, string) (*model.PullRequestStatus, error) {
		return nil, fmt.Errorf("%w: run az login (ERROR: no credentials)", worktree.ErrAzAuth)
	})
	st, err := o.PullRequestStatus(context.Background(), projectID, prAzure, false)
	if err != nil {
		t.Fatalf("PullRequestStatus: %v", err)
	}
	if st.ErrorCode != "az_unauthenticated" || st.Error == "" || st.URL != prAzure ||
		st.Provider != "azure-devops" || st.Number != 31 || st.State != "" || st.CheckedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if !prStatusIsFresh(st, time.Now()) || prStatusIsFresh(st, time.Now().Add(prStatusFreshError)) {
		t.Fatal("a failed read should be kept only briefly")
	}
}

// Callers asking for the same request share one read, and reads of different
// requests never exceed the cap.
func TestPullRequestStatusSharesReadsAndCapsThem(t *testing.T) {
	var c prStatusCache
	release := make(chan struct{})
	var reads, running, peak atomic.Int32
	// get reads one request on its own, as an Azure DevOps one is.
	get := func(ctx context.Context, url string, refresh bool) (*model.PullRequestStatus, error) {
		out, err := c.get(ctx, []string{url}, prReads{
			group: func(string) string { return "" },
			read: func(ctx context.Context, urls []string) []prReadResult {
				res := c.readHere(ctx, urls, "")[0]
				return []prReadResult{{status: res.Status, err: res.Err}}
			},
		}, refresh)
		if err != nil {
			return nil, err
		}
		return out[0], nil
	}
	c.read = readEach(func(ctx context.Context, url, _ string) (*model.PullRequestStatus, error) {
		reads.Add(1)
		now := running.Add(1)
		for {
			old := peak.Load()
			if now <= old || peak.CompareAndSwap(old, now) {
				break
			}
		}
		defer running.Add(-1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &model.PullRequestStatus{State: model.PullRequestOpen}, nil
	})
	ctx := context.Background()
	var wg sync.WaitGroup
	urls := []string{prGitHub, prGitHub, prGitHub}
	for i := range prStatusParallel + 2 {
		urls = append(urls, fmt.Sprintf("https://github.com/acme/shop/pull/%d", 100+i))
	}
	for _, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if st, err := get(ctx, u, false); err != nil || st.URL != u {
				t.Errorf("get(%s) = %+v, %v", u, st, err)
			}
		}()
	}
	deadline := time.Now().Add(testWaitBound(t))
	for running.Load() < prStatusParallel && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := running.Load(); got != prStatusParallel {
		t.Fatalf("%d reads running, want the cap of %d", got, prStatusParallel)
	}
	close(release)
	wg.Wait()
	if got, want := reads.Load(), int32(len(urls)-2); got != want {
		t.Fatalf("%d reads for %d distinct requests", got, want)
	}
	if peak.Load() > prStatusParallel {
		t.Fatalf("peak of %d reads at once, cap %d", peak.Load(), prStatusParallel)
	}

	// A caller that gives up returns at once without cancelling the read;
	// its result is cached for the next caller.
	gate := make(chan struct{})
	c.read = readEach(func(ctx context.Context, _, _ string) (*model.PullRequestStatus, error) {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &model.PullRequestStatus{Title: "late"}, nil
	})
	const late = "https://github.com/acme/shop/pull/500"
	short, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() {
		_, err := get(short, late, true)
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up = %v, want canceled", err)
	}
	close(gate)
	st, err := get(ctx, late, false)
	if err != nil || st.Title != "late" || st.Error != "" {
		t.Fatalf("after the read = %+v, %v", st, err)
	}
	if _, stale := c.cached(late); stale {
		t.Fatal("the late read is stale")
	}
}

// Requests of one group are read together, RequestBatchSize at a time; fresh
// ones are not read again, and one failure stays its own.
func TestPullRequestStatusesShareReads(t *testing.T) {
	o, projectID := seedPullRequests(t)
	ctx := context.Background()
	var mu sync.Mutex
	var batches [][]string
	o.prStatus.read = func(_ context.Context, urls []string, _ string) []worktree.StatusResult {
		mu.Lock()
		batches = append(batches, urls)
		mu.Unlock()
		out := make([]worktree.StatusResult, len(urls))
		for i, url := range urls {
			if url == prAzure {
				out[i].Err = worktree.ErrAzAuth
				continue
			}
			out[i].Status = &model.PullRequestStatus{Title: url, State: model.PullRequestMerged}
		}
		return out
	}
	urls := []string{prGitHub}
	for i := range worktree.RequestBatchSize {
		urls = append(urls, fmt.Sprintf("https://github.com/acme/till/pull/%d", i+1))
	}
	entries := map[string]model.PullRequestEntry{}
	got, err := o.prStatus.get(ctx, urls, o.requestStatusReads(entries), false)
	if err != nil || len(got) != len(urls) {
		t.Fatalf("get = %d statuses, %v", len(got), err)
	}
	for i, st := range got {
		if st.URL != urls[i] || st.Title != urls[i] {
			t.Fatalf("status %d = %+v, want %s", i, st, urls[i])
		}
	}
	if len(batches) != 2 || len(batches[0])+len(batches[1]) != len(urls) {
		t.Fatalf("%d reads for %d requests of one host", len(batches), len(urls))
	}

	// The project's two: the GitHub one is fresh now, the other is read. A
	// request no task recorded is left out.
	batches = nil
	report, err := o.PullRequestStatuses(ctx, projectID, []string{prGitHub, prAzure, "https://github.com/evil/x/pull/1"}, false)
	if err != nil || report.ProjectID != projectID || len(report.Statuses) != 2 {
		t.Fatalf("PullRequestStatuses = %+v, %v", report, err)
	}
	for _, st := range report.Statuses {
		if (st.URL == prAzure) != (st.ErrorCode == "az_unauthenticated") {
			t.Fatalf("status = %+v", st)
		}
	}
	if len(batches) != 1 || len(batches[0]) != 1 || batches[0][0] != prAzure {
		t.Fatalf("reads = %v, want only the azure request", batches)
	}

	many := make([]string, prStatusMaxURLs+1)
	for i := range many {
		many[i] = fmt.Sprintf("https://github.com/acme/shop/pull/%d", i+1)
	}
	if _, err := o.PullRequestStatuses(ctx, projectID, many, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many urls = %v, want invalid", err)
	}
}

func TestPullRequestStatusFreshness(t *testing.T) {
	now := time.Now()
	for state, ttl := range map[string]time.Duration{
		model.PullRequestOpen: prStatusFresh, model.PullRequestClosed: prStatusFreshClosed,
		model.PullRequestMerged: prStatusFreshMerged,
	} {
		st := &model.PullRequestStatus{State: state, CheckedAt: now}
		if !prStatusIsFresh(st, now.Add(ttl-time.Second)) || prStatusIsFresh(st, now.Add(ttl)) {
			t.Errorf("%s is not reused for exactly %s", state, ttl)
		}
	}
}
