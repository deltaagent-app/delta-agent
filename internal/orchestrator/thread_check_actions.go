package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Checks and rubrics for an agent of Agent mode: run the checks of a task, and
// read and change what a project checks. The engine is checks.go and rubric.go;
// here is who may, and what the person sees.
//
//   - run_checks runs checks that the project defines and has switched on, and
//     nothing else: a call names a task and at most the id of a check, never a
//     command. Its thread hears when they are finished
//     (thread_follow_ups.go, noteFinishedChecks).
//   - propose_check always becomes a card, on every level and with every
//     setting (approvalFor), and needs the role that the Work screen asks for,
//     of who the turn acts for and of who accepts. The card shows the exact
//     command (shownCheck). Accepting writes that and nothing else: when the
//     check is another by then, the card is renewed and asks again.
//   - save_rubric follows the ordinary rules. No action confirms that a
//     criterion is met: that stays with the person.

const (
	runChecksName    = "run_checks"
	proposeCheckName = "propose_check"
	saveRubricName   = "save_rubric"
	// turnCredentialMark is what TurnTools puts in place of its credential.
	turnCredentialMark = "[turn credential]"
)

// errNoCheckChanges refuses who may not change checks on the Work screen.
var errNoCheckChanges = fmt.Errorf("%w: only an admin can add or change checks", ErrActionRole)

var checkField = toolText("The check's id, from list_checks.")

var listChecksAction = agentAction{
	name:        "list_checks",
	area:        areaChecks,
	description: "Lists the checks of one project, in the order they run. A check is a command that Delta Agent runs in the folder of a task. enabled ones can run; run_on_review ones also run by themselves each time a task finishes its turn.",
	input:       toolInput([]string{"project_id"}, map[string]any{"project_id": projectField}),
	read:        readChecks,
}

var listRubricsAction = agentAction{
	name:        "list_rubrics",
	area:        areaChecks,
	description: fmt.Sprintf("Lists the rubrics of one project, at most %d. A rubric is a definition of done: criteria that the person confirms before a task is marked done. check_id is the check that gives evidence for a criterion.", maxToolList),
	input: toolInput([]string{"project_id"}, map[string]any{
		"project_id": projectField,
		"query":      toolText("Only rubrics whose name or description contains this."),
		"archived":   map[string]any{"type": "boolean", "description": "Also the archived ones."},
	}),
	read: readRubrics,
}

var runChecksAction = agentAction{
	name: runChecksName,
	area: areaChecks,
	description: "Runs the project's checks on a task that has finished its turn, also one that failed or was stopped. Without check_id it runs every check that is switched on. " +
		"It runs only checks that the project defines, never another command. It returns at once: you hear in this conversation when they are finished, so do not wait for them. " +
		"Delta Agent refuses while the task is working, waits in the queue or is done, and while its checks are running already.",
	input: toolInput([]string{"task_id"}, map[string]any{
		"task_id":  taskField,
		"check_id": toolText("Only this check, by its id from list_checks."),
	}),
	plan: planRunChecks, made: madeCheckRuns, repeats: true,
}

var proposeCheckAction = agentAction{
	name: proposeCheckName, session: true,
	area: areaChecks,
	description: "Proposes a new check for a project, or with check_id a change of one. The person always gets a card with the exact command, whatever your level, and nothing changes before they accept it. Only an admin can. " +
		"Leave out what should stay as it is. The command runs with sh in the folder of a task, on the machine of the task, isolated only as the tasks of the project are, so propose only what the person asked for and say what it does.",
	input: toolInput([]string{}, map[string]any{
		"project_id":      toolText("The project of a new check, by its id from list_projects."),
		"check_id":        toolText("The check to change, by its id from list_checks. Without it: a new check."),
		"name":            toolText(fmt.Sprintf("Its name, at most %d characters. Required for a new check. No two checks of a project share a name.", maxCheckName)),
		"command":         toolText("The command, exactly as it has to run. Required for a new check. Never with a password or token in it."),
		"timeout_seconds": map[string]any{"type": "integer", "description": fmt.Sprintf("After how many seconds it is stopped, at most %d. A new check gets %d.", maxCheckTimeoutSeconds, defaultCheckTimeoutSeconds)},
		"enabled":         map[string]any{"type": "boolean", "description": "Whether it is switched on. A new check is."},
		"run_on_review":   map[string]any{"type": "boolean", "description": "Whether it runs by itself each time a task finishes its turn. A new check does."},
	}),
	plan: planProposeCheck, made: madeCheckChange, repeats: true, admin: true,
}

