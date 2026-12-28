package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Each person's own notifications.
//
// Once user accounts exist, a task's alerts (needs_input, review, done,
// failed) reach the people the task concerns: the person who briefed it
// (taskOwner, so an agent's subtask belongs to whoever briefed the agent),
// the people watching it, and whoever asked for more in their preferences
// (tasks: unowned or all). A bake-off that is ready to compare reaches
// whoever started it and whoever watches a contender the same way. A
// scheduled run of a private Agent thread reaches its owner alone. Every
// other event (schedule_blocked, pause, spend_alert) is about no one
// person's task and reaches every person whose devices ask for it.
//
// A person receives on their own push devices (push_device.user_id), each
// narrowed by its own routing, and in the browser alerts of their open
// Delta Agent tabs (DesktopAlertFor). Their quiet hours are their own when they
// set some, else the server's.
//
// The shared channels keep their meaning: a webhook destination is a team's
// channel, and a push device without an owner (registered before accounts,
// or with the operator token) receives everything its routing asks for.
// Without accounts nothing changes at all: there is nobody but the operator.

// Person is who a personal view or setting is for: a signed-in account, or
// the zero value (the operator token, or an instance without accounts),
// which stands for the single operator of before and sees and manages
// everything.
type Person struct {
	UserID string
	// Admin is set for an admin account, who manages everyone's devices.
	Admin bool
}

// signedIn reports whether p is an account.
func (p Person) signedIn() bool { return p.UserID != "" }

// sees reports whether p may see a row owned by owner ("" for a shared
// one): everyone sees the shared rows, an admin and the operator every row.
func (p Person) sees(owner string) bool {
	return owner == "" || p.manages(owner)
}

// manages reports whether p may change a row owned by owner: its owner, an
// admin, or the operator. A shared row is the admins' to manage.
func (p Person) manages(owner string) bool {
	return !p.signedIn() || p.Admin || (owner != "" && owner == p.UserID)
}

// Why a task waits on a person (WaitingTask.Why, TaskWatchersView.Why).
const (
	whyBriefed  = "briefed"
	whyWatching = "watching"
	whyUnowned  = "unowned"
	whyAll      = "all"
	// whyOperator is the operator's view without accounts: everything.
	whyOperator = "operator"
)

// tabEvents are the events an open Delta Agent tab alerts about.
func tabEvents() []string {
	return []string{
		config.WebhookEventNeedsInput, config.WebhookEventReview, config.WebhookEventFailed,
		config.WebhookEventBakeOffReady, config.WebhookEventAgentSchedule, config.WebhookEventAgentWaiting,
	}
}

// defaultNotifyPrefs are a person's preferences until they save their own:
// their tasks and unowned ones, the tab alerts on, the server's quiet hours.
func defaultNotifyPrefs(userID string) model.NotifyPrefs {
	return model.NotifyPrefs{
		UserID: userID, Tasks: model.NotifyTasksUnowned, Events: tabEvents(), Push: true, Desktop: true,
	}
}

// personNotify is one account as notification routing sees it.
type personNotify struct {
	ref   model.PersonRef
	prefs model.NotifyPrefs
	// quiet is their own quiet hours; nil follows the server's.
	quiet *config.QuietHours
	// projects are the projects the account reaches when it is limited to
	// some; nil for an account that reaches every project.
	projects map[string]bool
}

// reachesProject reports whether the person may see what belongs to
// project ("" for an unfiled task).
func (p personNotify) reachesProject(project string) bool {
	return p.projects == nil || (project != "" && p.projects[project])
}

// accountProjects is the set of projects u reaches, nil for every project.
func accountProjects(u model.User) map[string]bool {
	if !limitedAccount(u) {
		return nil
	}
	out := make(map[string]bool, len(u.Projects))
	for _, g := range u.Projects {
		out[g.ProjectID] = true
	}
	return out
}

