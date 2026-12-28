package orchestrator

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeTracker is an in-memory GitHub-like tracker: open, done (completed) or
// cancelled (not planned), no priority.
type fakeTracker struct {
	mu      sync.Mutex
	issues  map[string]*issuetracker.RemoteIssue
	next    int
	clock   time.Time
	updates []issuetracker.Fields
	creates int
	token   string

	comments    []issuetracker.RemoteComment
	nextComment int
	// failComments makes AddComment fail, as an unreachable tracker would.
	failComments bool
	// commentGate holds AddComment until closed, so a test can inspect the
	// local state before the background push reaches the tracker.
	commentGate <-chan struct{}
}

func newFakeTracker() *fakeTracker {
	return &fakeTracker{issues: map[string]*issuetracker.RemoteIssue{}, next: 1,
		clock: time.Now().UTC().Truncate(time.Second)}
}

func (f *fakeTracker) tick() time.Time {
	f.clock = f.clock.Add(time.Minute)
	return f.clock
}

// add files a remote issue as someone working in the tracker would.
func (f *fakeTracker) add(title, body string, open bool, labels ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := strconv.Itoa(f.next)
	f.next++
	r := &issuetracker.RemoteIssue{ID: id, Key: "#" + id, URL: "https://example.test/issues/" + id,
		Title: title, Body: body, Labels: append([]string{}, labels...), Open: open, UpdatedAt: f.tick()}
	if !open {
		r.Status = model.IssueDone
	}
	r.StatusKey = fakeKey(r.Status)
	f.issues[id] = r
	return id
}

// edit changes a remote issue in the tracker.
func (f *fakeTracker) edit(id string, fn func(r *issuetracker.RemoteIssue)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.issues[id]
	fn(r)
	r.StatusKey = fakeKey(r.Status)
	r.UpdatedAt = f.tick()
}

func (f *fakeTracker) get(id string) issuetracker.RemoteIssue {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.issues[id]
}

func fakeKey(s model.IssueStatus) string {
	switch s {
	case model.IssueDone, model.IssueCancelled:
		return string(s)
	}
	return "open"
}

func (f *fakeTracker) Provider() string  { return issuetracker.GitHub }
func (f *fakeTracker) HasPriority() bool { return false }
func (f *fakeTracker) StatusKey(_ context.Context, s model.IssueStatus) (string, error) {
	return fakeKey(s), nil
}
func (f *fakeTracker) Check(context.Context) error { return nil }

