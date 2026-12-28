package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Noticing that a person merged the request of a task on its Git host.
//
// This file only finds out and records it. What follows from a merge is for
// others: merged_done.go marks the task done where a project wants that, and
// thread_follow_ups.go tells the Agent thread that started the task.
//
// It reads requests the way the Pull requests page does, with the same
// sign-in, cache and limits (pullrequests.go), and finds the request of a
// branch as that page does (prlookup.go).

// eventRequestMerged is the timeline row of a merge that was noticed, once
// for each request.
const eventRequestMerged = "pr.merged"

// mergeLookupWait bounds how long requestsInReview waits for requests that
// were opened outside Delta Agent, and mergeLookups how many it looks up.
const (
	mergeLookupWait = 45 * time.Second
	mergeLookups    = 20
)

// watchedFor is how long after its last change a task that an agent started is
// still watched for the merge of its request.
const watchedFor = 90 * 24 * time.Hour

// reviewRequest is a task and the request of its branch.
type reviewRequest struct {
	task model.Task
	ref  *taskBranchRef
	// status is what the Git host last said, never nil; Error says why it
	// said nothing.
	status *model.PullRequestStatus
}

// merge is the merge of the request, nil while the host does not report one.
// A closed, open or draft request is not merged.
func (r reviewRequest) merge() *model.TaskMerge {
	st := r.status
	if st.Error != "" || st.State != model.PullRequestMerged || st.Draft {
		return nil
	}
	m := &model.TaskMerge{URL: st.URL, Provider: st.Provider, Number: st.Number, Branch: st.SourceBranch, Target: st.TargetBranch, Commit: st.HeadCommit}
	switch {
	case st.MergedAt != nil:
		m.MergedAt = *st.MergedAt
	case st.UpdatedAt != nil:
		// Not certain, so it only decides whether the merge is an old one.
		m.MergedAt, m.Commit = *st.UpdatedAt, ""
	default:
		m.Commit = ""
	}
	return m
}

// requestsInReview reads the requests of a project's tasks in review that
// want accepts. wait looks up and waits for requests that were opened outside
// Delta Agent, and asks the host again whatever is cached; without it they are
// looked up in the background, for a later call, and a host that keeps failing
// is asked less often.
func (o *Orchestrator) requestsInReview(ctx context.Context, projectID string, want func(model.Task) bool, wait bool) ([]reviewRequest, error) {
	return o.requestsOf(ctx, func() ([]model.Task, error) {
		tasks, err := o.st.ListTasks(ctx, store.TaskFilter{ProjectID: projectID, Statuses: []model.TaskStatus{model.TaskReview}})
		return slices.DeleteFunc(tasks, func(t model.Task) bool { return !want(t) }), err
	}, wait)
}

// requestsOf is requestsInReview for the tasks that list reads, whatever their
// status is.
func (o *Orchestrator) requestsOf(ctx context.Context, list func() ([]model.Task, error), wait bool) ([]reviewRequest, error) {
	out, missing, err := o.recordedRequests(ctx, list)
	if err != nil {
		return nil, err
	}
	gap := prLookupIdle
	if wait {
		gap = 0
	}
	var lookups []<-chan struct{}
	for _, id := range missing[:min(len(missing), mergeLookups)] {
		if ended := o.lookupPullRequest(id, gap); ended != nil {
			lookups = append(lookups, ended)
		}
	}
	if wait && len(lookups) > 0 {
		late := time.NewTimer(mergeLookupWait)
		defer late.Stop()
		for _, ended := range lookups {
			select {
			case <-ended:
				continue
			case <-late.C:
			case <-ctx.Done():
			}
			break
		}
		if out, _, err = o.recordedRequests(ctx, list); err != nil {
			return nil, err
		}
	}
	entries := map[string]model.PullRequestEntry{}
	var urls []string
	for _, r := range out {
		url := r.status.URL
		if _, ok := entries[url]; !ok {
			entries[url] = model.PullRequestEntry{URL: url, Repo: r.task.RepoPath, RunnerID: r.ref.Run.RunnerID}
			urls = append(urls, url)
		}
	}
	read := make(map[string]*model.PullRequestStatus, len(urls))
	if !wait {
		now := time.Now()
		urls = slices.DeleteFunc(urls, func(url string) bool {
			read[url] = o.prStatus.resting(url, now)
			return read[url] != nil
		})
	}
	statuses, err := o.prStatus.get(ctx, urls, o.requestStatusReads(entries), wait)
	if err != nil {
		return nil, err
	}
	for i, url := range urls {
		read[url] = statuses[i]
	}
	for i := range out {
		out[i].status = read[out[i].status.URL]
	}
	return out, nil
}