// quietHours is the quiet hours the person's channels follow.
func (p personNotify) quietHours(server config.QuietHours) config.QuietHours {
	if p.quiet != nil {
		return *p.quiet
	}
	return server
}

// notifyPeople returns the cached accounts by id. The map is replaced whole
// on every refresh and never written after, so callers may read it freely.
func (o *Orchestrator) notifyPeople() map[string]personNotify {
	o.push.mu.Lock()
	defer o.push.mu.Unlock()
	return o.push.people
}

// notifyPerson returns one cached account.
func (o *Orchestrator) notifyPerson(id string) (personNotify, bool) {
	if id == "" {
		return personNotify{}, false
	}
	p, ok := o.notifyPeople()[id]
	return p, ok
}

// personRef names an account for a row that points at it; an id the cache
// does not know (deleted) keeps the id as its name.
func (o *Orchestrator) personRef(id string) *model.PersonRef {
	if id == "" {
		return nil
	}
	if p, ok := o.notifyPerson(id); ok {
		ref := p.ref
		return &ref
	}
	return &model.PersonRef{ID: id, Name: id}
}

// refreshNotifyPeople reloads the accounts and their preferences. A stored
// preference that no longer parses falls back to the defaults it breaks.
func (o *Orchestrator) refreshNotifyPeople(ctx context.Context) error {
	began := time.Now()
	users, err := o.st.ListUsers(ctx)
	if err != nil {
		return err
	}
	stored, err := o.st.ListNotifyPrefs(ctx)
	if err != nil {
		return err
	}
	byUser := make(map[string]model.NotifyPrefs, len(stored))
	for _, p := range stored {
		byUser[p.UserID] = p
	}
	people := make(map[string]personNotify, len(users))
	for _, u := range users {
		p := personNotify{
			ref:      model.PersonRef{ID: u.ID, Name: u.Name(), Disabled: u.Disabled()},
			prefs:    defaultNotifyPrefs(u.ID),
			projects: accountProjects(u.User),
		}
		if s, ok := byUser[u.ID]; ok {
			p.prefs, p.quiet = o.storedPrefs(s)
		}
		people[u.ID] = p
	}
	o.push.mu.Lock()
	// A read that began before the cached one may have missed the change
	// that one was made for.
	if !began.Before(o.push.peopleAt) {
		o.push.people, o.push.peopleAt = people, began
	}
	o.push.mu.Unlock()
	return nil
}

// freshNotifyPeople reloads the accounts once they are older than
// sessionCacheTTL. A change made through the server reloads them at once;
// `delta-agent user` changes the database beside it, and a person it disabled
// or limited to some projects must stop hearing about the rest. On a failed
// read the cached accounts stay.
func (o *Orchestrator) freshNotifyPeople(ctx context.Context) {
	if o.st == nil {
		return
	}
	o.push.mu.Lock()
	fresh := time.Since(o.push.peopleAt) < sessionCacheTTL
	o.push.mu.Unlock()
	if fresh {
		return
	}
	if err := o.refreshNotifyPeople(ctx); err != nil {
		o.log.Warn("notify: reload people", "err", err)
	}
}

// storedPrefs checks a stored row, keeping the defaults for any part of it
// that no longer reads (a hand-edited database, an event this build dropped).
func (o *Orchestrator) storedPrefs(s model.NotifyPrefs) (model.NotifyPrefs, *config.QuietHours) {
	p := s
	if !validNotifyTasks(p.Tasks) {
		p.Tasks = model.NotifyTasksUnowned
	}
	events := make([]string, 0, len(p.Events))
	for _, e := range p.Events {
		if slices.Contains(tabEvents(), e) {
			events = append(events, e)
		}
	}
	p.Events = events
	if strings.TrimSpace(s.QuietHours) == "" {
		return p, nil
	}
	var q config.QuietHours
	if err := json.Unmarshal([]byte(s.QuietHours), &q); err != nil {
		o.log.Warn("notify: stored quiet hours do not read; the server's apply", "user", s.UserID, "err", err)
		return p, nil
	}
	q, err := config.NormalizeQuietHours(q)
	if err != nil {
		o.log.Warn("notify: stored quiet hours are invalid; the server's apply", "user", s.UserID, "err", err)
		return p, nil
	}
	return p, &q
}