func (f *fakeTracker) List(_ context.Context, since time.Time) ([]issuetracker.RemoteIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []issuetracker.RemoteIssue
	for i := 1; i < f.next; i++ {
		r, ok := f.issues[strconv.Itoa(i)]
		if !ok {
			continue
		}
		if (since.IsZero() && r.Open) || (!since.IsZero() && !r.UpdatedAt.Before(since)) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (f *fakeTracker) Get(_ context.Context, ref string) (*issuetracker.RemoteIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(ref) > 0 && ref[0] == '#' {
		ref = ref[1:]
	}
	r, ok := f.issues[ref]
	if !ok {
		return nil, issuetracker.ErrNotFound
	}
	c := *r
	return &c, nil
}

func (f *fakeTracker) apply(r *issuetracker.RemoteIssue, in issuetracker.Fields) {
	if in.Title != nil {
		r.Title = *in.Title
	}
	if in.Body != nil {
		r.Body = *in.Body
	}
	if in.Labels != nil {
		r.Labels = append([]string{}, (*in.Labels)...)
	}
	if in.Status != nil {
		r.Open = !in.Status.Closed()
		r.Status = ""
		if !r.Open {
			r.Status = *in.Status
		}
	}
	r.StatusKey = fakeKey(r.Status)
	r.UpdatedAt = f.tick()
}

func (f *fakeTracker) Create(_ context.Context, in issuetracker.Fields) (*issuetracker.RemoteIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := strconv.Itoa(f.next)
	f.next++
	r := &issuetracker.RemoteIssue{ID: id, Key: "#" + id, URL: "https://example.test/issues/" + id, Open: true, Labels: []string{}}
	f.apply(r, in)
	f.issues[id] = r
	f.creates++
	c := *r
	return &c, nil
}

func (f *fakeTracker) Update(_ context.Context, id string, in issuetracker.Fields) (*issuetracker.RemoteIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return nil, issuetracker.ErrNotFound
	}
	f.apply(r, in)
	f.updates = append(f.updates, in)
	c := *r
	return &c, nil
}

// comment adds a comment in the tracker as someone working there would.
func (f *fakeTracker) comment(issueID, author, body string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addCommentLocked(issueID, author, body).ID
}

func (f *fakeTracker) addCommentLocked(issueID, author, body string) issuetracker.RemoteComment {
	f.nextComment++
	at := f.tick()
	id := strconv.Itoa(1000 + f.nextComment)
	rc := issuetracker.RemoteComment{ID: id, IssueID: issueID, Author: author, Body: body,
		URL: "https://example.test/issues/" + issueID + "#issuecomment-" + id, CreatedAt: at, UpdatedAt: at}
	f.comments = append(f.comments, rc)
	return rc
}

func (f *fakeTracker) editComment(id, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.comments {
		if f.comments[i].ID == id {
			f.comments[i].Body = body
			f.comments[i].UpdatedAt = f.tick()
		}
	}
}

func (f *fakeTracker) commentsOn(issueID string) []issuetracker.RemoteComment {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []issuetracker.RemoteComment
	for _, rc := range f.comments {
		if rc.IssueID == issueID {
			out = append(out, rc)
		}
	}
	return out
}

func (f *fakeTracker) Comments(_ context.Context, since time.Time) ([]issuetracker.RemoteComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []issuetracker.RemoteComment
	for _, rc := range f.comments {
		if !rc.UpdatedAt.Before(since) {
			out = append(out, rc)
		}
	}
	return out, nil
}

func (f *fakeTracker) IssueComments(_ context.Context, issueID string) ([]issuetracker.RemoteComment, error) {
	if _, err := f.Get(context.Background(), issueID); err != nil {
		return nil, err
	}
	return f.commentsOn(issueID), nil
}

// holdComments blocks AddComment until the returned release func is called.
func (f *fakeTracker) holdComments() func() {
	gate := make(chan struct{})
	f.mu.Lock()
	f.commentGate = gate
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.commentGate = nil
			f.mu.Unlock()
			close(gate)
		})
	}
}

func (f *fakeTracker) AddComment(ctx context.Context, issueID, body string) (*issuetracker.RemoteComment, error) {
	f.mu.Lock()
	gate := f.commentGate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failComments {
		return nil, errors.New("tracker unreachable")
	}
	if _, ok := f.issues[issueID]; !ok {
		return nil, issuetracker.ErrNotFound
	}
	rc := f.addCommentLocked(issueID, "operator", body)
	return &rc, nil
}

func (f *fakeTracker) lastUpdate(t *testing.T) issuetracker.Fields {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updates) == 0 {
		t.Fatal("tracker got no update")
	}
	return f.updates[len(f.updates)-1]
}

func fakeUpdates(f *fakeTracker) []issuetracker.Fields {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]issuetracker.Fields{}, f.updates...)
}

func (f *fakeTracker) updateCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.updates)
}

// withFakeTracker links a new project to a fake GitHub tracker through the
// gh login fallback.
func withFakeTracker(t *testing.T, export bool) (*Orchestrator, *fakeTracker, string) {
	t.Helper()
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Tracked", t.TempDir())
	return o, trackProject(t, o, project.ID, export), project.ID
}

// trackProject links a project to a fake GitHub tracker.
func trackProject(t *testing.T, o *Orchestrator, project string, export bool) *fakeTracker {
	t.Helper()
	fake := newFakeTracker()
	o.trackerNew = func(cfg issuetracker.Config) (issuetracker.Client, error) {
		fake.mu.Lock()
		fake.token = cfg.Token
		fake.mu.Unlock()
		return fake, nil
	}
	o.trackerCLIToken = func(_ context.Context, name string, _ ...string) (string, error) {
		if name != "gh" {
			return "", errors.New("unexpected cli " + name)
		}
		return "gh-token", nil
	}
	provider, repo := "github", "acme/app"
	if _, err := o.SetIssueTracker(context.Background(), project, IssueTrackerInput{
		Provider: &provider, Repo: &repo, Export: &export,
	}); err != nil {
		t.Fatalf("SetIssueTracker: %v", err)
	}
	// SetIssueTracker asked for a first pull; run it now so tests start clean.
	o.FlushIssueTrackers(context.Background())
	return fake
}