// recordedRequests are the listed tasks whose branch has a request on record,
// each with its URL alone as status, and the ids of the recent ones without.
func (o *Orchestrator) recordedRequests(ctx context.Context, list func() ([]model.Task, error)) (known []reviewRequest, missing []string, err error) {
	tasks, err := list()
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tasks {
		if t.IsQuestion() {
			continue
		}
		_, ref, err := o.taskBranch(ctx, t.ID)
		if err != nil {
			continue // no branch, so no request
		}
		url := strings.TrimSpace(ref.Run.PRURL)
		if url == "" {
			if time.Since(ref.Run.StartedAt) < prLookupWindow {
				missing = append(missing, t.ID)
			}
			continue
		}
		known = append(known, reviewRequest{task: t, ref: ref, status: &model.PullRequestStatus{URL: url}})
	}
	return known, missing, nil
}

// watchMerges records the merges of tasks that agents of Agent mode started,
// for their threads: whatever their status is, and whether or not the project
// marks tasks done after their merge.
func (o *Orchestrator) watchMerges(ctx context.Context, now time.Time) {
	projects, err := o.st.TasksToWatch(ctx, now.Add(-watchedFor), now.Add(-prLookupWindow))
	if err != nil {
		o.log.Warn("merges of started tasks: read tasks", "err", err)
		return
	}
	for id, tasks := range projects {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		o.watchProject(ctx, id, tasks)
	}
}

func (o *Orchestrator) watchProject(ctx context.Context, projectID string, ids []string) {
	ctx, cancel := context.WithTimeout(ctx, mergeProjectTimeout)
	defer cancel()
	found, err := o.requestsOf(ctx, func() ([]model.Task, error) {
		var tasks []model.Task
		for _, id := range ids {
			task, err := o.st.GetTask(ctx, id)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return nil, err
			case task != nil:
				tasks = append(tasks, *task)
			}
		}
		return tasks, nil
	}, false)
	o.logUnread(projectID, found, err)
	for _, r := range found {
		if m := r.merge(); m != nil {
			if err := o.noteMerge(ctx, r, *m); err != nil {
				o.log.Warn("merges of started tasks: record a merge", "task", r.task.ID, "err", err)
			}
		}
	}
}

// logUnread says once in the log that requests of started tasks cannot be
// read, and once that all can again: until then no thread hears of the merge of
// such a request.
func (o *Orchestrator) logUnread(projectID string, found []reviewRequest, err error) {
	why, count := "", 0
	if errors.Is(err, context.Canceled) {
		return // the server stops
	}
	if err != nil {
		why = err.Error()
	}
	for _, r := range found {
		if r.status.Error == "" {
			continue
		}
		if count++; why == "" {
			why = r.status.Error
		}
	}
	before := o.merges.unread[projectID]
	switch {
	case why == "" && before != "":
		delete(o.merges.unread, projectID)
		o.log.Info("merges of started tasks: requests can be read again", "project", projectID)
	case why != "" && before == "":
		if o.merges.unread == nil {
			o.merges.unread = map[string]string{}
		}
		o.merges.unread[projectID] = why
		o.log.Warn("merges of started tasks: requests cannot be read, so their merges are not noticed",
			"project", projectID, "unread", count, "of", len(found), "err", why)
	}
}

// noteMerge records a merge on the task and its timeline, once.
func (o *Orchestrator) noteMerge(ctx context.Context, r reviewRequest, m model.TaskMerge) error {
	if f := r.task.MergeFollow; f != nil && f.Merge != nil && f.Merge.URL == m.URL && f.Merge.Commit == m.Commit {
		return nil
	}
	if err := o.st.SetTaskMerge(ctx, r.task.ID, m); err != nil {
		return err
	}
	o.timeline(ctx, r.task.ID, r.ref.Run.ID, eventRequestMerged, mergeEvidence(m))
	o.publish(events.TaskUpdated, r.task.ID, r.ref.Run.ID, 0)
	return nil
}

// mergeEvidence is a merge on a timeline event.
func mergeEvidence(m model.TaskMerge) map[string]any {
	out := map[string]any{"url": m.URL, "provider": m.Provider, "number": m.Number, "branch": m.Branch, "base_branch": m.Target}
	if m.Commit != "" {
		out["commit"] = m.Commit
	}
	if !m.MergedAt.IsZero() {
		out["merged_at"] = m.MergedAt.UTC().Format(time.RFC3339)
	}
	return out
}

// requestHolds asks the Git host whether a merged request holds commit, on the
// task's machine and otherwise here, as a status is read.
func (o *Orchestrator) requestHolds(ctx context.Context, r reviewRequest, commit string) (bool, error) {
	if o.merges.holds != nil {
		return o.merges.holds(ctx, r.status.URL, commit)
	}
	if id := r.ref.Run.RunnerID; id != "" {
		if holds, err := o.requestHoldsOnRunner(ctx, id, r, commit); err == nil {
			return holds, nil
		}
		return worktree.RequestHolds(ctx, r.status.URL, commit, "")
	}
	return worktree.RequestHolds(ctx, r.status.URL, commit, r.task.RepoPath)
}
