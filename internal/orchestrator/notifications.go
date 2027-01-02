package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The notification tray of the top bar: what waits for the person in every
// project at once. It is read from the tasks as they are now rather than kept
// as a log of what was sent, so an entry goes by itself once it is dealt with
// and a missed alert is still there. Only what a person has read is stored.

const (
	// notificationLimit bounds the tasks read for each kind, and how many
	// entries one request marks as read.
	notificationLimit = 200
	// notificationFailedFor is how long a failed task stays in the tray: it
	// keeps its status until somebody retries or closes it.
	notificationFailedFor = 7 * 24 * time.Hour
	// notificationClosing is how long after its settle a task is looked at
	// once more for whether it closes itself.
	notificationClosing = 5 * time.Minute
)

// notificationOrder is the order of the kinds in the tray.
var notificationOrder = map[model.NotificationKind]int{
	model.NotificationNeedsInput: 0, model.NotificationFailed: 1,
	model.NotificationBakeOffReady: 2, model.NotificationReview: 3,
}

// NotificationsFor lists the tray of p: the tasks and bake-offs that reach
// them, by the rule of their alerts (waitingReader).
func (o *Orchestrator) NotificationsFor(ctx context.Context, p Person) (*model.Notifications, error) {
	reader, err := o.waitingReader(ctx, p)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := &model.Notifications{Items: []model.Notification{}, GeneratedAt: now}
	open, contenders, err := o.openBakeOffs(ctx, "", waitingBakeOffLimit)
	if err != nil {
		return nil, err
	}
	// The bake-off is the one entry for all its contenders.
	compared := map[string]bool{}
	for _, b := range open {
		if b.State != model.BakeOffReady || reader.bakeOff(ctx, b, contenders[b.ID]) == "" {
			continue
		}
		for _, t := range contenders[b.ID] {
			compared[t.ID] = true
		}
		out.Items = append(out.Items, model.Notification{
			ID: model.NotificationBakeOffPrefix + b.ID, Kind: model.NotificationBakeOffReady,
			BakeOffID: b.ID, ProjectID: b.ProjectID, Title: b.Title, At: b.LastActivityAt,
		})
	}
	// A question of the sandbox waits while its task works on.
	questions := o.pendingQuestions(ctx)
	asking, err := o.askingTasks(ctx, "", questions, nil)
	if err != nil {
		return nil, err
	}
	for _, t := range asking {
		if compared[t.ID] || reader.task(ctx, t) == "" {
			continue
		}
		out.Items = append(out.Items, o.questionNotification(ctx, t, questions[t.ID]))
	}
	for _, f := range []struct {
		kind   model.NotificationKind
		status model.TaskStatus
	}{
		{model.NotificationNeedsInput, model.TaskNeedsInput},
		{model.NotificationFailed, model.TaskFailed},
		{model.NotificationReview, model.TaskReview},
	} {
		tasks, err := o.st.ListTasks(ctx, store.TaskFilter{
			Statuses: []model.TaskStatus{f.status}, ToReview: true, Limit: notificationLimit,
		})
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			if compared[t.ID] || reader.task(ctx, t) == "" {
				continue
			}
			if f.kind == model.NotificationReview && len(questions[t.ID]) > 0 {
				// Its agent ended the turn while the question waits.
				out.Items = append(out.Items, o.questionNotification(ctx, t, questions[t.ID]))
				continue
			}
			n, ok, err := o.taskNotification(ctx, t, f.kind, now)
			if err != nil {
				return nil, err
			}
			if ok {
				out.Items = append(out.Items, n)
			}
		}
	}
	if err := o.finishNotifications(ctx, p, out); err != nil {
		return nil, err
	}
	return out, nil
}

// questionNotification is the entry of a task that is not blocked itself but
// whose sandbox asks something. asked are its questions, the newest first.
func (o *Orchestrator) questionNotification(ctx context.Context, t model.Task, asked []model.SandboxQuestion) model.Notification {
	n := model.Notification{
		ID: model.NotificationTaskPrefix + t.ID, Kind: model.NotificationNeedsInput,
		TaskID: t.ID, ProjectID: t.ProjectID, Title: t.Title, At: asked[0].CreatedAt,
	}
	if !o.maskBlocked(ctx, t.ProjectID) {
		n.Text = truncate(o.maskerFor(ctx, t.ProjectID).Mask(dialogLine(questionDialog(asked[0]))), 300)
	}
	return n
}

