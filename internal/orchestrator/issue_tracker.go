package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	issuespkg "deltaagent.app/delta-agent/internal/issues"
	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// A project can mirror its issues with an external tracker: GitHub Issues,
// GitLab issues, Linear or Jira Cloud. Delta Agent's issues stay the system of record here
// (identifiers, task links, triage, the board); a linked issue additionally
// carries the tracker's id and the remote fields last seen (the snapshot).
//
// The sync is a three-way merge against that snapshot, so neither side
// silently overwrites the other:
//
//   - pull: a remote field that differs from the snapshot was changed in the
//     tracker, and Delta Agent adopts it;
//   - push: a local field that differs from the snapshot was changed in
//     Delta Agent, and the tracker gets it.
//
// Pushes run soon after a local change (the push queue); pulls run every
// trackerSyncInterval and on demand. A closure made in the tracker is a
// person's decision there, so it closes the Delta Agent issue too. Triage
// issues are never exported: the human accepts them first.

const (
	// trackerSyncInterval is how often each enabled tracker is pulled.
	trackerSyncInterval = 5 * time.Minute
	// trackerTick is how often the loop looks for a due tracker.
	trackerTick = time.Minute
	// cliTokenTimeout bounds one gh/glab token lookup.
	cliTokenTimeout = 10 * time.Second
	// maxTrackerErrors bounds the errors one sync reports.
	maxTrackerErrors = 10
)

// ErrTrackerFailed means the external tracker could not be reached or
// refused the request. The API maps it to 502 tracker_failed.
var ErrTrackerFailed = errors.New("issue tracker request failed")

// Why an issue lost its tracker link: the issue.external_unlinked event's
// reason, and reason_msg as the panel's catalogue words it.
var (
	msgUnlinkedGone = i18n.Define("server.issueActivity.unlinkedGone",
		"gone from the tracker",
		"Why an issue was unlinked from GitHub, GitLab, Linear or Jira Cloud, shown in parentheses after \"Unlinked from GitHub #12\" in the issue's activity.")
	msgUnlinkedByHuman = i18n.Define("server.issueActivity.unlinkedByHuman",
		"unlinked by the human",
		"Why an issue was unlinked from GitHub, GitLab, Linear or Jira Cloud, shown in parentheses after \"Unlinked from GitHub #12\" in the issue's activity.")
)

// IssueTrackerInput is PUT /api/issues/tracker. Absent members keep the
// stored value (or the default on the first save).
type IssueTrackerInput struct {
	Provider     *string            `json:"provider"`
	Repo         *string            `json:"repo"`
	BaseURL      *string            `json:"base_url"`
	TokenSecret  *string            `json:"token_secret"`
	Import       *bool              `json:"import"`
	ImportStatus *model.IssueStatus `json:"import_status"`
	Export       *bool              `json:"export"`
	Enabled      *bool              `json:"enabled"`
}

// IssueTrackerView is GET /api/issues/tracker.
type IssueTrackerView struct {
	ProjectID string `json:"project_id"`
	// Tracker is nil when the project has none.
	Tracker   *model.IssueTracker `json:"tracker"`
	Providers []string            `json:"providers"`
}

// IssueTrackerCheck is POST /api/issues/tracker/test.
type IssueTrackerCheck struct {
	OK bool `json:"ok"`
	// Auth says where the token came from: secret, gh or glab.
	Auth  string `json:"auth,omitempty"`
	Error string `json:"error,omitempty"`
}

// IssueExternalInput is POST /api/issues/{id}/external.
type IssueExternalInput struct {
	// Action is push (create the issue in the tracker, or send its changes),
	// link (attach an existing tracker issue named by Ref) or unlink.
	Action string `json:"action"`
	Ref    string `json:"ref"`
}

// trackerSnapshot is the remote state last seen, normalised the way Delta Agent
// stores the fields, so an unchanged remote compares equal to its import.
type trackerSnapshot struct {
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	Labels   []string `json:"labels"`
	Status   string   `json:"status"`
	Priority int      `json:"priority"`
}

// --- configuration -----------------------------------------------------------------

