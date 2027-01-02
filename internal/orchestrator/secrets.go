package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Secrets are credentials an agent reads by name when its work needs them.
// A project secret belongs to one project; a shared secret is defined in the
// global settings and reaches every project or only the listed ones (see
// share.go). Inside a project its own secret wins over a shared one of the
// same name. The task context lists names and descriptions only; the value
// leaves the server through GET /api/tasks/{id}/secrets/{name}, and an
// always-ask secret only after the human approved a request of that task.
//
// A personal secret belongs to one account and reaches its
// projects like a shared one, but only for the tasks that account owns
// (taskOwner). There it wins over a project or shared secret of the same
// name. Only its owner lists, changes or deletes it (the /api/me/secrets
// routes), and only its owner's tasks, or its owner through one of them,
// read its value: never another admin, nor the operator token. It never
// asks first, since its owner is the one who would answer.

const (
	maxSecretDescription = 1000
	maxSecretValue       = 64 << 10
	maxSecretReason      = 1000
	maxContextSecrets    = 40
)

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Consent error codes, answered with 403.
const (
	ConsentRequired = "consent_required"
	ConsentPending  = "consent_pending"
	ConsentDenied   = "consent_denied"
)

// ConsentError refuses an always-ask secret the task may not read yet.
type ConsentError struct {
	Code    string
	Message string
}

func (e *ConsentError) Error() string { return e.Message }

// ErrTaskNotLive refuses a secret to a task that has no agent to use it.
var ErrTaskNotLive = errors.New("task_not_live")

// ErrSecretUnreadable reports a value the instance key cannot open.
var ErrSecretUnreadable = errors.New("secret_unreadable")

// PersonalSecret is the code, answered with 403, that refuses another
// person a personal secret's value.
const PersonalSecret = "personal_secret"

// SecretInput is a create/update payload. Value is write-only: on update an
// absent value keeps the stored one.
type SecretInput struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Value       *string `json:"value"`
	AlwaysAsk   *bool   `json:"always_ask"`
	// Shared creates a shared secret instead of one of the request's
	// project. It cannot change afterwards.
	Shared *bool `json:"shared"`
	// Scope and Projects say which projects a shared secret reaches; see
	// model.Secret.Scope. Invalid on a project secret.
	Scope    *string   `json:"scope"`
	Projects *[]string `json:"projects"`
}

// SecretList is what a project's secrets page shows: its own secrets, and the
// shared secrets that reach it. A shared one whose name a project secret
// also uses is listed in Shared too, though tasks of the project get the
// project's.
type SecretList struct {
	Secrets []model.Secret `json:"secrets"`
	Shared  []model.Secret `json:"shared"`
}

// SecretDecision is the answer to approve, deny and revoke.
type SecretDecision struct {
	Request model.SecretRequest `json:"request"`
	// Notified is set when the task's idle agent was told in its
	// conversation.
	Notified bool `json:"notified"`
}

func validateSecret(s model.Secret, value string) error {
	if !secretNameRE.MatchString(s.Name) {
		return fmt.Errorf("%w: name must be letters, digits and _, not start with a digit, at most 64", ErrInvalid)
	}
	if utf8.RuneCountInString(s.Description) > maxSecretDescription {
		return fmt.Errorf("%w: description is longer than %d characters", ErrInvalid, maxSecretDescription)
	}
	if value == "" {
		return fmt.Errorf("%w: value is required", ErrInvalid)
	}
	if len(value) > maxSecretValue {
		return fmt.Errorf("%w: value is longer than %d bytes", ErrInvalid, maxSecretValue)
	}
	return nil
}

func duplicateSecret(err error, r model.Secret) error {
	name := r.Name
	if errors.Is(err, store.ErrDuplicate) {
		if r.Personal {
			return &DuplicateNameError{Message: fmt.Sprintf("you already have a personal secret named %s", name)}
		}
		if r.Shared {
			return &DuplicateNameError{Message: fmt.Sprintf("a shared secret named %s already exists", name)}
		}
		return &DuplicateNameError{Message: fmt.Sprintf("this project already has a secret named %s", name)}
	}
	return err
}

// secretView is a stored secret without its value, flagged when the value
// cannot be opened.
func (o *Orchestrator) secretView(r store.SecretRecord) model.Secret {
	s := r.Secret
	s.Value = ""
	if box, err := o.sealer(); errors.Is(err, ErrSecretsLocked) {
		s.Locked = true
	} else if err != nil {
		s.Unreadable = true
	} else if _, err := box.Open(r.SealedValue); err != nil {
		s.Unreadable = true
	}
	return s
}

func (o *Orchestrator) secretChanged(ctx context.Context, action string, s model.Secret, extra map[string]any) {
	payload := map[string]any{"action": action, "secret": s.ID, "name": s.Name, "project": s.ProjectID}
	if s.Shared {
		payload["shared"] = true
	}
	if s.Personal {
		payload["personal"], payload["owner"] = true, s.OwnerUserID
	}
	for k, v := range extra {
		payload[k] = v
	}
	o.timeline(ctx, "", "", "secret.changed", payload)
	o.bus.Publish(events.Event{Type: events.SecretUpdated})
}