func mustSync(t *testing.T, o *Orchestrator, projectID string) *model.IssueTrackerSync {
	t.Helper()
	res, err := o.SyncIssueTracker(context.Background(), projectID)
	if err != nil {
		t.Fatalf("SyncIssueTracker: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("sync errors: %v", res.Errors)
	}
	return res
}

func issueByKey(t *testing.T, o *Orchestrator, projectID, id string) *model.Issue {
	t.Helper()
	iss, err := o.st.GetIssueByExternal(context.Background(), projectID, issuetracker.GitHub, id)
	if err != nil {
		t.Fatalf("GetIssueByExternal %s: %v", id, err)
	}
	return iss
}

func TestIssueTrackerSettingsValidate(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "P", t.TempDir())
	linear, team := "linear", "eng"
	if _, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: &linear, Repo: &team}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("linear without a secret err = %v, want ErrInvalid", err)
	}
	missing := "LINEAR_KEY"
	if _, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: &linear, Repo: &team, TokenSecret: &missing}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown secret err = %v, want ErrInvalid", err)
	}
	gh, bad := "github", "not-a-repo"
	if _, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: &gh, Repo: &bad}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad repo err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateSecret(ctx, project.ID, SecretInput{Name: strp("LINEAR_KEY"), Value: strp("lin_api_secret")}); err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	// SetIssueTracker asks the tracker loop for a first pull, so the loop
	// builds a client too, concurrently with TestIssueTracker below.
	var (
		tokenMu  sync.Mutex
		gotToken string
	)
	o.trackerNew = func(cfg issuetracker.Config) (issuetracker.Client, error) {
		tokenMu.Lock()
		gotToken = cfg.Token
		tokenMu.Unlock()
		return newFakeTracker(), nil
	}
	view, err := o.SetIssueTracker(ctx, project.ID, IssueTrackerInput{Provider: &linear, Repo: &team, TokenSecret: &missing})
	if err != nil {
		t.Fatalf("SetIssueTracker: %v", err)
	}
	if view.Tracker.Repo != "ENG" || !view.Tracker.Import || view.Tracker.Export || view.Tracker.ImportStatus != model.IssueBacklog {
		t.Fatalf("tracker = %+v", view.Tracker)
	}
	check, err := o.TestIssueTracker(ctx, project.ID)
	if err != nil || !check.OK || check.Auth != "secret" {
		t.Fatalf("check = %+v, %v", check, err)
	}
	tokenMu.Lock()
	token := gotToken
	tokenMu.Unlock()
	if token != "lin_api_secret" {
		t.Fatalf("token = %q, want the secret's value", token)
	}
}

func TestIssueTrackerImportAndPull(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	a := fake.add("Crash on start", "Steps:\r\n1. run", true, "bug")
	b := fake.add("Docs", "", true)
	fake.add("Old closed", "", false)

	res := mustSync(t, o, projectID)
	if res.Imported != 2 {
		t.Fatalf("imported = %d, want 2", res.Imported)
	}
	ia := issueByKey(t, o, projectID, a)
	if ia.Source != model.IssueSourceTracker || ia.Status != model.IssueBacklog || ia.Description != "Steps:\n1. run" ||
		len(ia.Labels) != 1 || ia.External.Key != "#"+a {
		t.Fatalf("imported issue = %+v ext %+v", ia, ia.External)
	}
	if fake.creates != 0 || fake.updateCount() != 0 {
		t.Fatalf("an import pushed: creates %d updates %d", fake.creates, fake.updateCount())
	}

	// The tracker renames and closes a; nothing local changed.
	fake.edit(a, func(r *issuetracker.RemoteIssue) {
		r.Title = "Crash on cold start"
		r.Open = false
		r.Status = model.IssueDone
	})
	fake.edit(b, func(r *issuetracker.RemoteIssue) { r.Open = false; r.Status = model.IssueCancelled })
	res = mustSync(t, o, projectID)
	if res.Updated != 2 || res.Imported != 0 {
		t.Fatalf("second sync = %+v", res)
	}
	ia = issueByKey(t, o, projectID, a)
	if ia.Title != "Crash on cold start" || ia.Status != model.IssueDone || ia.CompletedAt == nil {
		t.Fatalf("pulled issue = %+v", ia)
	}
	if ib := issueByKey(t, o, projectID, b); ib.Status != model.IssueCancelled {
		t.Fatalf("b status = %s", ib.Status)
	}
	// Reopened in the tracker: back to the backlog.
	fake.edit(a, func(r *issuetracker.RemoteIssue) { r.Open = true; r.Status = "" })
	mustSync(t, o, projectID)
	if ia = issueByKey(t, o, projectID, a); ia.Status != model.IssueBacklog {
		t.Fatalf("reopened status = %s", ia.Status)
	}
	o.FlushIssueTrackers(ctx)
	if fake.updateCount() != 0 {
		t.Fatalf("pulled changes were echoed back: %d updates", fake.updateCount())
	}
}