// GetIssueTracker returns the project's tracker link, if any.
func (o *Orchestrator) GetIssueTracker(ctx context.Context, projectID string) (*IssueTrackerView, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	view := &IssueTrackerView{ProjectID: project.ID, Providers: issuetracker.Providers}
	t, err := o.st.GetIssueTracker(ctx, project.ID)
	switch {
	case err == nil:
		view.Tracker = t
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	return view, nil
}

// SetIssueTracker links the project to a tracker or changes the link.
// Changing the provider, repository or base URL forgets every issue link.
func (o *Orchestrator) SetIssueTracker(ctx context.Context, projectID string, in IssueTrackerInput) (*IssueTrackerView, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	o.trackerMu.Lock()
	defer o.trackerMu.Unlock()
	t := model.IssueTracker{
		ProjectID: project.ID, Import: true, ImportStatus: model.IssueBacklog, Enabled: true,
	}
	prev, err := o.st.GetIssueTracker(ctx, project.ID)
	switch {
	case err == nil:
		t = *prev
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	if in.Provider != nil {
		t.Provider = *in.Provider
	}
	if in.Repo != nil {
		t.Repo = *in.Repo
	}
	if in.BaseURL != nil {
		t.BaseURL = *in.BaseURL
	}
	if in.TokenSecret != nil {
		t.TokenSecret = strings.TrimSpace(*in.TokenSecret)
	}
	if in.Import != nil {
		t.Import = *in.Import
	}
	if in.ImportStatus != nil {
		t.ImportStatus = *in.ImportStatus
	}
	if in.Export != nil {
		t.Export = *in.Export
	}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	provider, repo, base, err := issuetracker.Validate(t.Provider, t.Repo, t.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), "issuetracker: invalid configuration: "))
	}
	t.Provider, t.Repo, t.BaseURL = provider, repo, base
	if provider == issuetracker.Linear && t.BaseURL != "" {
		return nil, fmt.Errorf("%w: Linear has no self-hosted base URL", ErrInvalid)
	}
	switch t.ImportStatus {
	case model.IssueTriage, model.IssueBacklog, model.IssueTodo:
	default:
		return nil, fmt.Errorf("%w: imported issues land in triage, backlog or todo", ErrInvalid)
	}
	if t.TokenSecret == "" && provider == issuetracker.Linear {
		return nil, fmt.Errorf("%w: Linear needs a token: store an API key as a secret and name it here", ErrInvalid)
	}
	if provider == issuetracker.Jira && !secretNameRE.MatchString(t.TokenSecret) {
		return nil, fmt.Errorf("%w: Jira Cloud needs a secret containing email:API_TOKEN", ErrInvalid)
	}
	if t.TokenSecret != "" {
		if _, err := o.trackerSecret(ctx, project.ID, t.TokenSecret); err != nil {
			return nil, err
		}
	}
	saved, err := o.st.PutIssueTracker(ctx, t)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"project": project.ID, "provider": saved.Provider, "repo": saved.Repo,
		"import": saved.Import, "export": saved.Export, "enabled": saved.Enabled}
	if prev != nil && (prev.Provider != saved.Provider || prev.Repo != saved.Repo || prev.BaseURL != saved.BaseURL) {
		payload["links_cleared"] = true
	}
	o.timeline(ctx, "", "", "issue.tracker", payload)
	o.publishIssue(events.IssueUpdated, "")
	if saved.Enabled {
		o.kickTrackerSync(project.ID)
	}
	return o.GetIssueTracker(ctx, project.ID)
}

// DeleteIssueTracker unlinks the project from its tracker. The issues stay
// in both places; only the links go.
func (o *Orchestrator) DeleteIssueTracker(ctx context.Context, projectID string) error {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return err
	}
	o.trackerMu.Lock()
	defer o.trackerMu.Unlock()
	if err := o.st.DeleteIssueTracker(ctx, project.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: project has no issue tracker", ErrNotFound)
		}
		return err
	}
	o.timeline(ctx, "", "", "issue.tracker", map[string]any{"project": project.ID, "removed": true})
	o.publishIssue(events.IssueUpdated, "")
	return nil
}

// TestIssueTracker reaches the tracker with the stored settings and reports
// whether it answered. It changes nothing.
func (o *Orchestrator) TestIssueTracker(ctx context.Context, projectID string) (*IssueTrackerCheck, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	t, err := o.projectTracker(ctx, projectID)
	if err != nil {
		return nil, err
	}
	c, auth, err := o.trackerClient(ctx, *t)
	if err == nil {
		err = c.Check(ctx)
	}
	if err != nil {
		return &IssueTrackerCheck{Auth: auth, Error: trackerErrorText(err)}, nil
	}
	return &IssueTrackerCheck{OK: true, Auth: auth}, nil
}

func (o *Orchestrator) projectTracker(ctx context.Context, projectID string) (*model.IssueTracker, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	t, err := o.st.GetIssueTracker(ctx, project.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project has no issue tracker", ErrNotFound)
	}
	return t, err
}

// --- credentials -------------------------------------------------------------------

// trackerSecret finds the named secret among those the project's tasks can
// use: its own, then the shared ones that reach it. Never a personal one:
// the tracker syncs for the project, not for its owner.
func (o *Orchestrator) trackerSecret(ctx context.Context, projectID, name string) (*store.SecretRecord, error) {
	rows, err := o.effectiveSecrets(ctx, projectID, "")
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if strings.EqualFold(rows[i].Name, name) {
			return &rows[i], nil
		}
	}
	return nil, fmt.Errorf("%w: no secret named %s reaches this project; add it under Secrets first", ErrInvalid, name)
}

// trackerToken resolves the token: the named secret, opened with this
// instance's key, or the gh or glab login. It never logs the value.
func (o *Orchestrator) trackerToken(ctx context.Context, t model.IssueTracker) (token, auth string, err error) {
	if t.TokenSecret != "" {
		r, err := o.trackerSecret(ctx, t.ProjectID, t.TokenSecret)
		if err != nil {
			return "", "secret", err
		}
		box, err := o.sealer()
		if err != nil {
			return "", "secret", fmt.Errorf("%w: %v", ErrSecretUnreadable, err)
		}
		value, err := box.Open(r.SealedValue)
		if err != nil {
			return "", "secret", fmt.Errorf("%w: %s cannot be opened with this instance's key; re-enter it", ErrSecretUnreadable, r.Name)
		}
		return value, "secret", nil
	}
	host := issuetracker.CLIHost(t.Provider, t.BaseURL)
	lookup := o.trackerCLIToken
	if lookup == nil {
		lookup = cliToken
	}
	switch t.Provider {
	case issuetracker.GitHub:
		token, err := lookup(ctx, "gh", "auth", "token", "--hostname", host)
		if err != nil || token == "" {
			return "", "gh", fmt.Errorf("%w: no token secret is named and gh is not signed in to %s (gh auth login)", ErrTrackerFailed, host)
		}
		return token, "gh", nil
	case issuetracker.GitLab:
		token, err := lookup(ctx, "glab", "config", "get", "token", "--host", host)
		if err != nil || token == "" {
			return "", "glab", fmt.Errorf("%w: no token secret is named and glab is not signed in to %s (glab auth login)", ErrTrackerFailed, host)
		}
		return token, "glab", nil
	}
	return "", "", fmt.Errorf("%w: %s needs a token secret", ErrInvalid, t.Provider)
}

