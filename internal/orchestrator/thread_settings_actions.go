package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// A project's settings and spend limits, for Agent mode.
//
// get_project_settings reads them. change_project_settings and
// change_spend_limits never change anything by themselves: whatever the
// agent's level, the change waits on a card with the old and the new value,
// which only an admin can accept, as only an admin can make it in Work
// (PATCH /api/projects/{id} and the two spend policy routes). A value that
// changed between the card and its acceptance is not overwritten: the card
// gets the value of now and asks again.
//
// The rest is not changed here (personSettings): what lets an agent act
// without a card or with more freedom, what runs elsewhere, and deleting and
// importing. A call that names one is refused with the address of the place
// in Work where the person does it, and with the action that proposes it on a
// sensitive card where there is one.

const (
	changeSettingsName = "change_project_settings"
	changeLimitsName   = "change_spend_limits"

	maxSettingText = 2000

	// madeSettings is what made answers for a change that happened.
	madeSettings = "settings"
)

var errAdminSettings = fmt.Errorf("%w: only an admin can change project settings and spend limits", ErrActionRole)

// Fields of a change, as the card and the API name them.
const (
	settingName           = "name"
	settingDescription    = "description"
	settingArchived       = "archived"
	settingContainerFrom  = "container_image_source"
	settingContainerImage = "container_image"
	settingModulePrefix   = "modules."

	settingMonthly    = "monthly_limit_cents"
	settingTask       = "task_limit_cents"
	settingDaily      = "daily_limit_cents"
	settingAutomation = "automation_daily_limit_cents"
	settingAlert      = "alert_percent"
)

var (
	projectSettingFields  = []string{settingName, settingDescription, settingArchived, settingContainerFrom, settingContainerImage}
	projectLimitFields    = []string{settingMonthly, settingTask}
	platformLimitFields   = []string{settingDaily, settingMonthly, settingAutomation, settingTask, settingAlert}
	errNothingWouldChange = fmt.Errorf("%w: nothing would change: that is how it is set already", ErrInvalid)
)

// personSetting is a setting an agent does not change.
type personSetting struct {
	Setting string `json:"setting"`
	Is      string `json:"is"`
	// Link is the place in Work where the person changes it.
	Link string `json:"link"`
}

// personSettings are the settings of project, "" for none, that stay with
// the person, each with the exact place to change it. The web app opens those
// addresses (web/src/lib/settingLinks.ts).
func personSettings(project string) []personSetting {
	at := func(path, setting string) string {
		q := url.Values{"setting": {setting}}
		if project != "" {
			q.Set("project", project)
		}
		return path + "?" + q.Encode()
	}
	form := func(setting, is string) personSetting { return personSetting{setting, is, at("/work", setting)} }
	cost := func(setting, is string) personSetting {
		return personSetting{setting, is, at("/insights/projects", setting)}
	}
	return []personSetting{
		form("permission_mode", "What tasks people start may do without asking. You can propose a change with "+changePermissionsName+", which only they accept."),
		form("unattended_permission_mode", "What tasks of schedules and triggers may do without asking. You can propose a change with "+changePermissionsName+", which only they accept."),
		form("protected_branches", "The branches no agent merges into by itself. You can propose a change with "+changeProtectedName+", which only they accept."),
		form("close_merged_tasks", "Whether a task is marked done by itself once its request is merged. You can propose a change with "+changePermissionsName+", which only they accept."),
		form("dialog_rules", "The rules that answer an agent's questions in the person's name. You can propose a change with "+changeRuleName+", which only they accept."),
		form("sandbox", "Whether its new tasks run in Delta Agent's sandbox. Only an admin switches it."),
		form("sandbox_personal", "Whether its sandboxed tasks get a read-only copy of the person's own agent instructions and skills. Only an admin switches it."),
		form("path", "The folder the project works in."),
		form("runner", "The machine its tasks run on."),
		form("cleanup_claude_scratchpads", "Whether ended sessions' scratch folders are removed."),
		cost("allowed_agent_kinds", "Which agents its tasks may use."),
		cost("allowed_claude_accounts", "Which Claude accounts its tasks may use."),
		cost("extra_usage", "Whether tasks may spend extra usage past a subscription's limits."),
		{"issue_tracker", "The external tracker its issues are mirrored with.", at("/issues", "issue_tracker")},
		// The list of projects, which is no single project's.
		{"delete_project", "Deleting a project. You can propose it with " + deleteProjectName + ", which only they accept.", "/work?setting=delete_project"},
		{"import", "Copying skills and memories from another project.", at("/library", "import")},
	}
}