func TestIssueTrackerThreeWayMerge(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Original", "Body", true)
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)

	// The human edits the description and starts work in Delta Agent...
	if _, err := o.UpdateIssue(ctx, projectID, local.ID, IssueInput{Description: strp("Body, refined"), Status: issueStatusp(model.IssueInProgress)}); err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	// ...while someone renames it in the tracker before the push went out.
	fake.edit(id, func(r *issuetracker.RemoteIssue) { r.Title = "Renamed upstream" })
	mustSync(t, o, projectID)
	got := issueByKey(t, o, projectID, id)
	if got.Title != "Renamed upstream" || got.Description != "Body, refined" || got.Status != model.IssueInProgress {
		t.Fatalf("after pull = %q / %q / %s", got.Title, got.Description, got.Status)
	}
	o.FlushIssueTrackers(ctx)
	u := fake.lastUpdate(t)
	if u.Title != nil || u.Body == nil || *u.Body != "Body, refined" || u.Status != nil {
		t.Fatalf("push = %+v: want only the description (in_progress is still open)", u)
	}
	if r := fake.get(id); r.Title != "Renamed upstream" || r.Body != "Body, refined" {
		t.Fatalf("remote = %+v", r)
	}
	// Closing in Delta Agent closes it there.
	if _, err := o.UpdateIssue(ctx, projectID, local.ID, IssueInput{Status: issueStatusp(model.IssueCancelled)}); err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	o.FlushIssueTrackers(ctx)
	if r := fake.get(id); r.Open || r.Status != model.IssueCancelled {
		t.Fatalf("remote after close = %+v", r)
	}
	n := fake.updateCount()
	mustSync(t, o, projectID)
	o.FlushIssueTrackers(ctx)
	if fake.updateCount() != n {
		t.Fatalf("a quiet sync pushed again")
	}
}

// TestIssueTrackerHoldsAgentEdits covers a rule: a field an agent changes
// on a linked issue stays local, even when a later status change or sync
// pushes the issue, until the human pushes it explicitly.
func TestIssueTrackerHoldsAgentEdits(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	id := fake.add("Original", "Body", true, "bug")
	mustSync(t, o, projectID)
	local := issueByKey(t, o, projectID, id)
	agent := AgentCaller("tsk_agent")

	got, err := o.UpdateIssueAs(ctx, agent, projectID, local.ID, IssueInput{
		Title: strp("Injected title"), Description: strp("leaked secret"), Labels: &[]string{"bug", "pwned"},
	})
	if err != nil {
		t.Fatalf("agent UpdateIssueAs: %v", err)
	}
	if want := []string{"title", "description", "labels"}; !equalStrings(got.HeldFields, want) {
		t.Fatalf("held fields = %v, want %v", got.HeldFields, want)
	}
	o.FlushIssueTrackers(ctx)
	if n := fake.updateCount(); n != 0 {
		t.Fatalf("agent edit was pushed: %d updates, last %+v", n, fake.lastUpdate(t))
	}
	// Task activity moves the status: the status goes out, the text does not.
	if _, err := o.UpdateIssueAs(ctx, agent, projectID, local.ID, IssueInput{Status: issueStatusp(model.IssueInProgress)}); err != nil {
		t.Fatalf("agent status: %v", err)
	}
	o.FlushIssueTrackers(ctx)
	mustSync(t, o, projectID)
	o.FlushIssueTrackers(ctx)
	if r := fake.get(id); r.Title != "Original" || r.Body != "Body" || len(r.Labels) != 1 {
		t.Fatalf("remote after automatic pushes = %+v", r)
	}
	for _, u := range fakeUpdates(fake) {
		if u.Title != nil || u.Body != nil || u.Labels != nil {
			t.Fatalf("an automatic push carried a held field: %+v", u)
		}
	}
	// The local copy keeps the agent's text through the pull.
	if cur := issueByKey(t, o, projectID, id); cur.Description != "leaked secret" {
		t.Fatalf("local description = %q", cur.Description)
	}

	// The human edits the title: that field is theirs now and goes out alone.
	if _, err := o.UpdateIssue(ctx, projectID, local.ID, IssueInput{Title: strp("Human title")}); err != nil {
		t.Fatalf("human UpdateIssue: %v", err)
	}
	o.FlushIssueTrackers(ctx)
	if r := fake.get(id); r.Title != "Human title" || r.Body != "Body" || len(r.Labels) != 1 {
		t.Fatalf("remote after the human's title = %+v", r)
	}
	if cur, _ := o.st.GetIssue(ctx, local.ID); !equalStrings(cur.HeldFields, []string{"description", "labels"}) {
		t.Fatalf("held after the human's title = %v", cur.HeldFields)
	}

	// The human's explicit push sends the rest and releases the holds.
	detail, err := o.IssueExternalAction(ctx, projectID, local.ID, IssueExternalInput{Action: "push"})
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if len(detail.HeldFields) != 0 {
		t.Fatalf("held after push = %v", detail.HeldFields)
	}
	if r := fake.get(id); r.Body != "leaked secret" || len(r.Labels) != 2 {
		t.Fatalf("remote after the human's push = %+v", r)
	}
	// A new agent edit is held again.
	if _, err := o.UpdateIssueAs(ctx, agent, projectID, local.ID, IssueInput{Description: strp("again")}); err != nil {
		t.Fatalf("agent UpdateIssueAs: %v", err)
	}
	o.FlushIssueTrackers(ctx)
	if r := fake.get(id); r.Body != "leaked secret" {
		t.Fatalf("second agent edit was pushed: %q", r.Body)
	}
}