var saveRubricAction = agentAction{
	name: saveRubricName,
	area: areaChecks,
	description: "Creates a rubric for a project, or with rubric_id changes one. Look with list_rubrics first whether one exists. Tasks that have a rubric already keep the criteria they started with. " +
		"You cannot confirm that a task meets a criterion: only the person does that.",
	input: toolInput([]string{}, map[string]any{
		"project_id":  toolText("The project of a new rubric, by its id from list_projects."),
		"rubric_id":   toolText("The rubric to change, by its id from list_rubrics. Without it: a new rubric."),
		"name":        toolText(fmt.Sprintf("Its name, at most %d characters. Required for a new rubric.", maxRubricName)),
		"description": toolText(fmt.Sprintf("When to use it, at most %d characters.", maxRubricDesc)),
		"criteria": map[string]any{
			"type": "array",
			"description": fmt.Sprintf("All of its criteria in order, at most %d. For a change this replaces the whole list; leave it out to keep the list. Required for a new rubric.",
				maxRubricCriteria),
			"items": toolInput([]string{"text"}, map[string]any{
				"text":     toolText(fmt.Sprintf("What has to hold, so that a person can say yes or no to it, at most %d characters.", maxRubricCriterion)),
				"check_id": toolText("The check whose result is shown beside it, by its id from list_checks. Empty is none. Left out, a criterion that keeps its text keeps its check."),
			}),
		},
		"archived": map[string]any{"type": "boolean", "description": "Put it away, so that no new task gets it, or bring it back."},
	}),
	plan: planSaveRubric, made: madeRubric, repeats: true,
}

// --- reads ---------------------------------------------------------------------

