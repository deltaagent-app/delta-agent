package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Secrets in Agent mode: an agent lists them by name, and proposes a new one or
// a change on a sensitive card (thread_sensitive_actions.go). It never has a
// value: it says which secret and why, and the person types the value on the
// card. That value goes from the acceptance to box.Seal (createSecret,
// updateSecret) through actionPerson.typed, and into nothing that is stored or
// shown. The card is about a project's secret or a shared one; a personal
// secret stays on its own screen.

const (
	listSecretsName = "list_secrets"
	saveSecretName  = "save_secret"
	// typedSecret names the one value a secret has (AgentAction.Typed).
	typedSecret = "value"
)

var errAdminSecrets = fmt.Errorf("%w: only an admin can add or change secrets and connections", ErrActionRole)

// cardProject is a project as a card names it.
type cardProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (o *Orchestrator) cardProjects(ctx context.Context, ids []string) ([]cardProject, error) {
	out := make([]cardProject, 0, len(ids))
	for _, id := range ids {
		pr, err := o.getProject(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, cardProject{pr.ID, pr.Name})
	}
	return out, nil
}

func projectIDs(list []cardProject) []string {
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = p.ID
	}
	return out
}

// newlyNamed refuses a project that the agent may not use here among those it
// adds. One that was on the list already stays.
func (p *actionPerson) newlyNamed(ctx context.Context, o *Orchestrator, had []string, ids *[]string) error {
	if ids == nil {
		return nil
	}
	for _, id := range dedupeProjects(*ids) {
		if slices.Contains(had, id) {
			continue
		}
		if _, err := p.settingsProject(ctx, o, id); err != nil {
			return err
		}
	}
	return nil
}

// maskLabelRE is what a masker leaves in place of a value. The text of a tool
// call is masked before it gets here, and a label must not be saved as if it
// were the command.
var maskLabelRE = regexp.MustCompile(`\[(?:token|secret|password|private key|connection)(?: [^\]]*)?\]`)

// noValueIn refuses a text of the agent that holds a stored value or looks like
// a credential. It names the field only.
func noValueIn(mask *secretMasker, field, text string) error {
	if mask.Mask(text) != text || maskLabelRE.MatchString(text) {
		return fmt.Errorf("%w: %s holds a secret value; never pass one: the person types it on the card", ErrInvalid, field)
	}
	return nil
}

// takenName words a name that is in use as a conflict, which a card can show.
func takenName(err error) error {
	if dup := (*DuplicateNameError)(nil); errors.As(err, &dup) {
		return conflict("%s", dup.Message)
	}
	return err
}

// --- reading ------------------------------------------------------------------