func (o *Orchestrator) secretViews(rows []store.SecretRecord) []model.Secret {
	out := make([]model.Secret, 0, len(rows))
	for _, r := range rows {
		out = append(out, o.secretView(r))
	}
	return out
}

// ListSecrets returns a project's own secrets by name, never their values.
func (o *Orchestrator) ListSecrets(ctx context.Context, projectID string) ([]model.Secret, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, fmt.Errorf("%w: secrets belong to a project; select one", ErrInvalid)
	}
	rows, err := o.st.ListSecrets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.secretViews(rows), nil
}

// ProjectSecrets returns a project's own secrets and the shared secrets that
// reach it, never their values.
func (o *Orchestrator) ProjectSecrets(ctx context.Context, projectID string) (*SecretList, error) {
	own, err := o.ListSecrets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	shared, err := o.st.SharedSecretsFor(ctx, strings.TrimSpace(projectID))
	if err != nil {
		return nil, err
	}
	return &SecretList{Secrets: own, Shared: o.secretViews(shared)}, nil
}

// ListSharedSecrets returns every shared secret by name, never their values.
func (o *Orchestrator) ListSharedSecrets(ctx context.Context) ([]model.Secret, error) {
	rows, err := o.st.ListSecrets(ctx, "")
	if err != nil {
		return nil, err
	}
	return o.secretViews(rows), nil
}

// getSecretRecord returns a secret owner may manage: a project or shared
// one for owner "" (the admin routes), one of owner's personal secrets
// otherwise. Any other is ErrNotFound, so the admin routes never reach a
// personal secret, not even its owner's.
func (o *Orchestrator) getSecretRecord(ctx context.Context, id, owner string) (*store.SecretRecord, error) {
	r, err := o.st.GetSecret(ctx, id)
	if err == nil && r.OwnerUserID != owner {
		err = store.ErrNotFound
	}
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: secret %s", ErrNotFound, id)
		}
		return nil, err
	}
	return r, nil
}

// GetSecret returns one project or shared secret without its value.
func (o *Orchestrator) GetSecret(ctx context.Context, id string) (*model.Secret, error) {
	r, err := o.getSecretRecord(ctx, id, "")
	if err != nil {
		return nil, err
	}
	s := o.secretView(*r)
	return &s, nil
}

// ListOwnSecrets returns userID's personal secrets, never their values.
func (o *Orchestrator) ListOwnSecrets(ctx context.Context, userID string) ([]model.Secret, error) {
	rows, err := o.st.ListPersonalSecrets(ctx, userID)
	if err != nil {
		return nil, err
	}
	return o.secretViews(rows), nil
}

// CreateOwnSecret stores a personal secret of userID. It reaches every
// project unless the input lists some.
func (o *Orchestrator) CreateOwnSecret(ctx context.Context, userID string, in SecretInput) (*model.Secret, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: a personal secret belongs to a signed-in account", ErrInvalid)
	}
	return o.createSecret(ctx, "", userID, in)
}

// UpdateOwnSecret changes one of userID's personal secrets.
func (o *Orchestrator) UpdateOwnSecret(ctx context.Context, userID, id string, in SecretInput) (*model.Secret, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: secret %s", ErrNotFound, id)
	}
	return o.updateSecret(ctx, id, userID, in, 0)
}

// DeleteOwnSecret removes one of userID's personal secrets.
func (o *Orchestrator) DeleteOwnSecret(ctx context.Context, userID, id string) error {
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("%w: secret %s", ErrNotFound, id)
	}
	return o.deleteSecret(ctx, id, userID)
}

// CreateSecret stores a secret of projectID, or a shared secret when the
// input says so (projectID is then ignored).
func (o *Orchestrator) CreateSecret(ctx context.Context, projectID string, in SecretInput) (*model.Secret, error) {
	return o.createSecret(ctx, projectID, "", in)
}