// cliToken runs a CLI that prints a token. Its output is the token, so it is
// never logged or put in an error.
func cliToken(ctx context.Context, name string, args ...string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, cliTokenTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	childproc.Bound(cmd)
	out, err := cmd.Output()
	if childproc.Settle(err) != nil {
		return "", errors.New(name + " printed no token")
	}
	return strings.TrimSpace(string(out)), nil
}

func (o *Orchestrator) trackerClient(ctx context.Context, t model.IssueTracker) (issuetracker.Client, string, error) {
	if o.Offline() {
		return nil, "", ErrOffline
	}
	token, auth, err := o.trackerToken(ctx, t)
	if err != nil {
		return nil, auth, err
	}
	newClient := o.trackerNew
	if newClient == nil {
		newClient = issuetracker.New
	}
	c, err := newClient(issuetracker.Config{Provider: t.Provider, Repo: t.Repo, BaseURL: t.BaseURL, Token: token, HTTPClient: &http.Client{Timeout: 30 * time.Second, Transport: OutboundTransport{Offline: o.Offline}}})
	if err != nil {
		return nil, auth, fmt.Errorf("%w: %v", ErrTrackerFailed, err)
	}
	// One masker per client, which lives for one sync or action. While the
	// key is locked a project with sealed values does not sync at all: its
	// text could not be masked.
	m, err := o.maskerForWrite(ctx, t.ProjectID)
	if err != nil {
		return nil, auth, err
	}
	return maskingTracker{Client: c, m: m}, auth, nil
}

// trackerErr wraps a client error for the API: a bad reference is the
// caller's, anything else the tracker's.
func trackerErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrOffline), errors.Is(err, ErrInvalid), errors.Is(err, ErrTrackerFailed), errors.Is(err, ErrSecretUnreadable):
		return err
	case errors.Is(err, issuetracker.ErrInvalid):
		return fmt.Errorf("%w: %s", ErrInvalid, trackerErrorText(err))
	}
	return fmt.Errorf("%w: %s", ErrTrackerFailed, trackerErrorText(err))
}