// TestIssueTrackerHeldEditBlocksExport: an automatic export (a queued or
// retried create) does not send an issue that holds an agent's edit; the
// human's push does.
func TestIssueTrackerHeldEditBlocksExport(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := context.Background()
	// Filed in triage so nothing exports it before the agent's edit.
	iss := createTestIssue(t, o, projectID, "Filed by the human", IssueInput{Status: issueStatusp(model.IssueTriage)})
	if _, err := o.UpdateIssueAs(ctx, AgentCaller("tsk_agent"), projectID, iss.ID, IssueInput{Description: strp("agent text")}); err != nil {
		t.Fatalf("agent UpdateIssueAs: %v", err)
	}
	stored, _ := o.st.GetIssue(ctx, iss.ID)
	stored.Status = model.IssueBacklog
	if _, err := o.st.UpdateIssue(ctx, *stored); err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	tr, err := o.st.GetIssueTracker(ctx, projectID)
	if err != nil {
		t.Fatalf("GetIssueTracker: %v", err)
	}
	o.trackerMu.Lock()
	pushed, err := o.pushIssue(ctx, fake, *tr, iss.ID, true, false)
	o.trackerMu.Unlock()
	if err != nil || pushed || fake.creates != 0 {
		t.Fatalf("automatic export with a held edit: pushed %v err %v creates %d", pushed, err, fake.creates)
	}
	if _, err := o.IssueExternalAction(ctx, projectID, iss.ID, IssueExternalInput{Action: "push"}); err != nil {
		t.Fatalf("push: %v", err)
	}
	got, _ := o.st.GetIssue(ctx, iss.ID)
	if fake.creates != 1 || got.External == nil || len(got.HeldFields) != 0 {
		t.Fatalf("after push: creates %d ext %+v held %v", fake.creates, got.External, got.HeldFields)
	}
	if r := fake.get(got.External.ID); r.Body != "agent text" {
		t.Fatalf("remote body = %q", r.Body)
	}
}

func TestIssueTrackerExport(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := context.Background()
	human := createTestIssue(t, o, projectID, "Filed by the human", IssueInput{Labels: &[]string{"ui"}})
	triage := createTestIssue(t, o, projectID, "Proposed", IssueInput{Status: issueStatusp(model.IssueTriage)})
	o.FlushIssueTrackers(ctx)
	if fake.creates != 1 {
		t.Fatalf("creates = %d, want 1 (triage waits)", fake.creates)
	}
	got, _ := o.st.GetIssue(ctx, human.ID)
	if got.External == nil || got.External.Key != "#1" {
		t.Fatalf("human issue link = %+v", got.External)
	}
	if r := fake.get("1"); r.Title != "Filed by the human" || len(r.Labels) != 1 {
		t.Fatalf("remote = %+v", r)
	}
	if _, err := o.AcceptIssue(ctx, projectID, triage.ID, model.IssueTodo); err != nil {
		t.Fatalf("AcceptIssue: %v", err)
	}
	o.FlushIssueTrackers(ctx)
	if fake.creates != 2 {
		t.Fatalf("creates after accept = %d, want 2", fake.creates)
	}
	// An exported issue pulls back unchanged.
	if res := mustSync(t, o, projectID); res.Updated != 0 || res.Imported != 0 {
		t.Fatalf("sync after export = %+v", res)
	}
}