// taskNotification is the entry of one task; ok is false for one the tray
// leaves out.
func (o *Orchestrator) taskNotification(ctx context.Context, t model.Task, kind model.NotificationKind, now time.Time) (n model.Notification, ok bool, err error) {
	since, err := o.st.TaskStatusSince(ctx, t.ID)
	if err != nil {
		return n, false, err
	}
	n = model.Notification{
		ID: model.NotificationTaskPrefix + t.ID, Kind: kind,
		TaskID: t.ID, ProjectID: t.ProjectID, Title: t.Title, At: since,
	}
	if n.At.IsZero() {
		n.At = t.UpdatedAt
	}
	if kind == model.NotificationFailed {
		n.Text = truncate(o.maskerFor(ctx, t.ProjectID).Mask(t.Error), 300)
		return n, now.Sub(n.At) < notificationFailedFor, nil
	}
	// The news of a turn is what the agent said last, not the last time its
	// status moved: a terminal that reads as working for a moment settles
	// again with nothing new (reviewIsNews).
	run, err := o.st.LatestRun(ctx, t.ID)
	if err != nil {
		return n, false, err
	}
	var said *model.Message
	if run != nil {
		if said, err = o.st.LastSaid(ctx, run.ID); err != nil {
			return n, false, err
		}
	}
	if kind == model.NotificationNeedsInput {
		_, dialog := o.shownPending(ctx, t.ID, t.ProjectID)
		n.Text = truncate(dialogLine(dialog), 300)
		if said != nil && said.CreatedAt.After(n.At) {
			n.At = said.CreatedAt
		}
		return n, true, nil
	}
	if now.Sub(n.At) < notificationClosing && o.closesItself(ctx, t.ID) {
		return n, false, nil
	}
	if said != nil {
		n.At = said.CreatedAt
	}
	return n, true, nil
}

// finishNotifications names the projects, fills in what p has read, counts
// and sorts.
func (o *Orchestrator) finishNotifications(ctx context.Context, p Person, out *model.Notifications) error {
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return err
	}
	names := make(map[string]string, len(projects))
	for _, project := range projects {
		names[project.ID] = project.Name
	}
	reads, err := o.st.NotificationReads(ctx, p.UserID)
	if err != nil {
		return err
	}
	for i := range out.Items {
		n := &out.Items[i]
		n.ProjectName = names[n.ProjectID]
		read, ok := reads[n.ID]
		// Stored to the millisecond.
		n.Read = ok && read.UnixMilli() >= n.At.UnixMilli()
		if !n.Read {
			out.Unread++
		}
		if n.Kind == model.NotificationNeedsInput {
			out.NeedsInput++
		}
	}
	slices.SortStableFunc(out.Items, func(a, b model.Notification) int {
		if d := notificationOrder[a.Kind] - notificationOrder[b.Kind]; d != 0 {
			return d
		}
		return b.At.Compare(a.At)
	})
	return nil
}

// NotificationRead is one entry a person read, and the time of the news they
// saw it with.
type NotificationRead struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// MarkNotificationsRead marks entries of p's tray as read and returns the
// tray. News that came after the one they saw stays unread. An entry that is
// not in their tray, or no longer, is passed over.
func (o *Orchestrator) MarkNotificationsRead(ctx context.Context, p Person, items []NotificationRead) (*model.Notifications, error) {
	if len(items) == 0 || len(items) > 4*notificationLimit {
		return nil, fmt.Errorf("%w: items: name 1 to %d notifications", ErrInvalid, 4*notificationLimit)
	}
	tray, err := o.NotificationsFor(ctx, p)
	if err != nil {
		return nil, err
	}
	latest := make(map[string]time.Time, len(tray.Items))
	for _, n := range tray.Items {
		latest[n.ID] = n.At
	}
	read := make(map[string]time.Time, len(items))
	for _, item := range items {
		at, listed := latest[item.ID]
		if !listed || item.At.IsZero() {
			continue
		}
		if item.At.Before(at) {
			at = item.At
		}
		read[item.ID] = at
	}
	if err := o.st.MarkNotificationsRead(ctx, p.UserID, read); err != nil {
		return nil, err
	}
	tray.Unread, tray.NeedsInput = 0, 0
	if err := o.finishNotifications(ctx, p, tray); err != nil {
		return nil, err
	}
	return tray, nil
}