func trackerErrorText(err error) string {
	switch {
	case errors.Is(err, issuetracker.ErrUnauthorized):
		return "the tracker refused the token (" + strings.TrimPrefix(err.Error(), "issuetracker: ") + ")"
	case errors.Is(err, issuetracker.ErrNotFound):
		return "not found in the tracker, or the token cannot see it"
	}
	msg := err.Error()
	for _, p := range []string{ErrTrackerFailed.Error() + ": ", "issuetracker: invalid configuration: ", "issuetracker: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	return msg
}

// --- snapshots and the merge ---------------------------------------------------------

// normalizeRemote is a remote issue in Delta Agent's terms: the title collapsed
// and clipped, the body trimmed with LF line ends, the labels cleaned the
// way the API cleans them, dropping what it would refuse.
func normalizeRemote(r issuetracker.RemoteIssue) trackerSnapshot {
	title := strings.Join(strings.Fields(r.Title), " ")
	if title == "" {
		title = "(untitled " + r.Key + ")"
	}
	if utf8.RuneCountInString(title) > maxIssueTitleRunes {
		title = string([]rune(title)[:maxIssueTitleRunes-1]) + "…"
	}
	body := clipIssueBody(strings.TrimSpace(strings.ReplaceAll(r.Body, "\r\n", "\n")))
	labels := []string{}
	seen := map[string]bool{}
	for _, l := range r.Labels {
		l = strings.Join(strings.Fields(l), " ")
		key := strings.ToLower(l)
		if l == "" || seen[key] || utf8.RuneCountInString(l) > issuespkg.MaxLabelRunes || len(labels) == issuespkg.MaxLabels {
			continue
		}
		seen[key] = true
		labels = append(labels, l)
	}
	return trackerSnapshot{Title: title, Body: body, Labels: labels, Status: r.StatusKey, Priority: r.Priority}
}

func parseSnapshot(raw string) trackerSnapshot {
	var s trackerSnapshot
	_ = json.Unmarshal([]byte(raw), &s)
	return s
}

func (s trackerSnapshot) encode() string {
	b, err := json.Marshal(s)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// sameLabels compares label sets ignoring case and order.
func sameLabels(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	norm := func(in []string) []string {
		out := make([]string, len(in))
		for i, s := range in {
			out[i] = strings.ToLower(s)
		}
		sort.Strings(out)
		return out
	}
	return equalStrings(norm(a), norm(b))
}

// remoteStatus is the Delta Agent status a remote state moves an issue to,
// given where it stands. GitHub, GitLab and Jira sync open and closed, so an
// open issue keeps its finer Delta Agent status and a reopened one goes back to
// the backlog.
func remoteStatus(provider string, r issuetracker.RemoteIssue, cur model.IssueStatus) model.IssueStatus {
	if provider == issuetracker.Linear {
		return r.Status
	}
	if r.Open {
		if cur.Closed() {
			return model.IssueBacklog
		}
		return cur
	}
	if cur.Closed() && (provider == issuetracker.GitLab || provider == issuetracker.Jira) {
		return cur // Both map done and cancelled to one closed state
	}
	return r.Status
}

// applyRemote adopts every field the tracker changed since snap. It returns
// the fields it changed on iss.
func applyRemote(provider string, hasPriority bool, iss *model.Issue, r issuetracker.RemoteIssue, snap trackerSnapshot, now time.Time) []string {
	n := normalizeRemote(r)
	var fields []string
	if n.Title != snap.Title && n.Title != iss.Title {
		iss.Title = n.Title
		fields = append(fields, "title")
	}
	if n.Body != snap.Body && n.Body != iss.Description {
		iss.Description = n.Body
		fields = append(fields, "description")
	}
	if !sameLabels(n.Labels, snap.Labels) && !sameLabels(n.Labels, iss.Labels) {
		iss.Labels = n.Labels
		fields = append(fields, "labels")
	}
	if hasPriority && n.Priority != snap.Priority && n.Priority != iss.Priority {
		iss.Priority = n.Priority
		fields = append(fields, "priority")
	}
	if n.Status != snap.Status {
		if to := remoteStatus(provider, r, iss.Status); to != "" && to != iss.Status {
			setIssueStatus(iss, to, now)
			fields = append(fields, "status")
		}
	}
	return fields
}

// --- sync ----------------------------------------------------------------------------

// SyncIssueTracker pulls the project's tracker now and retries pushes that
// failed before. Errors on single issues are reported in the result; only a
// tracker that cannot be reached at all is an error.
func (o *Orchestrator) SyncIssueTracker(ctx context.Context, projectID string) (*model.IssueTrackerSync, error) {
	o.trackerMu.Lock()
	defer o.trackerMu.Unlock()
	t, err := o.projectTracker(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !t.Enabled {
		return nil, conflict("the issue tracker is paused; enable it first")
	}
	res, err := o.syncTracker(ctx, *t)
	if err != nil {
		return nil, trackerErr(err)
	}
	return res, nil
}

// syncTracker runs one pull under trackerMu and records its outcome.
func (o *Orchestrator) syncTracker(ctx context.Context, t model.IssueTracker) (*model.IssueTrackerSync, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	now := time.Now().UTC()
	res := &model.IssueTrackerSync{Errors: []string{}, At: now}
	fail := func(err error) (*model.IssueTrackerSync, error) {
		_ = o.st.RecordIssueTrackerSync(ctx, t.ProjectID, nil, now, trackerErrorText(err))
		o.publishIssue(events.IssueUpdated, "")
		return nil, err
	}
	c, _, err := o.trackerClient(ctx, t)
	if err != nil {
		return fail(err)
	}
	var since time.Time
	if t.Cursor != nil {
		since = *t.Cursor
	}
	remote, err := c.List(ctx, since)
	if err != nil {
		return fail(err)
	}
	cursor := since
	note := func(format string, args ...any) {
		if len(res.Errors) < maxTrackerErrors {
			res.Errors = append(res.Errors, fmt.Sprintf(format, args...))
		}
	}
	for _, r := range remote {
		if ctx.Err() != nil {
			break
		}
		if r.UpdatedAt.After(cursor) {
			cursor = r.UpdatedAt
		}
		local, err := o.st.GetIssueByExternal(ctx, t.ProjectID, t.Provider, r.ID)
		switch {
		case err == nil:
			changed, err := o.pullIssue(ctx, c, local.ID, r)
			if err != nil {
				note("%s: %v", r.Key, err)
			} else if changed {
				res.Updated++
			}
		case errors.Is(err, store.ErrNotFound):
			if !t.Import || !r.Open {
				continue
			}
			if err := o.importIssue(ctx, c, t, r); err != nil {
				note("%s: %v", r.Key, err)
			} else {
				res.Imported++
			}
		default:
			note("%s: %v", r.Key, err)
		}
	}
	// Comments the tracker changed since the last pull.
	if ctx.Err() == nil {
		n, errs := o.pullComments(ctx, c, t)
		res.Comments += n
		for _, err := range errs {
			note("%v", err)
		}
	}
	// Pushes that failed earlier get another try now.
	for _, id := range o.takeTrackerRetries(t.ProjectID) {
		pushed, err := o.pushIssue(ctx, c, t, id.issueID, id.create, false)
		if err != nil {
			o.retryTrackerPush(t.ProjectID, id.issueID, id.create)
			note("push %s: %s", id.issueID, trackerErrorText(err))
			continue
		}
		if pushed {
			res.Pushed++
		}
	}
	// Comments written in Delta Agent that have not reached the tracker yet.
	if ctx.Err() == nil {
		n, errs := o.pushPendingComments(ctx, c, t)
		res.Pushed += n
		for _, err := range errs {
			note("%v", err)
		}
	}
	var cur *time.Time
	if !cursor.IsZero() {
		cur = &cursor
	}
	summary := ""
	if len(res.Errors) > 0 {
		summary = res.Errors[0]
		if len(res.Errors) > 1 {
			summary += fmt.Sprintf(" (and %d more)", len(res.Errors)-1)
		}
	}
	if err := o.st.RecordIssueTrackerSync(ctx, t.ProjectID, cur, now, summary); err != nil {
		o.log.Warn("issue tracker: record sync", "project", t.ProjectID, "err", err)
	}
	if res.Imported+res.Updated+res.Pushed+res.Comments > 0 {
		o.issueTimeline(ctx, "", "issue.tracker_sync", map[string]any{
			"project": t.ProjectID, "imported": res.Imported, "updated": res.Updated, "pushed": res.Pushed,
			"comments": res.Comments,
		})
	}
	o.publishIssue(events.IssueUpdated, "")
	return res, nil
}

// pullIssue applies one remote issue to its linked Delta Agent issue and
// records the new snapshot. changed reports a Delta Agent field moved.
func (o *Orchestrator) pullIssue(ctx context.Context, c issuetracker.Client, issueID string, r issuetracker.RemoteIssue) (bool, error) {
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	iss, err := o.st.GetIssue(ctx, issueID)
	if err != nil {
		return false, err
	}
	if iss.External == nil {
		return false, nil
	}
	now := time.Now().UTC()
	from := iss.Status
	snap := parseSnapshot(iss.External.Snapshot)
	if onlyReflowed(c.Provider(), iss, normalizeRemote(r).Body, snap.Body) {
		r.Body = snap.Body
	}
	fields := applyRemote(c.Provider(), c.HasPriority(), iss, r, snap, now)
	if len(fields) > 0 {
		iss.UpdatedAt = now
		if _, err := o.st.UpdateIssue(ctx, *iss); err != nil {
			return false, err
		}
		o.issueTimeline(ctx, iss.ID, "issue.updated", map[string]any{"fields": fields, "by": "tracker", "key": r.Key})
		if iss.Status != from {
			o.issueTimeline(ctx, iss.ID, "issue.status", map[string]any{"from": from, "to": iss.Status, "by": "tracker"})
		}
	}
	ext := *iss.External
	ext.Snapshot = normalizeRemote(r).encode()
	ext.SyncedAt = &now
	if r.Key != "" {
		ext.Key = r.Key
	}
	if r.URL != "" {
		ext.URL = r.URL
	}
	if err := o.st.SetIssueExternal(ctx, iss.ID, &ext); err != nil {
		return false, err
	}
	if len(fields) > 0 {
		o.publishIssue(events.IssueUpdated, iss.ID)
	}
	return len(fields) > 0, nil
}

// importIssue files a remote issue in Delta Agent, linked to it.
func (o *Orchestrator) importIssue(ctx context.Context, c issuetracker.Client, t model.IssueTracker, r issuetracker.RemoteIssue) error {
	n := normalizeRemote(r)
	now := time.Now().UTC()
	status := t.ImportStatus
	if c.Provider() == issuetracker.Linear && r.Status != "" {
		status = r.Status
	}
	in := IssueInput{
		Title: &n.Title, Description: &n.Body, Labels: &n.Labels, Status: &status,
		source: model.IssueSourceTracker,
		external: &model.IssueExternal{
			Provider: t.Provider, ID: r.ID, Key: r.Key, URL: r.URL,
			SyncedAt: &now, Snapshot: n.encode(),
		},
	}
	if c.HasPriority() {
		priority := n.Priority
		in.Priority = &priority
	}
	iss, created, err := o.createIssue(ctx, t.ProjectID, in)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			return nil // a concurrent pull imported it
		}
		return err
	}
	if created {
		o.issueTimeline(ctx, iss.ID, "issue.external_linked", map[string]any{
			"provider": t.Provider, "key": r.Key, "url": r.URL, "imported": true,
		})
		if _, err := o.pullIssueComments(ctx, c, t.Provider, iss.ID); err != nil {
			return fmt.Errorf("imported, but its comments: %s", trackerErrorText(err))
		}
	}
	return nil
}

// pushIssue sends one issue to the tracker: creates it there when it has no
// link and create allows it, or sends the fields changed since the snapshot.
// pushed reports a call that changed the tracker.
//
// A field an agent changed is held (model.Issue.ActiveHeldFields): the
// automatic push leaves it out, and does not create an issue that has one,
// so text an agent wrote never reaches the tracker under the operator's
// token by itself. human is the explicit push from the human: it sends
// everything and then releases the holds on what it sent.
func (o *Orchestrator) pushIssue(ctx context.Context, c issuetracker.Client, t model.IssueTracker, issueID string, create, human bool) (bool, error) {
	iss, err := o.st.GetIssue(ctx, issueID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if iss.ProjectID != t.ProjectID {
		return false, nil
	}
	if iss.External == nil {
		if !create || !t.Export || iss.Status.Parked() || iss.Status.Closed() || iss.Source == model.IssueSourceTracker {
			return false, nil
		}
		if !human && len(iss.ActiveHeldFields()) > 0 {
			return false, nil
		}
		if err := o.createRemote(ctx, c, t, iss); err != nil {
			return true, err
		}
		if human {
			o.releaseTrackerHeld(ctx, iss)
		}
		return true, nil
	}
	if iss.External.Provider != t.Provider {
		return false, nil
	}
	snap := parseSnapshot(iss.External.Snapshot)
	key, err := c.StatusKey(ctx, iss.Status)
	if err != nil {
		return false, err
	}
	held := map[string]bool{}
	if !human {
		for _, f := range iss.ActiveHeldFields() {
			held[f] = true
		}
	}
	var f issuetracker.Fields
	var fields []string
	next := snap
	// Compared and recorded as sent: masked, and without the images of an
	// Agent-filed issue. A row or snapshot from before masking then differs
	// only where a value was, and once; an image someone added in the tracker
	// stays there until the description changes here.
	m := trackerMasker(c)
	title, body := m.Mask(iss.Title), trackerBody(t.Provider, iss.Source, m.Mask(iss.Description))
	if title != m.Mask(snap.Title) && !held["title"] {
		f.Title, next.Title = &title, title
		fields = append(fields, "title")
	}
	if body != trackerBody(t.Provider, iss.Source, m.Mask(snap.Body)) && !held["description"] {
		f.Body, next.Body = &body, body
		fields = append(fields, "description")
	}
	if !sameLabels(iss.Labels, snap.Labels) && !held["labels"] {
		labels := append([]string{}, iss.Labels...)
		f.Labels, next.Labels = &labels, labels
		fields = append(fields, "labels")
	}
	if c.HasPriority() && iss.Priority != snap.Priority && !held["priority"] {
		f.Priority, next.Priority = &iss.Priority, iss.Priority
		fields = append(fields, "priority")
	}
	if key != "" && key != snap.Status {
		status := iss.Status
		f.Status, next.Status = &status, key
		fields = append(fields, "status")
	}
	if f.Empty() {
		if human {
			// Nothing differs from the tracker: what was held is there already.
			o.releaseTrackerHeld(ctx, iss)
		}
		n, err := o.pushComments(ctx, c, t, iss)
		return n > 0, err
	}
	r, err := c.Update(ctx, iss.External.ID, f)
	if errors.Is(err, issuetracker.ErrNotFound) {
		// Deleted or moved away in the tracker: keep the issue, drop the link.
		if err := o.st.SetIssueExternal(ctx, iss.ID, nil); err != nil {
			return false, err
		}
		reason, reasonMsg := msgUnlinkedGone.Say(nil)
		o.issueTimeline(ctx, iss.ID, "issue.external_unlinked", map[string]any{
			"provider": t.Provider, "key": iss.External.Key, "reason": reason, "reason_msg": reasonMsg,
		})
		o.publishIssue(events.IssueUpdated, iss.ID)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The snapshot records what was sent, not what came back: a tracker that
	// rewrites the text (Linear's markdown) then shows as a remote change on
	// the next pull, which Delta Agent adopts once, and the two settle.
	now := time.Now().UTC()
	ext := *iss.External
	ext.Snapshot = next.encode()
	ext.SyncedAt = &now
	if r.URL != "" {
		ext.URL = r.URL
	}
	if err := o.st.SetIssueExternal(ctx, iss.ID, &ext); err != nil {
		return false, err
	}
	pushedEvent := map[string]any{"provider": t.Provider, "key": ext.Key, "fields": fields}
	if human {
		pushedEvent["by"] = "human"
		o.releaseTrackerHeld(ctx, iss)
	}
	o.issueTimeline(ctx, iss.ID, "issue.external_pushed", pushedEvent)
	o.publishIssue(events.IssueUpdated, iss.ID)
	iss.External = &ext
	if _, err := o.pushComments(ctx, c, t, iss); err != nil {
		return true, err
	}
	return true, nil
}

// releaseTrackerHeld drops the holds the human's push just sent, and any
// hold no longer in force. A field an agent changed again while the push
// was on its way keeps its hold.
func (o *Orchestrator) releaseTrackerHeld(ctx context.Context, sent *model.Issue) {
	if len(sent.TrackerHeld) == 0 {
		return
	}
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	cur, err := o.st.GetIssue(ctx, sent.ID)
	if err != nil || len(cur.TrackerHeld) == 0 {
		return
	}
	held := make(map[string]string, len(cur.TrackerHeld))
	for f, h := range cur.TrackerHeld {
		if h != model.IssueFieldHash(cur, f) || h == model.IssueFieldHash(sent, f) {
			continue
		}
		held[f] = h
	}
	if len(held) == len(cur.TrackerHeld) {
		return
	}
	if err := o.st.SetIssueTrackerHeld(ctx, cur.ID, held); err != nil {
		o.log.Warn("issue tracker: release held fields", "issue", cur.ID, "err", err)
		return
	}
	o.publishIssue(events.IssueUpdated, cur.ID)
}

func (o *Orchestrator) createRemote(ctx context.Context, c issuetracker.Client, t model.IssueTracker, iss *model.Issue) error {
	key, err := c.StatusKey(ctx, iss.Status)
	if err != nil {
		return err
	}
	labels := append([]string{}, iss.Labels...)
	status := iss.Status
	m := trackerMasker(c)
	title, body := m.Mask(iss.Title), trackerBody(t.Provider, iss.Source, m.Mask(iss.Description))
	f := issuetracker.Fields{Title: &title, Body: &body, Labels: &labels, Status: &status}
	snap := trackerSnapshot{Title: title, Body: body, Labels: labels, Status: key}
	// Jira creates in the workflow's initial state. If the human exports
	// a closed issue, save its identity before attempting the transition.
	closeAfterCreate := t.Provider == issuetracker.Jira && status.Closed()
	if closeAfterCreate {
		f.Status = nil
		snap.Status, err = c.StatusKey(ctx, model.IssueTodo)
		if err != nil {
			return err
		}
	}
	if c.HasPriority() {
		f.Priority, snap.Priority = &iss.Priority, iss.Priority
	}
	r, err := c.Create(ctx, f)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ext := &model.IssueExternal{Provider: t.Provider, ID: r.ID, Key: r.Key, URL: r.URL, SyncedAt: &now, Snapshot: snap.encode()}
	if err := o.st.SetIssueExternal(ctx, iss.ID, ext); err != nil {
		return err
	}
	o.issueTimeline(ctx, iss.ID, "issue.external_linked", map[string]any{
		"provider": t.Provider, "key": r.Key, "url": r.URL, "created": true,
	})
	o.publishIssue(events.IssueUpdated, iss.ID)
	// Comments written before the export follow it; one that fails stays
	// pending for the next sync.
	iss.External = ext
	if closeAfterCreate {
		if _, err := c.Update(ctx, r.ID, issuetracker.Fields{Status: &status}); err != nil {
			o.retryTrackerPush(t.ProjectID, iss.ID, false)
			return err
		}
		snap.Status = key
		ext.Snapshot = snap.encode()
		if err := o.st.SetIssueExternal(ctx, iss.ID, ext); err != nil {
			return err
		}
	}
	if _, err := o.pushComments(ctx, c, t, iss); err != nil {
		o.log.Info("issue tracker: comments after export, will retry", "issue", iss.ID, "err", trackerErrorText(err))
	}
	return nil
}

// IssueExternalAction pushes, links or unlinks one issue now.
func (o *Orchestrator) IssueExternalAction(ctx context.Context, projectID, ref string, in IssueExternalInput) (*model.IssueDetail, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "unlink" {
		if iss.External == nil {
			return o.issueDetail(ctx, iss)
		}
		o.trackerMu.Lock()
		err := o.st.SetIssueExternal(ctx, iss.ID, nil)
		o.trackerMu.Unlock()
		if err != nil {
			return nil, err
		}
		reason, reasonMsg := msgUnlinkedByHuman.Say(nil)
		o.issueTimeline(ctx, iss.ID, "issue.external_unlinked", map[string]any{
			"provider": iss.External.Provider, "key": iss.External.Key, "reason": reason, "reason_msg": reasonMsg,
		})
		o.publishIssue(events.IssueUpdated, iss.ID)
		return o.GetIssue(ctx, "", iss.ID)
	}
	if action != "push" && action != "link" {
		return nil, fmt.Errorf("%w: action must be push, link or unlink", ErrInvalid)
	}
	o.trackerMu.Lock()
	defer o.trackerMu.Unlock()
	// The tracker may have changed while this action waited for the lock.
	iss, err = o.st.GetIssue(ctx, iss.ID)
	if err != nil {
		return nil, err
	}
	t, err := o.projectTracker(ctx, iss.ProjectID)
	if err != nil {
		return nil, err
	}
	if !t.Enabled {
		return nil, conflict("the issue tracker is paused; enable it first")
	}
	c, _, err := o.trackerClient(ctx, *t)
	if err != nil {
		return nil, trackerErr(err)
	}
	switch action {
	case "push":
		if iss.External == nil {
			if iss.Status.Parked() {
				return nil, conflict("issue %s is in %s; accept it before sending it to the tracker", iss.Identifier, iss.Status)
			}
			if err := o.createRemote(ctx, c, *t, iss); err != nil {
				return nil, trackerErr(err)
			}
			o.releaseTrackerHeld(ctx, iss)
		} else if _, err := o.pushIssue(ctx, c, *t, iss.ID, false, true); err != nil {
			return nil, trackerErr(err)
		}
	case "link":
		if iss.External != nil {
			return nil, conflict("issue %s is already linked to %s; unlink it first", iss.Identifier, iss.External.Key)
		}
		r, err := c.Get(ctx, in.Ref)
		if err != nil {
			return nil, trackerErr(err)
		}
		if other, err := o.st.GetIssueByExternal(ctx, iss.ProjectID, t.Provider, r.ID); err == nil {
			return nil, conflict("%s is already linked to %s", r.Key, other.Identifier)
		}
		// Linking adopts the tracker's fields: an empty snapshot makes every
		// remote field count as changed there.
		now := time.Now().UTC()
		ext := &model.IssueExternal{Provider: t.Provider, ID: r.ID, Key: r.Key, URL: r.URL, SyncedAt: &now, Snapshot: "{}"}
		if err := o.st.SetIssueExternal(ctx, iss.ID, ext); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return nil, conflict("%s is already linked to another issue", r.Key)
			}
			return nil, err
		}
		o.issueTimeline(ctx, iss.ID, "issue.external_linked", map[string]any{
			"provider": t.Provider, "key": r.Key, "url": r.URL,
		})
		if _, err := o.pullIssue(ctx, c, iss.ID, *r); err != nil {
			return nil, err
		}
		// The link stands even when the comments fail: the history can be
		// read again by relinking, and a pending comment goes with the next
		// sync.
		if _, err := o.pullIssueComments(ctx, c, t.Provider, iss.ID); err != nil {
			o.log.Info("issue tracker: comments of a linked issue", "issue", iss.ID, "err", trackerErrorText(err))
		}
		if linked, err := o.st.GetIssue(ctx, iss.ID); err == nil {
			if _, err := o.pushComments(ctx, c, *t, linked); err != nil {
				o.log.Info("issue tracker: comments after link, will retry", "issue", iss.ID, "err", trackerErrorText(err))
			}
		}
		o.publishIssue(events.IssueUpdated, iss.ID)
	}
	return o.GetIssue(ctx, "", iss.ID)
}

// --- the push queue and the loop -------------------------------------------------

type trackerPush struct {
	issueID string
	create  bool
}

// noteIssueTracker queues an issue for its tracker after a local change.
// create allows exporting an issue that has no link yet: a new issue the
// human filed, or one accepted from triage or deferred. It only takes a leaf lock, so it
// is safe under issueMu.
func (o *Orchestrator) noteIssueTracker(issueID string, create bool) {
	if issueID == "" {
		return
	}
	o.trackerQMu.Lock()
	if o.trackerDirty == nil {
		o.trackerDirty = make(map[string]bool)
	}
	o.trackerDirty[issueID] = o.trackerDirty[issueID] || create
	o.trackerQMu.Unlock()
	select {
	case o.trackerKick <- struct{}{}:
	default:
	}
}

// kickTrackerSync asks the loop to pull one project soon.
func (o *Orchestrator) kickTrackerSync(projectID string) {
	o.trackerQMu.Lock()
	if o.trackerDue == nil {
		o.trackerDue = make(map[string]bool)
	}
	o.trackerDue[projectID] = true
	o.trackerQMu.Unlock()
	select {
	case o.trackerKick <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) retryTrackerPush(projectID, issueID string, create bool) {
	o.trackerQMu.Lock()
	if o.trackerRetry == nil {
		o.trackerRetry = make(map[string]map[string]bool)
	}
	if o.trackerRetry[projectID] == nil {
		o.trackerRetry[projectID] = make(map[string]bool)
	}
	o.trackerRetry[projectID][issueID] = o.trackerRetry[projectID][issueID] || create
	o.trackerQMu.Unlock()
}

func (o *Orchestrator) takeTrackerRetries(projectID string) []trackerPush {
	o.trackerQMu.Lock()
	set := o.trackerRetry[projectID]
	delete(o.trackerRetry, projectID)
	o.trackerQMu.Unlock()
	out := make([]trackerPush, 0, len(set))
	for id, create := range set {
		out = append(out, trackerPush{issueID: id, create: create})
	}
	return out
}

// startTrackerLoop runs pushes and periodic pulls from construction until
// Close.
func (o *Orchestrator) startTrackerLoop() {
	o.trackerOnce.Do(func() {
		go func() {
			tick := time.NewTicker(trackerTick)
			defer tick.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.trackerKick:
					o.FlushIssueTrackers(o.schedCtx)
				case <-tick.C:
					o.syncDueTrackers(o.schedCtx)
				}
			}
		}()
	})
}