func validNotifyTasks(v string) bool {
	return v == model.NotifyTasksMine || v == model.NotifyTasksUnowned || v == model.NotifyTasksAll
}

// notifyPeopleChanged reloads the accounts and the devices (a deleted
// account's devices are gone with it) and wakes the delivery loop, whose
// holds for a channel that is gone are dropped.
func (o *Orchestrator) notifyPeopleChanged(ctx context.Context) {
	if o.st == nil {
		return
	}
	if err := o.refreshNotifyPeople(ctx); err != nil {
		o.log.Warn("notify: reload people", "err", err)
	}
	if err := o.refreshPushDevices(ctx); err != nil {
		o.log.Warn("push: reload devices", "err", err)
	}
	o.hooks.wake()
}

// audience is who an event reaches among the accounts.
type audience struct {
	// all marks an event about no one person's task: everyone.
	all bool
	// inProject marks an event about a task, which reaches only the people
	// who reach its project; project is that project ("" for an unfiled
	// task).
	inProject bool
	project   string
	// owner is the account the task acts for, "" when nobody briefed it.
	owner    string
	watchers map[string]bool
	// private is the one account an event of its private thread reaches,
	// whatever anyone's preferences ask for.
	private string
}

// taskRoutedEvent reports whether event is a task's own transition, which
// reaches the people the task concerns rather than everyone.
func taskRoutedEvent(event string) bool {
	switch event {
	case config.WebhookEventNeedsInput, config.WebhookEventReview, config.WebhookEventDone, config.WebhookEventFailed:
		return true
	}
	return false
}

// audienceFor is who event about task reaches. Only a task's own
// transitions are routed by the task, and a ready bake-off by its
// contenders; a store error reading the watchers leaves them out and is
// logged.
func (o *Orchestrator) audienceFor(ctx context.Context, event string, task *model.Task) audience {
	if event == config.WebhookEventBakeOffReady && task != nil && task.BakeOffID != "" {
		return o.bakeOffAudience(ctx, task.BakeOffID, task.ProjectID)
	}
	switch {
	case task == nil || (task.ID == "" && task.ProjectID == ""):
		return audience{all: true}
	case task.ID == "":
		// A stand-in about one project (its pause): the people who reach
		// that project.
		return audience{all: true, inProject: true, project: task.ProjectID}
	}
	if !taskRoutedEvent(event) {
		return audience{all: true, inProject: true, project: task.ProjectID}
	}
	return o.taskAudience(ctx, *task)
}

// taskAudience is the people a task concerns: its owner and its watchers.
func (o *Orchestrator) taskAudience(ctx context.Context, task model.Task) audience {
	a := audience{owner: o.taskOwner(ctx, task), watchers: map[string]bool{}, inProject: true, project: task.ProjectID}
	watchers, err := o.st.TaskWatchers(ctx, task.ID)
	if err != nil {
		o.log.Warn("notify: task watchers", "task", task.ID, "err", err)
	}
	for _, w := range watchers {
		a.watchers[w.UserID] = true
	}
	return a
}

// why says why the event reaches p, or "" when it does not. A disabled
// account is reached by nothing.
func (a audience) why(p personNotify) string {
	if p.ref.Disabled || (a.inProject && !p.reachesProject(a.project)) {
		return ""
	}
	id := p.ref.ID
	switch {
	case a.private != "":
		if id == a.private {
			return whyBriefed
		}
		return ""
	case a.all:
		return whyAll
	case id != "" && id == a.owner:
		return whyBriefed
	case a.watchers[id]:
		return whyWatching
	case p.prefs.Tasks == model.NotifyTasksAll:
		return whyAll
	case p.prefs.Tasks == model.NotifyTasksUnowned && a.owner == "":
		return whyUnowned
	}
	return ""
}