type toolSecret struct {
	ID          string   `json:"secret_id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	AlwaysAsk   bool     `json:"asks_first,omitempty"`
	Shared      bool     `json:"shared,omitempty"`
	Every       bool     `json:"every_project,omitempty"`
	Projects    []string `json:"projects,omitempty"`
	Problem     string   `json:"problem,omitempty"`
}

func readSecrets(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	var list []model.Secret
	if in.ProjectID == "" {
		if !p.reader.Administers {
			return nil, fmt.Errorf("%w: project_id is required: only an admin sees the shared secrets of all projects", ErrInvalid)
		}
		shared, err := o.ListSharedSecrets(ctx)
		if err != nil {
			return nil, err
		}
		list = shared
	} else {
		project, err := p.settingsProject(ctx, o, in.ProjectID)
		if err != nil {
			return nil, err
		}
		reach, err := o.ProjectSecrets(ctx, project.ID)
		if err != nil {
			return nil, err
		}
		list = append(reach.Secrets, reach.Shared...)
	}
	mask, err := o.maskerForWrite(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	open, err := p.openProjects(ctx, o, "")
	if err != nil {
		return nil, err
	}
	out := make([]toolSecret, 0, len(list))
	for _, s := range list {
		item := toolSecret{ID: s.ID, Name: mask.Mask(s.Name), Description: truncate(mask.Mask(s.Description), 200), AlwaysAsk: s.AlwaysAsk,
			Shared: s.Shared, Every: s.Shared && s.Scope != model.ShareProjects}
		if s.Shared && !item.Every {
			for _, pr := range open {
				if slices.Contains(s.Projects, pr.ID) {
					item.Projects = append(item.Projects, pr.Name)
				}
			}
		}
		switch {
		case s.Locked:
			item.Problem = "locked until the secrets key is opened"
		case s.Unreadable:
			item.Problem = "its value cannot be read"
		}
		out = append(out, item)
	}
	note := "Names only: nobody reads a value here. Only an admin adds or changes a secret."
	if p.reader.Administers {
		note = "Names only: nobody reads a value here. " + saveSecretName + " proposes a new secret or a change; the person types the value on its card."
	}
	return struct {
		Secrets sourceList[toolSecret] `json:"secrets"`
		Note    string                 `json:"note"`
		Screen  string                 `json:"screen"`
	}{listOf(out, len(out), 100), note, screenConnections}, nil
}

// --- proposing ----------------------------------------------------------------

// secretShown is a secret as its card shows it, without its value.
type secretShown struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	AlwaysAsk   bool   `json:"always_ask"`
	// Scope is all or projects for a shared secret, "" for a project's own.
	Scope    string        `json:"scope,omitempty"`
	Projects []cardProject `json:"projects,omitempty"`
}

// secretAsked is what save_secret stores and its card shows.
type secretAsked struct {
	// SecretID is the secret it changes, "" for a new one, and Version its last
	// update when this was proposed.
	SecretID string `json:"secret_id,omitempty"`
	Version  int64  `json:"version,omitempty"`
	// ProjectID is the project whose secret it is, "" for a shared one.
	ProjectID string       `json:"project_id,omitempty"`
	From      *secretShown `json:"from,omitempty"`
	To        secretShown  `json:"to"`
	// NewValue: the person types a value, always for a new secret.
	NewValue bool `json:"new_value"`
	// Reason is the agent's own.
	Reason string `json:"reason"`
}

// secretEdit is what is asked for, by the agent's arguments or by the card.
type secretEdit struct {
	id, project string
	in          SecretInput
	newValue    bool
	reason      string
}

// edit is the change a stored card stands for: the fields that differ.
func (a secretAsked) edit() secretEdit {
	e := secretEdit{id: a.SecretID, project: a.ProjectID, newValue: a.NewValue, reason: a.Reason}
	from := a.From
	if from == nil || from.Name != a.To.Name {
		e.in.Name = &a.To.Name
	}
	if from == nil || from.Description != a.To.Description {
		e.in.Description = &a.To.Description
	}
	if from == nil || from.AlwaysAsk != a.To.AlwaysAsk {
		e.in.AlwaysAsk = &a.To.AlwaysAsk
	}
	e.in.Scope, e.in.Projects = shareEdit(from == nil, a.scopeBefore(), a.To.Scope, a.projectsBefore(), a.To.Projects)
	return e
}

func (a secretAsked) scopeBefore() string {
	if a.From == nil {
		return ""
	}
	return a.From.Scope
}

func (a secretAsked) projectsBefore() []cardProject {
	if a.From == nil {
		return nil
	}
	return a.From.Projects
}

// shareEdit is the change of a scope between two states of a card, nil for
// what stays and for what has no scope.
func shareEdit(created bool, from, to string, had, has []cardProject) (*string, *[]string) {
	ids := projectIDs(has)
	if to == "" || !created && from == to && sameProjects(projectIDs(had), ids) {
		return nil, nil
	}
	if to != string(model.ShareProjects) {
		return &to, nil
	}
	return &to, &ids
}

// secretEditOf reads the model's arguments.
func (o *Orchestrator) secretEditOf(ctx context.Context, p *actionPerson, mask *secretMasker, input json.RawMessage) (secretEdit, error) {
	var in struct {
		SecretID    string    `json:"secret_id"`
		ProjectID   string    `json:"project_id"`
		Name        *string   `json:"name"`
		Description *string   `json:"description"`
		AlwaysAsk   *bool     `json:"always_ask"`
		Scope       *string   `json:"scope"`
		Projects    *[]string `json:"projects"`
		NewValue    bool      `json:"new_value"`
		Reason      string    `json:"reason"`
	}
	if err := decodeAction(input, &in); err != nil {
		return secretEdit{}, err
	}
	e := secretEdit{id: strings.TrimSpace(in.SecretID), project: strings.TrimSpace(in.ProjectID), newValue: in.NewValue,
		in: SecretInput{Name: in.Name, Description: in.Description, AlwaysAsk: in.AlwaysAsk, Scope: in.Scope, Projects: in.Projects}}
	var err error
	if e.reason, err = proposalReason(mask, in.Reason); err != nil {
		return e, err
	}
	for field, text := range map[string]*string{"name": in.Name, "description": in.Description} {
		if text != nil {
			if err := noValueIn(mask, field, *text); err != nil {
				return e, err
			}
		}
	}
	if e.id != "" {
		r, err := o.getSecretRecord(ctx, e.id, "")
		if err != nil {
			return e, err
		}
		if e.project != "" && e.project != r.ProjectID {
			return e, fmt.Errorf("%w: a secret cannot move to another project; propose a new one there", ErrInvalid)
		}
		e.project = r.ProjectID
		return e, p.newlyNamed(ctx, o, r.Projects, in.Projects)
	}
	e.newValue = true
	switch {
	case e.project == "" && in.Scope == nil:
		return e, fmt.Errorf("%w: give project_id for a secret of one project, or scope for a shared one", ErrInvalid)
	case e.project != "" && (in.Scope != nil || in.Projects != nil):
		return e, fmt.Errorf("%w: scope and projects are for a shared secret; leave out project_id for that", ErrInvalid)
	}
	return e, p.newlyNamed(ctx, o, nil, in.Projects)
}

// secretCard checks an edit against the secret as it is and says what it comes
// to. It changes nothing.
func (o *Orchestrator) secretCard(ctx context.Context, p *actionPerson, mask *secretMasker, e secretEdit) (secretAsked, error) {
	out := secretAsked{SecretID: e.id, ProjectID: e.project, NewValue: e.newValue, Reason: e.reason}
	if e.project != "" {
		if _, err := p.settingsProject(ctx, o, e.project); err != nil {
			return out, err
		}
	}
	shown := func(s model.Secret) (secretShown, error) {
		v := secretShown{Name: s.Name, Description: mask.Mask(s.Description), AlwaysAsk: s.AlwaysAsk}
		if s.ProjectID != "" {
			return v, nil
		}
		v.Scope = string(s.Scope)
		if s.Scope != model.ShareProjects {
			return v, nil
		}
		var err error
		v.Projects, err = o.cardProjects(ctx, s.Projects)
		return v, err
	}
	next := model.Secret{ProjectID: e.project, Shared: e.project == "", Scope: model.ShareAll}
	if e.id != "" {
		r, err := o.getSecretRecord(ctx, e.id, "")
		if err != nil {
			return out, err
		}
		next = r.Secret
		from, err := shown(next)
		if err != nil {
			return out, err
		}
		out.From, out.Version = &from, r.UpdatedAt.UnixMilli()
	}
	if e.in.Name != nil {
		next.Name = strings.TrimSpace(*e.in.Name)
	}
	if e.in.Description != nil {
		next.Description = strings.TrimSpace(*e.in.Description)
	}
	if e.in.AlwaysAsk != nil {
		next.AlwaysAsk = *e.in.AlwaysAsk
	}
	if next.Shared {
		scope, projects, err := o.applyShare(ctx, next.Scope, next.Projects, e.in.Scope, e.in.Projects)
		if err != nil {
			return out, err
		}
		if scope != next.Scope || !sameProjects(projects, next.Projects) {
			next.Scope, next.Projects = scope, projects
		}
	} else if e.in.Scope != nil || e.in.Projects != nil {
		return out, fmt.Errorf("%w: this secret belongs to one project, so it has no scope", ErrInvalid)
	}
	value := "kept"
	if p.accepting && e.newValue {
		value = p.typed[typedSecret]
	}
	if err := validateSecret(next, value); err != nil {
		return out, err
	}
	if other, err := o.st.GetSecretByName(ctx, next.ProjectID, next.Name); err == nil && other.ID != e.id {
		return out, takenName(duplicateSecret(store.ErrDuplicate, next))
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return out, err
	}
	var err error
	out.To, err = shown(next)
	return out, err
}

func planSaveSecret(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	// While the key is locked nothing can be sealed, so nothing is proposed or
	// accepted either.
	mask, err := o.maskerForAll(ctx)
	if err != nil {
		return actionPlan{}, err
	}
	var e secretEdit
	var version int64
	if p.accepting {
		var card secretAsked
		if err := decodeAction(input, &card); err != nil {
			return actionPlan{}, err
		}
		e, version = card.edit(), card.Version
	} else if e, err = o.secretEditOf(ctx, p, mask, input); err != nil {
		return actionPlan{}, err
	}
	asked, err := o.secretCard(ctx, p, mask, e)
	if err != nil {
		return actionPlan{}, err
	}
	if p.accepting && asked.Version != version {
		return actionPlan{}, cardMoved("the secret " + asked.From.Name)
	}
	plan := actionPlan{project: asked.ProjectID, title: asked.To.Name, input: asked}
	if asked.From != nil && !asked.NewValue && reflect.DeepEqual(*asked.From, asked.To) {
		plan.nothing = "The secret is like that already. Nothing was proposed. Set new_value to have the person type another value."
		return plan, nil
	}
	plan.same = func(act model.AgentAction, _ bool) bool {
		var other secretAsked
		if act.State == model.ActionDone || json.Unmarshal(act.Input, &other) != nil {
			return false
		}
		other.Reason = asked.Reason
		return reflect.DeepEqual(other, asked)
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		by := store.AcceptedAction{Owner: p.owner, Thread: p.thread, ID: id}
		in := e.in
		if asked.NewValue {
			value := p.typed[typedSecret]
			in.Value = &value
		}
		var err error
		if asked.SecretID == "" {
			shared := asked.ProjectID == ""
			in.Shared = &shared
			_, err = o.createSecret(ctx, asked.ProjectID, "", in, by)
		} else {
			_, err = o.updateSecret(ctx, asked.SecretID, "", in, asked.Version, by)
		}
		return "", takenName(err)
	}
	return plan, nil
}

// notMadeYet is the made of an action whose write also marks it done: one that
// was still running when the server stopped has changed nothing.
func notMadeYet(context.Context, *Orchestrator, string, string, string) (string, error) {
	return "", nil
}

// sharedLog is how the record of a card names a scope.
func sharedLog(out map[string]any, scope string, projects []cardProject) {
	if scope == "" {
		return
	}
	out["scope"] = scope
	if len(projects) > 0 {
		out["projects"] = projectIDs(projects)
	}
}

var listSecretsAction = agentAction{
	name: listSecretsName,
	area: areaAccess,
	description: "Lists secrets by name: those of a project (project_id) with the shared ones that reach it, or without project_id every shared secret. It never gives a value. " +
		"Use it to find a secret_id, or to see whether a name exists already.",
	input: toolInput([]string{}, map[string]any{"project_id": projectField}),
	read:  readSecrets,
}

var saveSecretAction = agentAction{
	name: saveSecretName,
	area: areaAccess,
	description: "Proposes a new secret, or with secret_id a change of one. You never give the value and never ask for it in the chat: the person types it on the card, where you cannot read it. " +
		"It never happens by itself, at any autonomy level: an admin accepts the card in their own signed-in session. For a secret of one project give project_id; for a shared one give scope. Personal secrets are the person's own to add, on their account page.",
	input: toolInput([]string{"reason"}, map[string]any{
		"secret_id":   toolText("The secret to change, from " + listSecretsName + ". Left out, a new one."),
		"project_id":  toolText("The project a new secret belongs to. Left out for a shared secret."),
		"name":        toolText("Its name, such as DEPLOY_TOKEN: letters, digits and _. Required for a new one."),
		"description": toolText("What it is for; agents read this. No value in it."),
		"always_ask":  map[string]any{"type": "boolean", "description": "true: a task asks the person each time before it reads the value."},
		"scope":       toolEnum("For a shared secret: which projects can use it.", string(model.ShareAll), string(model.ShareProjects)),
		"projects":    toolTexts("With scope projects: the ids of the projects, all of them, not only new ones."),
		"new_value":   map[string]any{"type": "boolean", "description": "With secret_id: true when the person has to type a new value. Otherwise the value stays."},
		"reason":      toolText("Why you propose this, in one or two sentences."),
	}),
	plan:     planSaveSecret,
	made:     notMadeYet,
	repeats:  true,
	instance: true,
	sensitive: &sensitiveAction{
		allowed: func(r SourceReader) bool { return r.Administers },
		refused: errAdminSecrets,
		typed: func(input json.RawMessage) []string {
			var asked secretAsked
			if json.Unmarshal(input, &asked) != nil || !asked.NewValue {
				return nil
			}
			return []string{typedSecret}
		},
		log: func(input json.RawMessage) map[string]any {
			var asked secretAsked
			if json.Unmarshal(input, &asked) != nil {
				return nil
			}
			out := map[string]any{"name": asked.To.Name, "new": asked.SecretID == "", "new_value": asked.NewValue}
			sharedLog(out, asked.To.Scope, asked.To.Projects)
			return out
		},
	},
}