// FlushIssueTrackers sends every queued push and runs every requested pull.
// The loop calls it; tests call it to drain synchronously.
//
// The queues are taken under trackerMu, which the flush holds until its
// work is done. So when FlushIssueTrackers returns, every push and pull
// queued before the call has been tried, by this flush or by one the loop
// was already running. If the queues were taken before the lock, a flush
// could find them empty while the loop still held their work, and return
// before that work went out.
func (o *Orchestrator) FlushIssueTrackers(ctx context.Context) {
	if o.Offline() {
		return
	}
	o.trackerMu.Lock()
	defer o.trackerMu.Unlock()
	o.trackerQMu.Lock()
	dirty, due := o.trackerDirty, o.trackerDue
	o.trackerDirty, o.trackerDue = nil, nil
	o.trackerQMu.Unlock()

	type project struct {
		t *model.IssueTracker
		c issuetracker.Client
	}
	projects := map[string]*project{}
	trackerOf := func(projectID string) *project {
		if p, ok := projects[projectID]; ok {
			return p
		}
		p := &project{}
		projects[projectID] = p
		t, err := o.st.GetIssueTracker(ctx, projectID)
		if err != nil || !t.Enabled {
			return p
		}
		c, _, err := o.trackerClient(ctx, *t)
		if err != nil {
			o.log.Debug("issue tracker: client", "project", projectID, "err", trackerErrorText(err))
			p.t = t // keep the tracker so the push is retried
			return p
		}
		p.t, p.c = t, c
		return p
	}

	for issueID, create := range dirty {
		if ctx.Err() != nil {
			return
		}
		iss, err := o.st.GetIssue(ctx, issueID)
		if err != nil {
			continue
		}
		p := trackerOf(iss.ProjectID)
		if p.t == nil {
			continue
		}
		if p.c == nil {
			o.retryTrackerPush(iss.ProjectID, issueID, create)
			continue
		}
		if _, err := o.pushIssue(ctx, p.c, *p.t, issueID, create, false); err != nil {
			o.log.Info("issue tracker: push failed, will retry", "issue", issueID, "err", trackerErrorText(err))
			o.retryTrackerPush(iss.ProjectID, issueID, create)
		}
	}
	for projectID := range due {
		if ctx.Err() != nil {
			return
		}
		t, err := o.st.GetIssueTracker(ctx, projectID)
		if err != nil || !t.Enabled {
			continue
		}
		if _, err := o.syncTracker(ctx, *t); err != nil {
			o.log.Info("issue tracker: sync failed", "project", projectID, "err", trackerErrorText(err))
		}
	}
}

// syncDueTrackers pulls every enabled tracker whose last sync is older than
// the interval.
func (o *Orchestrator) syncDueTrackers(ctx context.Context) {
	if o.Offline() {
		return
	}
	trackers, err := o.st.ListIssueTrackers(ctx)
	if err != nil {
		o.log.Debug("issue tracker: list", "err", err)
		return
	}
	now := time.Now()
	for _, t := range trackers {
		if !t.Enabled || (t.LastSyncAt != nil && now.Sub(*t.LastSyncAt) < trackerSyncInterval) {
			continue
		}
		o.kickTrackerSync(t.ProjectID)
	}
}