// createSecret stores a project, shared or (with owner) personal secret. by is
// the accepted card it carries out, if one.
func (o *Orchestrator) createSecret(ctx context.Context, projectID, owner string, in SecretInput, by ...store.AcceptedAction) (*model.Secret, error) {
	shared := in.Shared != nil && *in.Shared
	personal := owner != ""
	s := model.Secret{Shared: shared, Personal: personal, OwnerUserID: owner}
	if personal {
		if shared {
			return nil, fmt.Errorf("%w: a personal secret is yours alone; a shared one is created under the global settings", ErrInvalid)
		}
		if in.AlwaysAsk != nil && *in.AlwaysAsk {
			return nil, fmt.Errorf("%w: a personal secret does not ask first: only your own tasks read it", ErrInvalid)
		}
		scope, projects, err := o.applyShare(ctx, model.ShareAll, nil, in.Scope, in.Projects)
		if err != nil {
			return nil, err
		}
		s.Scope, s.Projects = scope, projects
	} else if shared {
		scope, projects, err := o.applyShare(ctx, model.ShareAll, nil, in.Scope, in.Projects)
		if err != nil {
			return nil, err
		}
		s.Scope, s.Projects = scope, projects
	} else {
		if in.Scope != nil || in.Projects != nil {
			return nil, fmt.Errorf("%w: scope and projects apply to a shared secret; a project secret belongs to its project", ErrInvalid)
		}
		projectID = strings.TrimSpace(projectID)
		if projectID == "" {
			return nil, fmt.Errorf("%w: secrets belong to a project; select one, or create a shared secret", ErrInvalid)
		}
		if _, err := o.st.GetProject(ctx, projectID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
			}
			return nil, err
		}
		s.ProjectID = projectID
	}
	if in.Name != nil {
		s.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		s.Description = strings.TrimSpace(*in.Description)
	}
	if in.AlwaysAsk != nil && !personal {
		s.AlwaysAsk = *in.AlwaysAsk
	}
	value := ""
	if in.Value != nil {
		value = *in.Value
	}
	if err := validateSecret(s, value); err != nil {
		return nil, err
	}
	box, err := o.sealer()
	if err != nil {
		return nil, fmt.Errorf("seal secret: %w", err)
	}
	sealed, err := box.Seal(value)
	if err != nil {
		return nil, fmt.Errorf("seal secret: %w", err)
	}
	o.secretMu.Lock()
	created, err := o.st.CreateSecret(ctx, store.SecretRecord{Secret: s, SealedValue: sealed}, by...)
	o.secretMu.Unlock()
	if err != nil {
		return nil, duplicateSecret(err, s)
	}
	view := o.secretView(*created)
	extra := map[string]any{"always_ask": view.AlwaysAsk}
	if view.Shared || view.Personal {
		shareAudit(extra, view.Scope, view.Projects)
	}
	o.secretChanged(ctx, "created", view, extra)
	// Text stored before the value was saved can hold it.
	o.queueScrub(ctx, "secret "+view.Name+" added", func(targets []string) scrubReach {
		return secretReach(view, targets)
	})
	return &view, nil
}

// UpdateSecret changes a project or shared secret. A new value replaces the
// stored one. A shared secret no longer shared with a project closes that
// project's pending and approved requests for it.
func (o *Orchestrator) UpdateSecret(ctx context.Context, id string, in SecretInput) (*model.Secret, error) {
	return o.updateSecret(ctx, id, "", in, 0)
}

// updateSecret changes a secret owner may manage (see getSecretRecord). by is
// the accepted card it carries out, if one, and version then the update the
// card was made for: a secret that changed since is left alone.
func (o *Orchestrator) updateSecret(ctx context.Context, id, owner string, in SecretInput, version int64, by ...store.AcceptedAction) (*model.Secret, error) {
	o.secretMu.Lock()
	r, err := o.getSecretRecord(ctx, id, owner)
	if err == nil && len(by) > 0 && r.UpdatedAt.UnixMilli() != version {
		err = cardMoved("the secret " + r.Name)
	}
	if err != nil {
		o.secretMu.Unlock()
		return nil, err
	}
	if in.Shared != nil && *in.Shared != r.Shared {
		o.secretMu.Unlock()
		return nil, fmt.Errorf("%w: a secret cannot move between a project, the shared secrets and your personal ones; create a new one instead", ErrInvalid)
	}
	if r.Personal && in.AlwaysAsk != nil && *in.AlwaysAsk {
		o.secretMu.Unlock()
		return nil, fmt.Errorf("%w: a personal secret does not ask first: only your own tasks read it", ErrInvalid)
	}
	before := r.Secret
	if r.Shared || r.Personal {
		scope, projects, err := o.applyShare(ctx, r.Scope, r.Projects, in.Scope, in.Projects)
		if err != nil {
			o.secretMu.Unlock()
			return nil, err
		}
		r.Scope, r.Projects = scope, projects
	} else if in.Scope != nil || in.Projects != nil {
		o.secretMu.Unlock()
		return nil, fmt.Errorf("%w: scope and projects apply to a shared secret; a project secret belongs to its project", ErrInvalid)
	}
	if in.Name != nil {
		r.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		r.Description = strings.TrimSpace(*in.Description)
	}
	if in.AlwaysAsk != nil {
		r.AlwaysAsk = *in.AlwaysAsk
	}
	valueChanged := in.Value != nil
	check := "kept"
	if valueChanged {
		check = *in.Value
	}
	if err := validateSecret(r.Secret, check); err != nil {
		o.secretMu.Unlock()
		return nil, err
	}
	if valueChanged {
		box, err := o.sealer()
		if err != nil {
			o.secretMu.Unlock()
			return nil, fmt.Errorf("seal secret: %w", err)
		}
		if r.SealedValue, err = box.Seal(*in.Value); err != nil {
			o.secretMu.Unlock()
			return nil, fmt.Errorf("seal secret: %w", err)
		}
	}
	r.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateSecret(ctx, *r, by...)
	var closed []model.SecretRequest
	if err == nil && updated.Shared {
		var closeErr error
		if closed, closeErr = o.closeUnsharedRequests(ctx, *updated); closeErr != nil {
			// The new scope already applies: a task outside it can no
			// longer resolve the name, whatever its request says.
			o.log.Warn("close requests of unshared projects", "secret", updated.ID, "err", closeErr)
		}
	}
	o.secretMu.Unlock()
	if err != nil {
		return nil, duplicateSecret(err, r.Secret)
	}
	view := o.secretView(*updated)
	extra := map[string]any{"always_ask": view.AlwaysAsk, "value_changed": valueChanged}
	if (view.Shared || view.Personal) && (before.Scope != view.Scope || !sameProjects(before.Projects, view.Projects)) {
		shareAudit(extra, view.Scope, view.Projects)
	}
	o.secretChanged(ctx, "updated", view, extra)
	// A new value is scrubbed wherever it reaches; a secret shared with more
	// projects, in the projects it reaches now.
	why := "secret " + view.Name + " changed"
	if !valueChanged {
		why = "secret " + view.Name + " shared with more projects"
	}
	o.queueScrub(ctx, why, func(targets []string) scrubReach {
		after := secretReach(view, targets)
		if valueChanged {
			return after
		}
		return after.minus(secretReach(before, targets))
	})
	seen := map[string]bool{}
	for _, req := range closed {
		o.timeline(ctx, req.TaskID, req.RunID, "secret.revoked", map[string]any{
			"request": req.ID, "secret": req.SecretID, "name": req.SecretName,
			"reason": "no longer shared with the task's project",
		})
		if !seen[req.TaskID] {
			seen[req.TaskID] = true
			o.publish(events.TaskUpdated, req.TaskID, "", 0)
		}
	}
	return &view, nil
}