func TestIssueTrackerLinkUnlinkAndGone(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, false)
	ctx := context.Background()
	o.st.DeleteIssueTracker(ctx, projectID) //nolint:errcheck // re-made below without import
	provider, repo, off := "github", "acme/app", false
	if _, err := o.SetIssueTracker(ctx, projectID, IssueTrackerInput{Provider: &provider, Repo: &repo, Import: &off}); err != nil {
		t.Fatal(err)
	}
	remote := fake.add("Upstream title", "Upstream body", true, "bug")
	local := createTestIssue(t, o, projectID, "Local title", IssueInput{})
	o.FlushIssueTrackers(ctx)
	if res := mustSync(t, o, projectID); res.Imported != 0 {
		t.Fatalf("import is off but %d imported", res.Imported)
	}
	detail, err := o.IssueExternalAction(ctx, projectID, local.Identifier, IssueExternalInput{Action: "link", Ref: "#" + remote})
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	if detail.External == nil || detail.Title != "Upstream title" || detail.Description != "Upstream body" {
		t.Fatalf("linked = %+v ext %+v", detail.Issue, detail.External)
	}
	other := createTestIssue(t, o, projectID, "Other", IssueInput{})
	if _, err := o.IssueExternalAction(ctx, projectID, other.ID, IssueExternalInput{Action: "link", Ref: "#" + remote}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second link err = %v, want conflict", err)
	}
	// Deleted in the tracker: the next push drops the link, keeps the issue.
	fake.mu.Lock()
	delete(fake.issues, remote)
	fake.mu.Unlock()
	if _, err := o.UpdateIssue(ctx, projectID, local.ID, IssueInput{Title: strp("Edited")}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	got, _ := o.st.GetIssue(ctx, local.ID)
	if got.External != nil || got.Title != "Edited" {
		t.Fatalf("after remote delete = %+v ext %+v", got, got.External)
	}
	// Push creates it again on demand; unlink forgets it; deleting the
	// tracker clears all links.
	if detail, err = o.IssueExternalAction(ctx, projectID, local.ID, IssueExternalInput{Action: "push"}); err != nil || detail.External == nil {
		t.Fatalf("push = %+v, %v", detail, err)
	}
	if detail, err = o.IssueExternalAction(ctx, projectID, local.ID, IssueExternalInput{Action: "unlink"}); err != nil || detail.External != nil {
		t.Fatalf("unlink = %+v, %v", detail, err)
	}
	if _, err := o.IssueExternalAction(ctx, projectID, other.ID, IssueExternalInput{Action: "push"}); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteIssueTracker(ctx, projectID); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.st.GetIssue(ctx, other.ID); got.External != nil {
		t.Fatalf("link survived the tracker's removal")
	}
	if fake.token != "gh-token" {
		t.Fatalf("token = %q, want the gh login's", fake.token)
	}
}

func TestNormalizeRemote(t *testing.T) {
	long := make([]byte, maxIssueTitleRunes+20)
	for i := range long {
		long[i] = 'x'
	}
	n := normalizeRemote(issuetracker.RemoteIssue{Key: "#3", Title: "  a \n b ", Labels: []string{"Bug", "bug", " ", "ok"}})
	if n.Title != "a b" || len(n.Labels) != 2 {
		t.Fatalf("normalised = %+v", n)
	}
	if n := normalizeRemote(issuetracker.RemoteIssue{Key: "#4", Title: string(long)}); len([]rune(n.Title)) != maxIssueTitleRunes {
		t.Fatalf("title runes = %d", len([]rune(n.Title)))
	}
	if n := normalizeRemote(issuetracker.RemoteIssue{Key: "#5"}); n.Title != "(untitled #5)" {
		t.Fatalf("empty title = %q", n.Title)
	}
	if !sameLabels([]string{"A", "b"}, []string{"B", "a"}) || sameLabels([]string{"a"}, []string{"a", "b"}) {
		t.Fatal("sameLabels")
	}
}