func (a audience) reaches(p personNotify) bool { return a.why(p) != "" }

// --- preferences -------------------------------------------------------------

// NotifyPrefsView is GET /api/me/notifications: a person's preferences, the
// server's quiet hours they follow without their own, and whether quiet
// hours hold their notifications now.
type NotifyPrefsView struct {
	Tasks   string   `json:"tasks"`
	Events  []string `json:"events"`
	Push    bool     `json:"push"`
	Desktop bool     `json:"desktop"`
	// QuietHours is their own quiet hours; null follows the server's.
	QuietHours       *config.QuietHours `json:"quiet_hours"`
	ServerQuietHours config.QuietHours  `json:"server_quiet_hours"`
	// Quiet is whether the quiet hours they follow hold notifications now.
	Quiet QuietState `json:"quiet"`
	// Saved is false while they have the defaults.
	Saved     bool       `json:"saved"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// NotifyPrefsPatch is PATCH /api/me/notifications; omitted fields stay.
// QuietHours sets their own quiet hours; use_server_quiet_hours true drops
// them, so the server's apply again.
type NotifyPrefsPatch struct {
	Tasks               *string            `json:"tasks,omitempty"`
	Events              *[]string          `json:"events,omitempty"`
	Push                *bool              `json:"push,omitempty"`
	Desktop             *bool              `json:"desktop,omitempty"`
	QuietHours          *config.QuietHours `json:"quiet_hours,omitempty"`
	UseServerQuietHours *bool              `json:"use_server_quiet_hours,omitempty"`
}

// NotifyPrefs returns a signed-in person's notification preferences.
func (o *Orchestrator) NotifyPrefs(ctx context.Context, p Person) (*NotifyPrefsView, error) {
	person, err := o.accountPerson(ctx, p)
	if err != nil {
		return nil, err
	}
	return o.notifyPrefsView(person), nil
}

// accountPerson is the cached account of a signed-in person, reloading the
// cache once for an account it has not seen yet.
func (o *Orchestrator) accountPerson(ctx context.Context, p Person) (personNotify, error) {
	if !p.signedIn() {
		return personNotify{}, fmt.Errorf("%w: notification preferences belong to a user account; the operator token has none", ErrInvalid)
	}
	o.freshNotifyPeople(ctx)
	if person, ok := o.notifyPerson(p.UserID); ok {
		return person, nil
	}
	if err := o.refreshNotifyPeople(ctx); err != nil {
		return personNotify{}, err
	}
	if person, ok := o.notifyPerson(p.UserID); ok {
		return person, nil
	}
	return personNotify{}, fmt.Errorf("%w: user %s", ErrNotFound, p.UserID)
}

func (o *Orchestrator) notifyPrefsView(person personNotify) *NotifyPrefsView {
	server := o.conf().Notifications.QuietHours.Clone()
	view := &NotifyPrefsView{
		Tasks: person.prefs.Tasks, Events: append([]string{}, person.prefs.Events...),
		Push: person.prefs.Push, Desktop: person.prefs.Desktop,
		ServerQuietHours: server, Saved: !person.prefs.UpdatedAt.IsZero(),
	}
	if person.quiet != nil {
		q := person.quiet.Clone()
		view.QuietHours = &q
	}
	if view.Saved {
		at := person.prefs.UpdatedAt
		view.UpdatedAt = &at
	}
	if end, quiet := person.quietHours(server).QuietUntil(time.Now()); quiet {
		until := end.UTC()
		view.Quiet = QuietState{Active: true, Until: &until}
	}
	return view
}

// UpdateNotifyPrefs changes a signed-in person's preferences.
func (o *Orchestrator) UpdateNotifyPrefs(ctx context.Context, p Person, in NotifyPrefsPatch) (*NotifyPrefsView, error) {
	person, err := o.accountPerson(ctx, p)
	if err != nil {
		return nil, err
	}
	next := person.prefs
	next.UserID = p.UserID
	if in.Tasks != nil {
		tasks := strings.ToLower(strings.TrimSpace(*in.Tasks))
		if !validNotifyTasks(tasks) {
			return nil, fmt.Errorf("%w: tasks must be mine, unowned or all", ErrInvalid)
		}
		next.Tasks = tasks
	}
	if in.Events != nil {
		events := make([]string, 0, len(*in.Events))
		for _, raw := range *in.Events {
			e := strings.ToLower(strings.TrimSpace(raw))
			if e == "" || slices.Contains(events, e) {
				continue
			}
			if !slices.Contains(tabEvents(), e) {
				return nil, fmt.Errorf("%w: events: an open tab alerts about %s only, not %q",
					ErrInvalid, strings.Join(tabEvents(), ", "), raw)
			}
			events = append(events, e)
		}
		next.Events = events
	}
	if in.Push != nil {
		next.Push = *in.Push
	}
	if in.Desktop != nil {
		next.Desktop = *in.Desktop
	}
	quiet := person.quiet
	switch {
	case in.UseServerQuietHours != nil && *in.UseServerQuietHours:
		if in.QuietHours != nil {
			return nil, fmt.Errorf("%w: give quiet_hours or use_server_quiet_hours, not both", ErrInvalid)
		}
		quiet = nil
	case in.QuietHours != nil:
		q, err := config.NormalizeQuietHours(*in.QuietHours)
		if err != nil {
			return nil, fmt.Errorf("%w: quiet_hours: %v", ErrInvalid, err)
		}
		quiet = &q
	}
	next.QuietHours = ""
	if quiet != nil {
		raw, err := json.Marshal(quiet)
		if err != nil {
			return nil, err
		}
		next.QuietHours = string(raw)
	}
	if _, err := o.st.PutNotifyPrefs(ctx, next); err != nil {
		return nil, err
	}
	o.notifyPeopleChanged(ctx)
	person, ok := o.notifyPerson(p.UserID)
	if !ok {
		return nil, fmt.Errorf("%w: user %s", ErrNotFound, p.UserID)
	}
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	o.log.Info("notify: preferences changed", "user", p.UserID, "tasks", next.Tasks, "push", next.Push,
		"desktop", next.Desktop, "own_quiet_hours", quiet != nil)
	return o.notifyPrefsView(person), nil
}

// --- the browser alert of an open tab ----------------------------------------

// Why a signed-in person's tab does not alert, beside off and quiet_hours.
const (
	// desktopMuted: they switched their tab alerts off, or this event.
	desktopMuted = "muted"
	// desktopNotYours: the task does not concern them.
	desktopNotYours = "not_yours"
)

// DesktopAlertFor answers a Delta Agent tab that is about to raise a browser
// notification about event ("" for any) of a task (taskID, else a task of
// projectID). Without a signed-in account it is DesktopAlert, the rule
// herdr's popup follows. A signed-in person's tab follows their own
// preferences instead: [ui] notifications still switches every alert off,
// then their tab alerts and events, whether the task concerns them, and the
// quiet hours they follow. [notifications.desktop] keeps deciding herdr's
// popup on the server's own screen.
func (o *Orchestrator) DesktopAlertFor(ctx context.Context, p Person, projectID, taskID, event string) DesktopAlert {
	projectID, taskID, event = strings.TrimSpace(projectID), strings.TrimSpace(taskID), strings.TrimSpace(event)
	if !p.signedIn() {
		return o.DesktopAlert(projectID)
	}
	cfg := o.conf()
	if !cfg.UI.Notifications {
		return DesktopAlert{Reason: desktopOff}
	}
	o.freshNotifyPeople(ctx)
	person, ok := o.notifyPerson(p.UserID)
	if !ok {
		person = personNotify{ref: model.PersonRef{ID: p.UserID}, prefs: defaultNotifyPrefs(p.UserID)}
	}
	if !person.prefs.Desktop || (event != "" && !slices.Contains(person.prefs.Events, event)) {
		return DesktopAlert{Reason: desktopMuted}
	}
	if taskID != "" {
		task, err := o.st.GetTask(ctx, taskID)
		switch {
		case err == nil && task != nil:
			aud := o.taskAudience(ctx, *task)
			if event == config.WebhookEventBakeOffReady {
				// taskID names one contender; the alert is about them all.
				aud = o.audienceFor(ctx, event, task)
			}
			if !aud.reaches(person) {
				return DesktopAlert{Reason: desktopNotYours}
			}
		case !isStoreNotFound(err):
			// Quiet on a failed read, the safer side at night.
			o.log.Debug("notify: desktop alert task", "task", taskID, "err", err)
			return DesktopAlert{Reason: desktopNotYours}
		}
	}
	if end, quiet := person.quietHours(cfg.Notifications.QuietHours).QuietUntil(time.Now()); quiet {
		until := end.UTC()
		return DesktopAlert{Reason: desktopQuiet, QuietUntil: &until}
	}
	return DesktopAlert{Alert: true}
}

// --- watching ------------------------------------------------------------------

// TaskWatchersView is GET /api/tasks/{id}/watchers: who a task's alerts
// reach by name, and whether the person asking watches it.
type TaskWatchersView struct {
	TaskID string `json:"task_id"`
	// Owner is the account the task acts for; null when nobody briefed it.
	Owner    *model.PersonRef  `json:"owner"`
	Watchers []model.PersonRef `json:"watchers"`
	// Watching is whether the person asking watches the task.
	Watching bool `json:"watching"`
	// Why is why the task's alerts reach the person asking: briefed,
	// watching, unowned or all; empty when they do not (and always without
	// an account).
	Why string `json:"why,omitempty"`
}

// TaskWatchers lists who watches a task.
func (o *Orchestrator) TaskWatchers(ctx context.Context, p Person, taskID string) (*TaskWatchersView, error) {
	task, err := o.st.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	a := o.taskAudience(ctx, *task)
	view := &TaskWatchersView{TaskID: task.ID, Owner: o.personRef(a.owner), Watchers: []model.PersonRef{}}
	watchers, err := o.st.TaskWatchers(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	for _, w := range watchers {
		view.Watchers = append(view.Watchers, *o.personRef(w.UserID))
		if w.UserID == p.UserID {
			view.Watching = true
		}
	}
	if person, ok := o.notifyPerson(p.UserID); ok && p.signedIn() {
		view.Why = a.why(person)
	}
	return view, nil
}

// WatchTask starts (on) or stops a signed-in person watching a task: its
// needs-input, review and failure alerts then reach them as they reach the
// person who briefed it, and it is in their waiting-on-me list.
func (o *Orchestrator) WatchTask(ctx context.Context, p Person, taskID string, on bool) (*TaskWatchersView, error) {
	if !p.signedIn() {
		return nil, fmt.Errorf("%w: watching a task needs a user account; the operator token already gets every task's alerts", ErrInvalid)
	}
	taskID = strings.TrimSpace(taskID)
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	var changed bool
	if on {
		changed, err = o.st.WatchTask(ctx, task.ID, p.UserID)
	} else {
		changed, err = o.st.UnwatchTask(ctx, task.ID, p.UserID)
	}
	if err != nil {
		return nil, err
	}
	if changed {
		o.log.Info("task watch changed", "task", task.ID, "user", p.UserID, "watching", on)
	}
	return o.TaskWatchers(ctx, p, task.ID)
}