func readChecks(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	checks, err := o.ListChecks(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	type check struct {
		ID string `json:"check_id"`
		checkFacts
	}
	return fitted(func(text int) any {
		var out []check
		for _, c := range checks[:min(len(checks), maxToolList)] {
			f := factsOfCheck(c)
			f.Name, f.Command = mask.Mask(f.Name), clipText(mask.Mask(f.Command), text)
			out = append(out, check{c.ID, f})
		}
		return listOf(out, len(checks), maxToolList)
	})
}

func readRubrics(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
		Query     string `json:"query"`
		Archived  bool   `json:"archived"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	rubrics, err := o.ListRubrics(ctx, project.ID, in.Archived, in.Query)
	if err != nil {
		return nil, err
	}
	type rubric struct {
		ID string `json:"rubric_id"`
		rubricFacts
	}
	return fitted(func(text int) any {
		var out []rubric
		for _, r := range rubrics[:min(len(rubrics), maxToolList)] {
			f := rubricFacts{Name: mask.Mask(r.Name), Description: clipText(mask.Mask(r.Description), text/10), Archived: r.Archived}
			for i, c := range r.Criteria {
				shown := shownCriterion{Text: clipText(mask.Mask(c), text/10)}
				if i < len(r.CheckIDs) {
					shown.CheckID = r.CheckIDs[i]
				}
				f.Criteria = append(f.Criteria, shown)
			}
			out = append(out, rubric{r.ID, f})
		}
		return listOf(out, len(rubrics), maxToolList)
	})
}

// --- running -------------------------------------------------------------------

// runChecksInput is a run as it is asked for, and as it is stored: Checks are
// the names of what runs, for the card, and never taken from a call.
type runChecksInput struct {
	TaskID  string   `json:"task_id"`
	CheckID string   `json:"check_id,omitempty"`
	Checks  []string `json:"checks,omitempty"`
}

func planRunChecks(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in runChecksInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	task, _, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	sel := checkSelection{source: model.CheckSourceManual, checkID: strings.TrimSpace(in.CheckID), enabledOnly: true}
	checks, err := o.selectChecks(ctx, *task, sel)
	if err != nil {
		return plan, err
	}
	in.TaskID, in.CheckID, in.Checks = task.ID, sel.checkID, nil
	for _, c := range checks {
		in.Checks = append(in.Checks, mask.Mask(c.Name))
	}
	plan.project, plan.task, plan.input = task.ProjectID, task.ID, in
	plan.title = mask.Mask(strings.Join(strings.Fields(task.Title), " "))
	plan.run = func(ctx context.Context, id string) (string, error) {
		if made, err := madeCheckRuns(ctx, o, p.owner, p.thread, id); made != "" || err != nil {
			return made, err
		}
		sel.action = id
		return task.ID, o.runChecks(ctx, task.ID, sel)
	}
	if err := o.checksAllowed(task.ID, task.Status); err != nil {
		return plan, err
	}
	if o.checks.running(task.ID) {
		return plan, conflict("the checks of this task are running already; get_task has their results when they are finished")
	}
	return plan, nil
}

// madeCheckRuns is the task whose checks an action ran.
func madeCheckRuns(ctx context.Context, o *Orchestrator, _, _, id string) (string, error) {
	runs, err := o.st.ActionCheckRuns(ctx, id)
	if err != nil || len(runs) == 0 {
		return "", err
	}
	return runs[0].TaskID, nil
}

// checkOutcome is how one check that an agent ran ended, as its thread is told:
// facts of the server, and nothing the command printed.
type checkOutcome struct {
	Name     string `json:"name"`
	Result   string `json:"result"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Seconds  int    `json:"seconds,omitempty"`
}

func checkOutcomeOf(r model.CheckRun, mask *secretMasker) checkOutcome {
	out := checkOutcome{Name: truncate(mask.Mask(r.Name), maxCheckName), Result: string(r.Status), ExitCode: r.ExitCode,
		Seconds: int((time.Duration(r.DurationMS) * time.Millisecond).Round(time.Second) / time.Second)}
	switch r.Status {
	case model.CheckTimeout:
		out.Result = "timed out: Delta Agent stopped it at its time limit"
	case model.CheckCancelled:
		out.Result = "stopped before it finished: the task went on, or its checks were started again"
	case model.CheckError:
		if out.Result = "could not run"; r.Reason == errChecksShutdown.Error() {
			out.Result = "cut off because Delta Agent stopped"
		}
	}
	return out
}

// --- checks --------------------------------------------------------------------

// checkFacts is what a person decides about a check.
type checkFacts struct {
	Name           string `json:"name"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Enabled        bool   `json:"enabled"`
	RunOnReview    bool   `json:"run_on_review"`
}

func factsOfCheck(c model.Check) checkFacts {
	return checkFacts{c.Name, c.Command, c.TimeoutSeconds, c.Enabled, c.RunOnReview}
}

func (f checkFacts) input() CheckInput {
	return CheckInput{Name: &f.Name, Command: &f.Command, TimeoutSeconds: &f.TimeoutSeconds, Enabled: &f.Enabled, RunOnReview: &f.RunOnReview}
}

// shownCheck is what the card of a check shows: the check as it is, nil for a
// new one, and as it becomes. Accepting makes it exactly After.
type shownCheck struct {
	Before *checkFacts `json:"before,omitempty"`
	After  checkFacts  `json:"after"`
}

// proposeCheckInput is a check as it is asked for, and as it is stored: Shown is
// the server's and never taken from a call.
type proposeCheckInput struct {
	ProjectID      string      `json:"project_id,omitempty"`
	CheckID        string      `json:"check_id,omitempty"`
	Name           *string     `json:"name,omitempty"`
	Command        *string     `json:"command,omitempty"`
	TimeoutSeconds *int        `json:"timeout_seconds,omitempty"`
	Enabled        *bool       `json:"enabled,omitempty"`
	RunOnReview    *bool       `json:"run_on_review,omitempty"`
	Shown          *shownCheck `json:"shown,omitempty"`
}

func planProposeCheck(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan := actionPlan{asks: model.ApprovalCheckCommand}
	if !p.reader.ChangesChecks {
		return plan, errNoCheckChanges
	}
	var in proposeCheckInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	check := newCheck("")
	var before *checkFacts
	if in.CheckID = strings.TrimSpace(in.CheckID); in.CheckID != "" {
		is, err := o.GetCheck(ctx, in.CheckID)
		if err == nil && !p.reader.reaches(is.ProjectID) {
			err = fmt.Errorf("%w: check %s", ErrNotFound, truncate(in.CheckID, 80))
		}
		if err != nil {
			return plan, err
		}
		if in.ProjectID = strings.TrimSpace(in.ProjectID); in.ProjectID != "" && in.ProjectID != is.ProjectID {
			return plan, fmt.Errorf("%w: this check belongs to another project; a check cannot move", ErrInvalid)
		}
		facts := factsOfCheck(*is)
		check, before, in.ProjectID = *is, &facts, is.ProjectID
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	if err := plainCheckText(mask, "name", in.Name, false); err != nil {
		return plan, err
	}
	if err := plainCheckText(mask, "command", in.Command, true); err != nil {
		return plan, err
	}
	check.ProjectID, in.ProjectID = project.ID, project.ID
	applyCheckInput(&check, CheckInput{Name: in.Name, Command: in.Command, TimeoutSeconds: in.TimeoutSeconds, Enabled: in.Enabled, RunOnReview: in.RunOnReview})
	after := factsOfCheck(check)
	in.Shown = &shownCheck{Before: before, After: after}
	plan.project, plan.title, plan.input = project.ID, mask.Mask(check.Name), in
	plan.same = sameWaiting(in)
	plan.run = func(ctx context.Context, id string) (string, error) {
		was, err := acceptedInput[proposeCheckInput](ctx, o, p, id)
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(was.Shown, in.Shown) {
			return "", &cardRenewed{input: in, reason: "the check has changed since you were asked: look at it again"}
		}
		if before == nil {
			made, err := o.createCheck(ctx, checkIDFor(id), project.ID, after.input())
			if err != nil {
				return "", err
			}
			return made.ID, nil
		}
		_, err = o.updateCheck(ctx, in.CheckID, after.input(), func(now model.Check) error {
			if factsOfCheck(now) != *before {
				return conflict("the check changed at this moment; look at it again")
			}
			return nil
		})
		return in.CheckID, err
	}
	if before != nil && after == *before {
		return plan, fmt.Errorf("%w: the check is like this already", ErrInvalid)
	}
	return plan, o.validateCheck(ctx, check)
}

// plainCheckText refuses a text of a check that would not be what the card
// shows: one that masking changes, or with characters that cannot be seen.
func plainCheckText(mask *secretMasker, what string, text *string, lines bool) error {
	if text == nil {
		return nil
	}
	*text = strings.TrimSpace(*text)
	if mask.Mask(*text) != *text || strings.Contains(*text, turnCredentialMark) {
		return fmt.Errorf("%w: the %s holds a password or token; leave it out", ErrInvalid, what)
	}
	if strings.ContainsFunc(*text, func(r rune) bool {
		if lines && (r == '\n' || r == '\t') || r == ' ' {
			return false
		}
		return !unicode.IsPrint(r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)
	}) {
		return fmt.Errorf("%w: the %s holds a character that cannot be seen; use plain text", ErrInvalid, what)
	}
	return nil
}

// checkIDFor is the id of the check that a propose_check action makes.
func checkIDFor(action string) string { return idFor("chk", action) }

// madeCheckChange is the check that an accepted action made or changed.
func madeCheckChange(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	in, err := storedInput[proposeCheckInput](ctx, o, owner, thread, id)
	if err != nil || in.Shown == nil {
		return "", err
	}
	check := in.CheckID
	if check == "" {
		check = checkIDFor(id)
	}
	is, err := o.st.GetCheck(ctx, check)
	if errors.Is(err, store.ErrNotFound) || err == nil && in.CheckID != "" && factsOfCheck(*is) != in.Shown.After {
		return "", nil
	}
	return check, err
}

// --- rubrics -------------------------------------------------------------------

// askedCriterion is a criterion as a call gives it. Without CheckID one that
// keeps its text keeps its check.
type askedCriterion struct {
	Text    string  `json:"text"`
	CheckID *string `json:"check_id,omitempty"`
}

// shownCriterion is a criterion as a card shows it, with the name of its check.
type shownCriterion struct {
	Text    string `json:"text"`
	CheckID string `json:"check_id,omitempty"`
	Check   string `json:"check,omitempty"`
}

type rubricFacts struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Criteria    []shownCriterion `json:"criteria"`
	Archived    bool             `json:"archived,omitempty"`
}

// factsOfRubric names the checks of a rubric too. One that is gone has no name.
func (o *Orchestrator) factsOfRubric(ctx context.Context, r model.Rubric) (rubricFacts, error) {
	f := rubricFacts{Name: r.Name, Description: r.Description, Archived: r.Archived}
	for i, text := range r.Criteria {
		c := shownCriterion{Text: text}
		if i < len(r.CheckIDs) && r.CheckIDs[i] != "" {
			c.CheckID = r.CheckIDs[i]
			check, err := o.st.GetCheck(ctx, c.CheckID)
			if err == nil {
				c.Check = check.Name
			} else if !errors.Is(err, store.ErrNotFound) {
				return f, err
			}
		}
		f.Criteria = append(f.Criteria, c)
	}
	return f, nil
}

func (f rubricFacts) input() RubricInput {
	criteria, checks := make([]string, len(f.Criteria)), make([]string, len(f.Criteria))
	for i, c := range f.Criteria {
		criteria[i], checks[i] = c.Text, c.CheckID
	}
	return RubricInput{Name: &f.Name, Description: &f.Description, Criteria: &criteria, CheckIDs: &checks, Archived: &f.Archived}
}

// shownRubric is the rubric as it is, nil for a new one, and as it becomes.
type shownRubric struct {
	Before *rubricFacts `json:"before,omitempty"`
	After  rubricFacts  `json:"after"`
}

// saveRubricInput is a rubric as it is asked for, and as it is stored: Shown is
// the server's and never taken from a call.
type saveRubricInput struct {
	ProjectID   string            `json:"project_id,omitempty"`
	RubricID    string            `json:"rubric_id,omitempty"`
	Name        *string           `json:"name,omitempty"`
	Description *string           `json:"description,omitempty"`
	Criteria    *[]askedCriterion `json:"criteria,omitempty"`
	Archived    *bool             `json:"archived,omitempty"`
	Shown       *shownRubric      `json:"shown,omitempty"`
}

func planSaveRubric(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in saveRubricInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	var rubric model.Rubric
	var before *rubricFacts
	if in.RubricID = strings.TrimSpace(in.RubricID); in.RubricID != "" {
		is, err := o.GetRubric(ctx, in.RubricID)
		if err == nil && !p.reader.reaches(is.ProjectID) {
			err = fmt.Errorf("%w: rubric %s", ErrNotFound, truncate(in.RubricID, 80))
		}
		if err != nil {
			return plan, err
		}
		if in.ProjectID = strings.TrimSpace(in.ProjectID); in.ProjectID != "" && in.ProjectID != is.ProjectID {
			return plan, fmt.Errorf("%w: this rubric belongs to another project; a rubric cannot move", ErrInvalid)
		}
		facts, err := o.factsOfRubric(ctx, *is)
		if err != nil {
			return plan, err
		}
		rubric, before, in.ProjectID = *is, &facts, is.ProjectID
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	change, err := in.masked(mask, rubric)
	if err != nil {
		return plan, err
	}
	rubric.ProjectID, in.ProjectID = project.ID, project.ID
	applyRubricInput(&rubric, change)
	if err := validateRubric(rubric); err != nil {
		return plan, err
	}
	if err := o.validateRubricChecks(ctx, &rubric); err != nil {
		return plan, err
	}
	after, err := o.factsOfRubric(ctx, rubric)
	if err != nil {
		return plan, err
	}
	in.Shown = &shownRubric{Before: before, After: after}
	plan.project, plan.title, plan.input = project.ID, mask.Mask(rubric.Name), in
	plan.same = sameWaiting(in)
	plan.run = func(ctx context.Context, id string) (string, error) {
		was, err := storedInput[saveRubricInput](ctx, o, p.owner, p.thread, id)
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(was.Shown, in.Shown) {
			return "", &cardRenewed{input: in, reason: "the rubric has changed since you were asked: look at it again"}
		}
		if before == nil {
			made, err := o.createRubric(ctx, rubricIDFor(id), project.ID, after.input())
			if err != nil {
				return "", err
			}
			return made.ID, nil
		}
		_, err = o.updateRubric(ctx, in.RubricID, after.input(), func(now model.Rubric) error {
			facts, err := o.factsOfRubric(ctx, now)
			if err == nil && !reflect.DeepEqual(facts, *before) {
				err = conflict("the rubric changed at this moment; look at it again")
			}
			return err
		})
		return in.RubricID, err
	}
	if before != nil {
		if reflect.DeepEqual(after, *before) {
			return plan, fmt.Errorf("%w: the rubric is like this already", ErrInvalid)
		}
		return plan, nil
	}
	rubrics, err := o.st.ListRubrics(ctx, store.RubricFilter{ProjectID: project.ID, IncludeArchived: true})
	if err != nil {
		return plan, err
	}
	for _, r := range rubrics {
		if strings.EqualFold(r.Name, rubric.Name) {
			return plan, conflict("a rubric named %q exists already (rubric_id %s): change that one, or give this one another name", mask.Mask(r.Name), r.ID)
		}
	}
	return plan, nil
}

// masked masks what is asked in place and returns it as a change of is.
func (in *saveRubricInput) masked(mask *secretMasker, is model.Rubric) (RubricInput, error) {
	change := RubricInput{Archived: in.Archived}
	for _, field := range []struct {
		from *string
		to   **string
	}{{in.Name, &change.Name}, {in.Description, &change.Description}} {
		if field.from == nil {
			continue
		}
		text, err := taskText(mask, *field.from)
		if err != nil {
			return change, err
		}
		*field.from, *field.to = text, &text
	}
	if in.Criteria == nil {
		return change, nil
	}
	criteria, checks := []string{}, []string{}
	for i := range *in.Criteria {
		c := &(*in.Criteria)[i]
		text, err := taskText(mask, strings.Join(strings.Fields(c.Text), " "))
		if err != nil {
			return change, err
		}
		c.Text = text
		check := ""
		if c.CheckID != nil {
			check = strings.TrimSpace(*c.CheckID)
		} else if at := slices.IndexFunc(is.Criteria, func(old string) bool { return strings.EqualFold(strings.TrimSpace(old), text) }); at >= 0 && at < len(is.CheckIDs) {
			check = is.CheckIDs[at]
		}
		criteria, checks = append(criteria, text), append(checks, check)
	}
	change.Criteria, change.CheckIDs = &criteria, &checks
	return change, nil
}

// rubricIDFor is the id of the rubric that a save_rubric action makes.
func rubricIDFor(action string) string { return idFor("rbc", action) }

// madeRubric is the rubric that an action made or changed.
func madeRubric(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	in, err := storedInput[saveRubricInput](ctx, o, owner, thread, id)
	if err != nil || in.Shown == nil {
		return "", err
	}
	rubric := in.RubricID
	if rubric == "" {
		rubric = rubricIDFor(id)
	}
	is, err := o.st.GetRubric(ctx, rubric)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil || in.RubricID == "" {
		return rubric, err
	}
	facts, err := o.factsOfRubric(ctx, *is)
	if err != nil || !reflect.DeepEqual(facts, in.Shown.After) {
		return "", err
	}
	return rubric, nil
}

// --- shared --------------------------------------------------------------------

// idFor is the id of what an action makes, which follows from the action's.
func idFor(kind, action string) string {
	sum := sha256.Sum256([]byte(kind + "\n" + action))
	return kind + "_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:10]))
}

// sameWaiting matches a card of this conversation that asks for exactly in.
func sameWaiting(in any) func(act model.AgentAction, thisTurn bool) bool {
	want, err := json.Marshal(in)
	return func(act model.AgentAction, _ bool) bool {
		return err == nil && (act.State == model.ActionWaiting || act.State == model.ActionRunning) && string(act.Input) == string(want)
	}
}

func storedInput[T any](ctx context.Context, o *Orchestrator, owner, thread, id string) (T, error) {
	var in T
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err == nil {
		err = json.Unmarshal(act.Input, &in)
	}
	return in, err
}

// acceptedInput is storedInput for a change that only a person can let happen:
// the record has to say that it was on a card.
func acceptedInput[T any](ctx context.Context, o *Orchestrator, p *actionPerson, id string) (T, error) {
	act, err := o.st.GetAgentAction(ctx, p.owner, p.thread, id)
	if err == nil && act.Approval == "" {
		err = conflict("only the person can let this happen")
	}
	var in T
	if err == nil {
		err = json.Unmarshal(act.Input, &in)
	}
	return in, err
}