// closeUnsharedRequests revokes the pending and approved requests for a
// shared secret from tasks whose project it no longer reaches, and returns
// them as they were. The caller holds secretMu.
func (o *Orchestrator) closeUnsharedRequests(ctx context.Context, r store.SecretRecord) ([]model.SecretRequest, error) {
	open, err := o.st.ListOpenSecretRequests(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	var closed []model.SecretRequest
	for _, req := range open {
		if r.Scope.Reaches(r.Projects, req.ProjectID) {
			continue
		}
		ok, err := o.st.DecideSecretRequest(ctx, req.ID, model.SecretRequestRevoked,
			model.SecretRequestPending, model.SecretRequestApproved)
		if err != nil {
			return closed, err
		}
		if ok {
			closed = append(closed, req)
		}
	}
	return closed, nil
}

// DeleteSecret removes a project or shared secret and closes its open
// consent requests.
func (o *Orchestrator) DeleteSecret(ctx context.Context, id string) error {
	return o.deleteSecret(ctx, id, "")
}

// deleteSecret removes a secret owner may manage (see getSecretRecord).
func (o *Orchestrator) deleteSecret(ctx context.Context, id, owner string) error {
	o.secretMu.Lock()
	r, err := o.getSecretRecord(ctx, id, owner)
	if err != nil {
		o.secretMu.Unlock()
		return err
	}
	open, err := o.st.ListOpenSecretRequests(ctx, id)
	if err != nil {
		o.secretMu.Unlock()
		return err
	}
	err = o.st.DeleteSecret(ctx, id)
	o.secretMu.Unlock()
	if err != nil {
		return err
	}
	o.secretChanged(ctx, "deleted", r.Secret, nil)
	seen := map[string]bool{}
	for _, req := range open {
		if !seen[req.TaskID] {
			seen[req.TaskID] = true
			o.publish(events.TaskUpdated, req.TaskID, "", 0)
		}
	}
	return nil
}

// --- task access -------------------------------------------------------------

// accessOf maps a task's latest request for an always-ask secret to its
// access state.
func accessOf(alwaysAsk bool, latest *model.SecretRequest) model.SecretAccessState {
	if !alwaysAsk {
		return model.SecretAvailable
	}
	if latest == nil {
		return model.SecretAsk
	}
	switch latest.Status {
	case model.SecretRequestPending:
		return model.SecretPending
	case model.SecretRequestApproved:
		return model.SecretApproved
	case model.SecretRequestDenied:
		return model.SecretDenied
	default:
		return model.SecretAsk
	}
}

func (o *Orchestrator) secretAccess(ctx context.Context, taskID string, r store.SecretRecord) (model.SecretAccess, error) {
	a := model.SecretAccess{ID: r.ID, Name: r.Name, Description: r.Description, AlwaysAsk: r.AlwaysAsk, Personal: r.Personal}
	latest, err := o.st.LatestSecretRequest(ctx, taskID, r.ID)
	if err != nil {
		return a, err
	}
	a.Request = latest
	a.Access = accessOf(r.AlwaysAsk, latest)
	return a, nil
}

func (o *Orchestrator) taskForSecrets(ctx context.Context, taskID string) (*model.Task, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return task, nil
}

// requireLive refuses tasks without an agent that could use a secret.
func requireLive(task *model.Task) error {
	if task.Status.Terminal() || task.Status == model.TaskQueued {
		return fmt.Errorf("%w: task %s is %s; secrets are for a task whose agent is at work", ErrTaskNotLive, task.ID, task.Status)
	}
	return nil
}

// maxOwnerDepth bounds the walk from a subtask up to the task a person
// briefed.
const maxOwnerDepth = 16

// taskOwner is the account a task acts for, whose personal secrets it may
// read: the person who briefed it, or for a task an agent created, the owner
// of the agent's task, up the chain. A task a schedule or a trigger started,
// or one from before accounts, has none.
func (o *Orchestrator) taskOwner(ctx context.Context, t model.Task) string {
	for range maxOwnerDepth {
		if t.CreatedByUserID != "" {
			return t.CreatedByUserID
		}
		if t.CreatedByTaskID == "" {
			return ""
		}
		parent, err := o.st.GetTask(ctx, t.CreatedByTaskID)
		if err != nil || parent == nil {
			return ""
		}
		t = *parent
	}
	return ""
}

// creatorOwner is the account a task created by c acts for: the signed-in
// person, or the owner of the agent's task.
func (o *Orchestrator) creatorOwner(ctx context.Context, c Caller) string {
	if u := createdByUser(ctx, c); u != "" {
		return u
	}
	if c.Agent && c.TaskID != "" {
		return o.taskOwner(ctx, model.Task{CreatedByTaskID: c.TaskID})
	}
	return ""
}

// taskSecretByName resolves a name for a task: its owner's personal secret
// that reaches the project, else its project's secret, else a shared secret
// that reaches the project.
func (o *Orchestrator) taskSecretByName(ctx context.Context, task *model.Task, name string) (*store.SecretRecord, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: secret %s", ErrNotFound, name)
	}
	projectID := strings.TrimSpace(task.ProjectID)
	if owner := o.taskOwner(ctx, *task); owner != "" {
		r, err := o.st.GetPersonalSecretByName(ctx, owner, name)
		if err == nil && r.Scope.Reaches(r.Projects, projectID) {
			return r, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if projectID != "" {
		r, err := o.st.GetSecretByName(ctx, projectID, name)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	r, err := o.st.GetSecretByName(ctx, "", name)
	if err == nil && r.Scope.Reaches(r.Projects, projectID) {
		return r, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return nil, fmt.Errorf("%w: this task has no secret named %s; if the work needs it, ask the human to store it %s", ErrNotFound, name, oneLine(secretPlace(projectID, "")))
}

// effectiveSecrets are the secrets a task of projectID owned by owner can
// ask for by name: owner's personal secrets that reach the project, the
// project's own whose name those do not use, and the shared ones that reach
// it and whose name neither uses, by name ignoring case.
func (o *Orchestrator) effectiveSecrets(ctx context.Context, projectID, owner string) ([]store.SecretRecord, error) {
	projectID = strings.TrimSpace(projectID)
	var out []store.SecretRecord
	taken := map[string]bool{}
	if owner != "" {
		personal, err := o.st.ListPersonalSecrets(ctx, owner)
		if err != nil {
			return nil, err
		}
		for _, r := range personal {
			if r.Scope.Reaches(r.Projects, projectID) {
				taken[strings.ToLower(r.Name)] = true
				out = append(out, r)
			}
		}
	}
	if projectID != "" {
		own, err := o.st.ListSecrets(ctx, projectID)
		if err != nil {
			return nil, err
		}
		for _, r := range own {
			if taken[strings.ToLower(r.Name)] {
				continue
			}
			taken[strings.ToLower(r.Name)] = true
			out = append(out, r)
		}
	}
	shared, err := o.st.SharedSecretsFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, r := range shared {
		if !taken[strings.ToLower(r.Name)] {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// reachingSecrets are every secret whose value a task of projectID could
// read now or could have read earlier: the project's own, every shared
// secret that reaches it, and every account's personal secrets that reach
// it, overridden ones included. Masking a value another person's task held
// costs nothing.
func (o *Orchestrator) reachingSecrets(ctx context.Context, projectID string) ([]store.SecretRecord, error) {
	projectID = strings.TrimSpace(projectID)
	var out []store.SecretRecord
	if projectID != "" {
		own, err := o.st.ListSecrets(ctx, projectID)
		if err != nil {
			return nil, err
		}
		out = append(out, own...)
	}
	shared, err := o.st.SharedSecretsFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	personal, err := o.st.PersonalSecretsFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return append(append(out, shared...), personal...), nil
}

// TaskSecrets lists the secrets the task can read by name, its owner's
// personal ones and its project's own and shared ones, and whether the task
// may read each one now.
func (o *Orchestrator) TaskSecrets(ctx context.Context, taskID string) ([]model.SecretAccess, error) {
	task, err := o.taskForSecrets(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := []model.SecretAccess{}
	rows, err := o.effectiveSecrets(ctx, task.ProjectID, o.taskOwner(ctx, *task))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		a, err := o.secretAccess(ctx, task.ID, r)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// latestRunID is the task's live run, else its newest one.
func (o *Orchestrator) latestRunID(ctx context.Context, taskID string) string {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	var id string
	if ok {
		id = ar.run.ID
	}
	o.mu.Unlock()
	if id != "" {
		return id
	}
	if run, err := o.st.LatestRun(ctx, taskID); err == nil && run != nil {
		return run.ID
	}
	return ""
}

// ReadTaskSecret hands a secret's value to the task's agent, or to a person
// reading it through the task. An always-ask secret needs an approved
// request of this task. A personal secret goes to its owner's task's agent,
// or to its owner; any other person (another admin, the operator token) is
// refused. The first read per run and secret is recorded on the timeline,
// by name.
func (o *Orchestrator) ReadTaskSecret(ctx context.Context, c Caller, taskID, name string) (string, error) {
	task, err := o.taskForSecrets(ctx, taskID)
	if err != nil {
		return "", err
	}
	if err := requireLive(task); err != nil {
		return "", err
	}
	r, err := o.taskSecretByName(ctx, task, name)
	if err != nil {
		return "", err
	}
	if r.Personal && !c.Agent {
		if a, ok := model.ActorFrom(ctx); !ok || a.ID != r.OwnerUserID {
			return "", &ConsentError{Code: PersonalSecret, Message: fmt.Sprintf(
				"%s is a personal secret of the person this task works for: only their tasks and they themselves read it", r.Name)}
		}
	}
	if r.AlwaysAsk {
		latest, err := o.st.LatestSecretRequest(ctx, task.ID, r.ID)
		if err != nil {
			return "", err
		}
		access := accessOf(true, latest)
		if access != model.SecretApproved {
			if err := o.refuseUnattended(ctx, task.ID, r.Name); err != nil {
				return "", err
			}
		}
		if c.Agent && latest != nil && (access == model.SecretApproved || access == model.SecretDenied) {
			// The agent reads here what was decided.
			if err := o.st.MarkSecretRequestsTold(ctx, latest.ID); err != nil {
				o.log.Warn("secret request: record", "task", task.ID, "err", err)
			}
		}
		switch access {
		case model.SecretApproved:
		case model.SecretPending:
			return "", &ConsentError{Code: ConsentPending, Message: fmt.Sprintf(
				"%s waits for the human's consent; Delta Agent tells you in the conversation when they decide", r.Name)}
		case model.SecretDenied:
			return "", &ConsentError{Code: ConsentDenied, Message: fmt.Sprintf(
				"the human did not allow this task to use %s; carry on without it, or request it again with a better reason", r.Name)}
		default:
			return "", &ConsentError{Code: ConsentRequired, Message: fmt.Sprintf(
				"%s asks first: POST /api/tasks/%s/secrets/%s/request with {\"reason\": \"...\"}, then end your turn and wait for the human", r.Name, task.ID, r.Name)}
		}
	}
	box, err := o.sealer()
	if err != nil {
		return "", fmt.Errorf("open secret: %w", err)
	}
	value, err := box.Open(r.SealedValue)
	if err != nil {
		return "", fmt.Errorf("%w: %s cannot be opened with this instance's key; ask the human to re-enter it", ErrSecretUnreadable, r.Name)
	}
	o.recordSecretUse(ctx, task.ID, *r)
	return value, nil
}

func (o *Orchestrator) recordSecretUse(ctx context.Context, taskID string, r store.SecretRecord) {
	runID := o.latestRunID(ctx, taskID)
	key := runID + "\x00" + r.ID
	o.vault.mu.Lock()
	if o.vault.used == nil {
		o.vault.used = make(map[string]bool)
	}
	first := !o.vault.used[key]
	o.vault.used[key] = true
	o.vault.mu.Unlock()
	if first {
		o.timeline(ctx, taskID, runID, "secret.used", map[string]any{
			"secret": r.ID, "name": r.Name, "always_ask": r.AlwaysAsk,
		})
	}
}

// RequestTaskSecret files the agent's consent request for an always-ask
// secret. created is false when one was already pending or approved, or the
// secret does not ask.
func (o *Orchestrator) RequestTaskSecret(ctx context.Context, taskID, name, reason string) (*model.SecretAccess, bool, error) {
	task, err := o.taskForSecrets(ctx, taskID)
	if err != nil {
		return nil, false, err
	}
	if err := requireLive(task); err != nil {
		return nil, false, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, false, fmt.Errorf("%w: reason is required: say why this task needs the secret", ErrInvalid)
	}
	if utf8.RuneCountInString(reason) > maxSecretReason {
		return nil, false, fmt.Errorf("%w: reason is longer than %d characters", ErrInvalid, maxSecretReason)
	}
	o.secretMu.Lock()
	r, err := o.taskSecretByName(ctx, task, name)
	if err != nil {
		o.secretMu.Unlock()
		return nil, false, err
	}
	access, err := o.secretAccess(ctx, task.ID, *r)
	if err != nil {
		o.secretMu.Unlock()
		return nil, false, err
	}
	switch access.Access {
	case model.SecretAvailable, model.SecretPending, model.SecretApproved:
		o.secretMu.Unlock()
		return &access, false, nil
	}
	if err := o.refuseUnattended(ctx, task.ID, r.Name); err != nil {
		o.secretMu.Unlock()
		return nil, false, err
	}
	runID := o.latestRunID(ctx, task.ID)
	req, err := o.st.CreateSecretRequest(ctx, model.SecretRequest{
		ProjectID: task.ProjectID, TaskID: task.ID, RunID: runID,
		SecretID: r.ID, SecretName: r.Name, Reason: reason,
		Status: model.SecretRequestPending,
	})
	o.secretMu.Unlock()
	if err != nil {
		return nil, false, err
	}
	o.timeline(ctx, task.ID, runID, "secret.requested", map[string]any{
		"request": req.ID, "secret": r.ID, "name": r.Name, "reason": reason,
	})
	o.publish(events.TaskUpdated, task.ID, runID, 0)
	access.Request = req
	access.Access = model.SecretPending
	return &access, true, nil
}

// Secret request decisions.
const (
	DecisionApprove = "approve"
	DecisionDeny    = "deny"
	DecisionRevoke  = "revoke"
)

// DecideSecretRequest applies the human's approve, deny or revoke. Approve
// and deny are told to the task's agent when it is live and idle.
func (o *Orchestrator) DecideSecretRequest(ctx context.Context, id, decision string) (*SecretDecision, error) {
	var (
		to   model.SecretRequestStatus
		from model.SecretRequestStatus
	)
	switch decision {
	case DecisionApprove:
		to, from = model.SecretRequestApproved, model.SecretRequestPending
	case DecisionDeny:
		to, from = model.SecretRequestDenied, model.SecretRequestPending
	case DecisionRevoke:
		to, from = model.SecretRequestRevoked, model.SecretRequestApproved
	default:
		return nil, fmt.Errorf("%w: decision must be approve, deny or revoke", ErrInvalid)
	}
	o.secretMu.Lock()
	req, err := o.st.GetSecretRequest(ctx, id)
	if err != nil {
		o.secretMu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: secret request %s", ErrNotFound, id)
		}
		return nil, err
	}
	if req.Status != from {
		o.secretMu.Unlock()
		return nil, conflict("secret request %s is %s, not %s", id, req.Status, from)
	}
	ok, err := o.st.DecideSecretRequest(ctx, id, to, from)
	if err == nil && !ok {
		err = conflict("secret request %s was decided meanwhile", id)
	}
	if err == nil {
		req, err = o.st.GetSecretRequest(ctx, id)
	}
	o.secretMu.Unlock()
	if err != nil {
		return nil, err
	}
	notified := false
	if text := secretDecisionMessage(decision, req.SecretName); text != "" {
		// Delta Agent's note of the decision is not a reply: it does not lift
		// a spend-limit pause.
		if _, err := o.sendMessage(ctx, req.TaskID, text, nil, nil, false, false); err == nil {
			notified = true
			if err := o.st.MarkSecretRequestsTold(ctx, req.ID); err != nil {
				o.log.Warn("secret request: record", "task", req.TaskID, "err", err)
			}
		} else {
			// It hears when its turn ends (tellAnswers).
			o.log.Debug("secret decision: agent not told", "task", req.TaskID, "err", err)
		}
	}
	o.timeline(ctx, req.TaskID, req.RunID, "secret."+string(to), map[string]any{
		"request": req.ID, "secret": req.SecretID, "name": req.SecretName, "notified": notified,
	})
	o.publish(events.TaskUpdated, req.TaskID, "", 0)
	return &SecretDecision{Request: *req, Notified: notified}, nil
}

// refuseUnattended refuses an always-ask secret that no person allowed this
// task yet, when its sandbox asks nobody: the run is Unattended or
// Read only.
func (o *Orchestrator) refuseUnattended(ctx context.Context, taskID, name string) error {
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return err
	}
	if run == nil || run.Sandbox == nil {
		return nil
	}
	switch run.Sandbox.AskSecrets.Now {
	case model.SandboxRefuse, model.SandboxNone:
		return &ConsentError{Code: ConsentDenied, Message: fmt.Sprintf(
			"%s asks a person first, and this task runs without asking anybody, so it is refused; "+
				"carry on without it and say in your reply what you need it for", name)}
	}
	return nil
}

// secretDecisionMessage is what the agent is told; revoking says nothing,
// the next read answers consent_required.
func secretDecisionMessage(decision, name string) string {
	switch decision {
	case DecisionApprove:
		return fmt.Sprintf("Delta Agent: the human allowed this task to use the secret %s. "+
			"Read it as described under Secrets in your context and carry on.", name)
	case DecisionDeny:
		return fmt.Sprintf("Delta Agent: the human did not allow this task to use the secret %s. "+
			"Carry on without it, or explain what you need it for.", name)
	}
	return ""
}

// --- context -----------------------------------------------------------------

// secretsSection is the "## Secrets" block: which secrets the task may use,
// that only an ask-first one needs consent, how to read and ask for a value
// without exposing it, and that a new credential belongs here. It lists
// owner's personal secrets that reach the project, the project's own secrets
// and the shared ones that reach it. Without any, a project's task is still
// told where a credential goes: an agent that does not know suggests a
// project file. An unfiled task then gets nothing, as for the API pointer.
func (o *Orchestrator) secretsSection(ctx context.Context, projectID, owner string) (string, error) {
	rows, err := o.effectiveSecrets(ctx, projectID, owner)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 && strings.TrimSpace(projectID) == "" {
		return "", nil
	}
	asks := false
	var lines []string
	for i, r := range rows {
		asks = asks || r.AlwaysAsk
		if i > maxContextSecrets {
			continue
		}
		if i == maxContextSecrets {
			lines = append(lines, fmt.Sprintf("- … and %d more, in the full list (below)", len(rows)-maxContextSecrets))
			continue
		}
		line := "- " + r.Name
		if r.AlwaysAsk {
			line += " (ask first)"
		}
		if d := shortDescription(r.Description); d != "" {
			line += ": " + d
		}
		lines = append(lines, line)
	}
	const (
		auth = `-H "Authorization: Bearer ${DELTA_AGENT_TOKEN:-}"`
		list = `"$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID/secrets`
	)
	var b strings.Builder
	b.WriteString("## Secrets\n")
	b.WriteString("Delta Agent stores the human's tokens, passwords and keys, encrypted and outside the project.\n")
	if len(rows) == 0 {
		b.WriteString("None is stored for this task yet. Read one that the human adds inside the command that\n")
	} else {
		b.WriteString("This task may use the ones below; only names and descriptions are shown. By storing them\n")
		b.WriteString("here the human already allowed it: when the work needs one, read it without asking or\n")
		b.WriteString("waiting for a go-ahead. Only one marked \"ask first\" needs consent. This is about reading the\n")
		b.WriteString("secret: an action you would ask about anyway, you still ask about. ")
		b.WriteString("Read it inside the command that\n")
	}
	b.WriteString("uses it, so the value never appears in your replies, files, commits or logs:\n\n")
	b.WriteString(`    "$(curl -sf ` + auth + " " + list + `/NAME")"` + "\n\n")
	b.WriteString("Never echo, print or store a value. If a read fails, run it without -f to see why.")
	if len(lines) > 0 {
		b.WriteString("\n\n" + strings.Join(lines, "\n"))
	}
	if asks {
		b.WriteString("\n\nA secret marked \"ask first\" needs the human's consent for this task. Ask with:\n\n")
		b.WriteString(`    curl -sf -X POST ` + auth + ` -H "Content-Type: application/json" \` + "\n")
		b.WriteString(`      ` + list + `/NAME/request" -d '{"reason":"why this task needs it"}'` + "\n\n")
		b.WriteString("then end your turn and tell the human which secret you asked for and why. Delta Agent\n")
		b.WriteString("tells you in this conversation when they decide; read it only once they allow it.\n")
		b.WriteString("A sandboxed task in Read only or Unattended asks nobody: such a secret is refused there.")
	}
	b.WriteString("\n\nWhen the work needs a credential that is not here, or sets up a new one, ask the human to\n")
	b.WriteString("store it " + secretPlace(projectID, owner) + ".\n")
	b.WriteString("Suggest its name and a description that says when to use it. Never suggest a project file\n")
	b.WriteString("(.env, config, code) or this conversation for the value. Code takes it from an environment\n")
	b.WriteString("variable that you set on the command; a deployed app takes it from its host's own secret\n")
	b.WriteString("store, which you can fill from here. You can read a new secret as soon as it is saved. All\n")
	b.WriteString("that this task has now, by name:\n\n")
	b.WriteString("    curl -sf " + auth + " " + list + `"`)
	return b.String(), nil
}

// secretPlace says where the human adds a secret that a task of projectID
// owned by owner can read. Only a person with an account keeps personal ones.
func secretPlace(projectID, owner string) string {
	place := "in Delta Agent, under Settings → Secrets, shared with all projects"
	if strings.TrimSpace(projectID) != "" {
		place = "in Delta Agent, on the project's Connections page under Secrets (or Settings → Secrets\n" +
			"when several projects need it"
		if owner != "" {
			place += ", or Settings → Your account when only their own tasks may read it"
		}
		place += ")"
	}
	return place
}