// settingAliases are other names a call may give a person's setting.
var settingAliases = map[string]string{
	"permissions": "permission_mode", "close_merged_existing": "close_merged_tasks",
	"runner_id": "runner", "runner_path": "runner", "runner_pool": "runner", "runner_labels": "runner",
	"folder": "path", "delete": "delete_project", "deleted": "delete_project", "import_from": "import",
}

// refusePersonSettings refuses a call that names a setting of the person's,
// with where they change it.
func refusePersonSettings(input json.RawMessage) error {
	var asked map[string]json.RawMessage
	if json.Unmarshal(input, &asked) != nil {
		return nil // decodeAction words what is wrong with it
	}
	var project string
	_ = json.Unmarshal(asked["project_id"], &project)
	all := personSettings(strings.TrimSpace(project))
	var refused []string
	for _, name := range slices.Sorted(maps.Keys(asked)) {
		setting := name
		if known, ok := settingAliases[name]; ok {
			setting = known
		}
		for _, s := range all {
			if s.Setting == setting {
				refused = append(refused, fmt.Sprintf("%s stays with the person: %s They change it at %s", name, s.Is, s.Link))
			}
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s. Nothing was proposed. Tell the person this and give them the link as it is", ErrActionRole, strings.Join(refused, "; "))
}

// settingChange is one line of a card. A module's value is true, false or
// null (it follows the setting for all projects); a limit is null for none.
type settingChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// settingsAsked is what both changes store and their cards show. ProjectID
// is "" for the limits of all projects together.
type settingsAsked struct {
	ProjectID string          `json:"project_id,omitempty"`
	Changes   []settingChange `json:"changes"`
}

// sameSetting compares two values as JSON holds them.
func sameSetting(a, b any) bool { return reflect.DeepEqual(jsonValue(a), jsonValue(b)) }

func jsonValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

// settingsNow are the values of a project, or of the limits, as they are, and
// what writes a changed set of them.
type settingsNow struct {
	title  string
	values func(field string) any
	// check refuses values that could not be saved.
	check func(changes []settingChange) error
	save  func(ctx context.Context, changes []settingChange) error
}

// settingsProject is a project whose settings the person and the agent reach,
// an archived one too: it can be brought back.
func (p *actionPerson) settingsProject(ctx context.Context, o *Orchestrator, id string) (*model.Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: project_id is required; list_projects gives it", ErrInvalid)
	}
	if !p.reader.reaches(id) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	if !p.agent.Allows(id) {
		return nil, ErrAgentBound
	}
	return o.getProject(ctx, id)
}

// --- reading ------------------------------------------------------------------

type readModule struct {
	Module string `json:"module"`
	Name   string `json:"name"`
	On     bool   `json:"on"`
	// Own is the project's own switch; absent when it follows all projects.
	Own *bool `json:"own,omitempty"`
}

func readSettings(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	out := map[string]any{"can_propose_changes": p.reader.CreatesProjects}
	// The limits of all projects are for who reaches all of them, as
	// GET /api/spend-policy is.
	all := p.reader.reaches("")
	if all {
		spend, err := o.SpendStatus(ctx)
		if err != nil {
			return nil, err
		}
		out["limits_of_all_projects"] = map[string]any{
			settingDaily: spend.DailyLimitCents, settingMonthly: spend.MonthlyLimitCents,
			settingAutomation: spend.AutomationDailyLimitCents, settingTask: spend.TaskLimitCents,
			settingAlert: spend.AlertPercent, "spent_today_usd": spend.SpentTodayUSD, "spent_this_month_usd": spend.SpentMonthUSD,
		}
	}
	if strings.TrimSpace(in.ProjectID) == "" {
		if !all {
			return nil, fmt.Errorf("%w: project_id is required; list_projects gives it", ErrInvalid)
		}
		return out, nil
	}
	project, err := p.settingsProject(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	on := o.projectModules(ctx, project.ID)
	var mods []readModule
	for _, m := range modules.Catalog() {
		r := readModule{Module: m.Key, Name: m.Label, On: on.On(m.Key)}
		if own, ok := project.Modules[m.Key]; ok {
			r.Own = &own
		}
		mods = append(mods, r)
	}
	cost, err := o.ProjectCostStatus(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	issues, err := o.IssueSettings(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	tracker, err := o.GetIssueTracker(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	person := personSettings(project.ID)
	now := map[string]any{
		"permission_mode": project.PermissionMode, "unattended_permission_mode": project.UnattendedPermissionMode,
		"protected_branches": project.ProtectedBranches, "close_merged_tasks": project.CloseMergedTasks,
		"cleanup_claude_scratchpads": project.CleanupClaudeScratchpads,
		"sandbox": map[string]any{
			"on": project.Sandbox, "settings": project.SandboxSettings, "personal": project.SandboxPersonal,
		},
		"allowed_agent_kinds": cost.AllowedAgentKinds, "allowed_claude_accounts": cost.AllowedClaudeAccounts,
		"extra_usage": cost.ExtraUsage,
	}
	// Where and whether it is mirrored; not which secret signs in.
	if t := tracker.Tracker; t != nil {
		now["issue_tracker"] = map[string]any{
			"provider": t.Provider, "repo": mask.Mask(t.Repo), "enabled": t.Enabled,
			"import": t.Import, "export": t.Export,
		}
	}
	kept := make([]map[string]any, len(person))
	for i, s := range person {
		kept[i] = map[string]any{"setting": s.Setting, "is": s.Is, "link": s.Link}
		if v, ok := now[s.Setting]; ok {
			kept[i]["value"] = v
		}
	}
	out["project"] = map[string]any{
		"project_id": project.ID, settingName: truncate(mask.Mask(project.Name), maxActionProjectName),
		settingDescription: truncate(mask.Mask(project.Description), maxSettingText), settingArchived: project.Archived,
		"modules": mods, settingContainerFrom: project.ContainerImageSource, settingContainerImage: project.ContainerImage,
		settingMonthly: cost.MonthlyLimitCents, settingTask: cost.TaskLimitCents,
		"spent_this_month_usd": cost.SpentUSD,
		// What its issue identifiers start with; no screen changes it.
		"issue_prefix": issues.Prefix,
	}
	out["stays_with_the_person"] = kept
	return out, nil
}

// --- the values -----------------------------------------------------------------

func (o *Orchestrator) projectSettingsNow(ctx context.Context, p *actionPerson, id string) (settingsNow, error) {
	project, err := p.settingsProject(ctx, o, id)
	if err != nil {
		return settingsNow{}, err
	}
	now := settingsNow{title: project.Name}
	now.values = func(field string) any {
		if key, ok := strings.CutPrefix(field, settingModulePrefix); ok {
			if on, own := project.Modules[key]; own {
				return on
			}
			return nil
		}
		switch field {
		case settingName:
			return project.Name
		case settingDescription:
			return project.Description
		case settingArchived:
			return project.Archived
		case settingContainerFrom:
			return project.ContainerImageSource
		case settingContainerImage:
			return project.ContainerImage
		}
		return nil
	}
	input := func(changes []settingChange) (ProjectInput, error) {
		var in ProjectInput
		mods := maps.Clone(project.Modules)
		if mods == nil {
			mods = map[string]bool{}
		}
		for _, c := range changes {
			text, isText := c.To.(string)
			flag, isFlag := c.To.(bool)
			key, isModule := strings.CutPrefix(c.Field, settingModulePrefix)
			switch {
			case isModule && c.To == nil:
				delete(mods, key)
				in.Modules = &mods
			case isModule && isFlag:
				mods[key] = flag
				in.Modules = &mods
			case c.Field == settingName && isText:
				in.Name = &text
			case c.Field == settingDescription && isText:
				in.Description = &text
			case c.Field == settingArchived && isFlag:
				in.Archived = &flag
			case c.Field == settingContainerFrom && isText:
				in.ContainerImageSource = &text
			case c.Field == settingContainerImage && isText:
				in.ContainerImage = &text
			default:
				return in, fmt.Errorf("%w: %s cannot be set to that", ErrInvalid, truncate(c.Field, 80))
			}
		}
		return in, nil
	}
	now.check = func(changes []settingChange) error {
		in, err := input(changes)
		if err != nil {
			return err
		}
		if in.Name != nil && *in.Name == "" {
			return fmt.Errorf("%w: project name is required", ErrInvalid)
		}
		next := *project
		if err := applyProjectContainerImage(&next, in); err != nil {
			return err
		}
		return applyProjectModules(&next, in)
	}
	now.save = func(ctx context.Context, changes []settingChange) error {
		in, err := input(changes)
		if err != nil {
			return err
		}
		if _, err := o.UpdateProject(ctx, project.ID, in); err != nil {
			return err
		}
		// Open tabs read their projects again.
		o.bus.Publish(events.Event{Type: events.SettingsUpdated})
		return nil
	}
	return now, nil
}

// limitsNow are the limits of a project, or with id "" of all of them.
func (o *Orchestrator) limitsNow(ctx context.Context, p *actionPerson, id string) (settingsNow, error) {
	if id == "" {
		policy, revision, err := o.st.SpendPolicy(ctx)
		if err != nil {
			return settingsNow{}, err
		}
		next := func(changes []settingChange) (model.SpendPolicy, error) {
			out := policy
			return out, patchJSON(&out, platformLimitFields, changes)
		}
		return settingsNow{
			title:  "All projects",
			values: func(field string) any { return fieldOf(policy, field) },
			check: func(changes []settingChange) error {
				out, err := next(changes)
				if err != nil {
					return err
				}
				return validSpendPolicy(out)
			},
			save: func(ctx context.Context, changes []settingChange) error {
				out, err := next(changes)
				if err != nil {
					return err
				}
				// The revision the values were compared at: an edit since then
				// is refused, not overwritten.
				return limitsMoved(o.SetSpendPolicy(ctx, revision, out))
			},
		}, nil
	}
	project, err := p.settingsProject(ctx, o, id)
	if err != nil {
		return settingsNow{}, err
	}
	policy, revision, err := o.st.ProjectCostPolicy(ctx, project.ID)
	if err != nil {
		return settingsNow{}, err
	}
	next := func(changes []settingChange) (model.ProjectCostPolicy, error) {
		out := policy
		return out, patchJSON(&out, projectLimitFields, changes)
	}
	return settingsNow{
		title:  project.Name,
		values: func(field string) any { return fieldOf(policy, field) },
		check: func(changes []settingChange) error {
			out, err := next(changes)
			if err != nil {
				return err
			}
			if err := validLimit("monthly limit", out.MonthlyLimitCents); err != nil {
				return err
			}
			return validTaskLimit(out.TaskLimitCents)
		},
		save: func(ctx context.Context, changes []settingChange) error {
			out, err := next(changes)
			if err != nil {
				return err
			}
			if err := limitsMoved(o.SetProjectCostPolicy(ctx, project.ID, revision, out)); err != nil {
				return err
			}
			o.bus.Publish(events.Event{Type: events.SettingsUpdated})
			return nil
		},
	}, nil
}

func limitsMoved(err error) error {
	if errors.Is(err, ErrSpendPolicyChanged) || errors.Is(err, ErrProjectCostPolicyChanged) {
		return conflict("the limits changed just now; accept again to see the values of now")
	}
	return err
}

// fieldOf is the value of a JSON field of v.
func fieldOf(v any, field string) any {
	m, _ := jsonValue(v).(map[string]any)
	return m[field]
}

// patchJSON sets the changed fields of dst, each one of allowed, through its
// JSON names.
func patchJSON(dst any, allowed []string, changes []settingChange) error {
	patch := map[string]any{}
	for _, c := range changes {
		if !slices.Contains(allowed, c.Field) {
			return fmt.Errorf("%w: %s is not a limit here", ErrInvalid, truncate(c.Field, 80))
		}
		patch[c.Field] = c.To
	}
	b, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("%w: a limit is a whole number of cents, or null for none", ErrInvalid)
	}
	return nil
}

// --- proposing and carrying out ---------------------------------------------------

type settingsLoader func(o *Orchestrator, ctx context.Context, p *actionPerson, project string) (settingsNow, error)

// planSettings checks a change of either kind. asked reads the call's
// arguments into the wanted values; a stored input, which only an acceptance
// carries, already has its changes with the values the card showed.
func planSettings(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage, load settingsLoader,
	asked func(ctx context.Context, o *Orchestrator, input json.RawMessage) (string, []settingChange, error),
) (actionPlan, error) {
	plan := actionPlan{asks: model.ApprovalSetting}
	if err := refusePersonSettings(input); err != nil {
		return plan, err
	}
	if !p.reader.CreatesProjects {
		return plan, errAdminSettings
	}
	var (
		in  settingsAsked
		now settingsNow
		err error
	)
	if p.accepting {
		if err := decodeAction(input, &in); err != nil {
			return plan, err
		}
		if now, err = load(o, ctx, p, in.ProjectID); err != nil {
			return plan, err
		}
	} else {
		var wanted []settingChange
		if in.ProjectID, wanted, err = asked(ctx, o, input); err != nil {
			return plan, err
		}
		if now, err = load(o, ctx, p, in.ProjectID); err != nil {
			return plan, err
		}
		for _, c := range wanted {
			if c.From = now.values(c.Field); !sameSetting(c.From, c.To) {
				in.Changes = append(in.Changes, c)
			}
		}
		if len(in.Changes) == 0 {
			return plan, errNothingWouldChange
		}
		if err := now.check(in.Changes); err != nil {
			return plan, err
		}
	}
	plan.project, plan.title, plan.input = in.ProjectID, now.title, in
	plan.run = func(ctx context.Context, _ string) (string, error) {
		// Comparing and writing is one step against another such card.
		o.agentSettings.Lock()
		defer o.agentSettings.Unlock()
		now, err := load(o, ctx, p, in.ProjectID)
		if err != nil {
			return "", err
		}
		var open []settingChange
		moved := false
		for _, c := range in.Changes {
			have := now.values(c.Field)
			if sameSetting(have, c.To) {
				continue
			}
			moved = moved || !sameSetting(have, c.From)
			c.From = have
			open = append(open, c)
		}
		switch {
		case len(open) == 0:
			return "", nil
		case moved:
			return "", &cardRenewed{
				input:  settingsAsked{ProjectID: in.ProjectID, Changes: open},
				reason: "a value changed after this was proposed; check the values of now and accept again",
			}
		}
		if err := now.check(open); err != nil {
			return "", err
		}
		return "", now.save(ctx, open)
	}
	return plan, nil
}

// madeSettingsChange finds out whether a change a stopped server was carrying
// out had happened: every value is the new one then.
func madeSettingsChange(load settingsLoader) func(context.Context, *Orchestrator, string, string, string) (string, error) {
	return func(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
		act, err := o.st.GetAgentAction(ctx, owner, thread, id)
		if err != nil {
			return "", err
		}
		var in settingsAsked
		if err := json.Unmarshal(act.Input, &in); err != nil {
			return "", err
		}
		p, err := o.actionOwner(ctx, owner, thread)
		if errors.Is(err, ErrActionRole) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		now, err := load(o, ctx, p, in.ProjectID)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrAgentBound) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		for _, c := range in.Changes {
			if !sameSetting(now.values(c.Field), c.To) {
				return "", nil
			}
		}
		return madeSettings, nil
	}
}

// askedProjectSettings reads the arguments of change_project_settings.
func askedProjectSettings(ctx context.Context, o *Orchestrator, input json.RawMessage) (string, []settingChange, error) {
	var in struct {
		ProjectID            string           `json:"project_id"`
		Name                 *string          `json:"name"`
		Description          *string          `json:"description"`
		Archived             *bool            `json:"archived"`
		Modules              map[string]*bool `json:"modules"`
		ContainerImageSource *string          `json:"container_image_source"`
		ContainerImage       *string          `json:"container_image"`
	}
	if err := decodeAction(input, &in); err != nil {
		return "", nil, err
	}
	if in.ProjectID = strings.TrimSpace(in.ProjectID); in.ProjectID == "" {
		return "", nil, fmt.Errorf("%w: project_id is required; list_projects gives it", ErrInvalid)
	}
	mask, err := o.maskerForWrite(ctx, in.ProjectID)
	if err != nil {
		return "", nil, err
	}
	var out []settingChange
	add := func(field string, to any) { out = append(out, settingChange{Field: field, To: to}) }
	text := func(field string, v *string, max int) error {
		if v == nil {
			return nil
		}
		s := strings.TrimSpace(mask.Mask(*v))
		if utf8.RuneCountInString(s) > max || field == settingName && strings.ContainsFunc(s, unicode.IsControl) {
			return fmt.Errorf("%w: %s is at most %d characters, a name one line", ErrInvalid, field, max)
		}
		if threadIDRE.MatchString(s) {
			return fmt.Errorf("%w: leave out the link to this private thread; project readers cannot open it", ErrInvalid)
		}
		add(field, s)
		return nil
	}
	if err := errors.Join(text(settingName, in.Name, maxActionProjectName), text(settingDescription, in.Description, maxSettingText)); err != nil {
		return "", nil, err
	}
	if in.Archived != nil {
		add(settingArchived, *in.Archived)
	}
	for _, key := range slices.Sorted(maps.Keys(in.Modules)) {
		if !modules.Known(key) {
			return "", nil, fmt.Errorf("%w: unknown module %q (choose from %s)", ErrInvalid, truncate(key, 80), strings.Join(modules.Keys(), ", "))
		}
		var to any
		if on := in.Modules[key]; on != nil {
			to = *on
		}
		add(settingModulePrefix+key, to)
	}
	if err := errors.Join(text(settingContainerFrom, in.ContainerImageSource, 20), text(settingContainerImage, in.ContainerImage, 500)); err != nil {
		return "", nil, err
	}
	return in.ProjectID, out, nil
}

// askedLimits reads the arguments of change_spend_limits. A limit that is
// there as null is removed; one left out stays.
func askedLimits(_ context.Context, _ *Orchestrator, input json.RawMessage) (string, []settingChange, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(input, &in); err != nil {
		return "", nil, fmt.Errorf("%w: the arguments must be a JSON object", ErrInvalid)
	}
	var project string
	if raw, ok := in["project_id"]; ok {
		if err := json.Unmarshal(raw, &project); err != nil {
			return "", nil, fmt.Errorf("%w: project_id is a string", ErrInvalid)
		}
		delete(in, "project_id")
	}
	project = strings.TrimSpace(project)
	fields := platformLimitFields
	if project != "" {
		fields = projectLimitFields
	}
	var out []settingChange
	for _, field := range slices.Sorted(maps.Keys(in)) {
		if !slices.Contains(fields, field) {
			return "", nil, fmt.Errorf("%w: %s is not a limit here; these are: %s", ErrInvalid, truncate(field, 80), strings.Join(fields, ", "))
		}
		var n *int64
		if err := json.Unmarshal(in[field], &n); err != nil {
			return "", nil, fmt.Errorf("%w: %s is a whole number, or null for none", ErrInvalid, field)
		}
		var to any
		if n != nil {
			to = *n
		}
		out = append(out, settingChange{Field: field, To: to})
	}
	return project, out, nil
}

func limitArg(description string) map[string]any {
	return map[string]any{"type": []string{"integer", "null"}, "description": description}
}

var getProjectSettingsAction = agentAction{
	name: "get_project_settings",
	area: areaProjects,
	description: "Reads a project's settings, its spend limits and spend, and the limits of all projects together. It also lists the settings only the person changes, each with the link to the exact place: " +
		"explain the setting and give them that link as it is. Without project_id it reads only the limits of all projects.",
	input: toolInput([]string{}, map[string]any{"project_id": projectField}),
	read:  readSettings, noWorkText: true,
}

var changeProjectSettingsAction = agentAction{
	name: changeSettingsName, session: true,
	area: areaProjects,
	description: "Proposes new values for a project's name, description, modules, container image or archiving. Nothing changes until an admin accepts the card, which shows old and new values, at every autonomy level. " +
		"Give only what should change. Other settings stay with the person (get_project_settings links to them), and there is no deleting or importing.",
	input: toolInput([]string{"project_id"}, map[string]any{
		"project_id":  projectField,
		"name":        toolText("The new name."),
		"description": toolText("The new description."),
		"archived":    map[string]any{"type": "boolean", "description": "true archives the project, false brings it back."},
		"modules": map[string]any{"type": "object", "description": "Module keys (" + strings.Join(modules.Keys(), ", ") + ") set to true (on here), false (off here) or null (follow the setting for all projects).",
			"additionalProperties": map[string]any{"type": []string{"boolean", "null"}}},
		"container_image_source": map[string]any{"type": "string", "enum": []string{model.ContainerImageAuto, model.ContainerImageDefault, model.ContainerImageNamed}},
		"container_image":        toolText("The image, for container_image_source image."),
	}),
	plan: func(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
		return planSettings(ctx, o, p, input, (*Orchestrator).projectSettingsNow, askedProjectSettings)
	},
	made:     madeSettingsChange((*Orchestrator).projectSettingsNow),
	repeats:  true,
	settings: true,
}

var changeSpendLimitsAction = agentAction{
	name: changeLimitsName, session: true,
	area: areaProjects,
	description: "Proposes spend limits: of one project (project_id with monthly_limit_cents or task_limit_cents), or without project_id of all projects together. Amounts are US cents; null removes a limit. " +
		"Nothing changes until an admin accepts the card, which shows old and new values, at every autonomy level. Which agents and accounts a project may use and extra usage stay with the person.",
	input: toolInput([]string{}, map[string]any{
		"project_id":      projectField,
		settingMonthly:    limitArg("Spend limit per month, in cents."),
		settingTask:       limitArg("Pauses a task once it spent this much since a person last replied, in cents; at least 1."),
		settingDaily:      limitArg("All projects only: spend limit per day, in cents."),
		settingAutomation: limitArg("All projects only: what schedules and triggers may spend per day, in cents."),
		settingAlert:      limitArg("All projects only: warn at this percentage of a limit, 1 to 99."),
	}),
	plan: func(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
		return planSettings(ctx, o, p, input, (*Orchestrator).limitsNow, askedLimits)
	},
	made:     madeSettingsChange((*Orchestrator).limitsNow),
	repeats:  true,
	settings: true,
}
