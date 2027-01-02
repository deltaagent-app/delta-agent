package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// create_project: an Agent turn creates a Work project, from a new folder with
// a Git repository, an existing folder or a repository to clone. It is New
// project done by the agent, with the same functions and so the same checks
// (CreateProject, checkClone); it can do nothing the person could not do
// there. Whether the project runs in the sandbox or on the host is no input of
// the tool: the person chooses that as they accept the card, which is why every
// level waits for them (actionPerson.runsIn). The project is linked to the thread's agent as it is created, unless
// that agent is someone else's: a shared agent changes for its owner only
// (mayChangeAgent), so the project is then the person's alone and the card
// and the reply say so (Unlinked).
//
// Nothing is left half made. The project's id and the folder it is filled in
// (openFolder) follow from the action's id, so what this action made is
// certain, after a restart too.
//
// A clone outlives the call that starts it: the action stays running, with
// the clone job's progress, and is settled when the clone ends
// (endActionClone) or, when the server stopped meanwhile, at the next boot
// (madeProject). A pause does not hold that up: creating a project starts no
// agent.

const (
	startNewFolder      = "new_folder"
	startExistingFolder = "existing_folder"
	startClone          = "clone"

	maxActionProjectName = 200
)

var (
	errNoNewProjects = fmt.Errorf("%w: only an admin can create projects", ErrActionRole)
	errNotCloned     = errors.New("the repository was not cloned")
)

// maskedRE finds what masking put in an address before it came here
// (TurnTools.Call). An IPv6 host has colons.
var maskedRE = regexp.MustCompile(`\[[^\[\]:]+\]`)

var createProjectAction = agentAction{
	name: "create_project",
	area: areaProjects,
	description: "Creates a Work project on this machine. You can then work in it, unless the answer says that it is not linked to you. Start from new_folder (a folder that does not exist yet, with an empty Git repository), existing_folder, or clone (a Git repository to copy here). " +
		"It starts no task. The person always has to accept it first, and chooses there whether its tasks run in Delta Agent's sandbox or on the host: you cannot choose that, and say so when they ask you to. A clone goes on after this call. Ask the person which folder or address they mean when they did not say; never guess one.",
	input: toolInput([]string{"start"}, map[string]any{
		"start":       map[string]any{"type": "string", "enum": []string{startNewFolder, startExistingFolder, startClone}},
		"name":        toolText("The project's name. Left out, it is the folder's."),
		"description": toolText("What the project is about, in a line or two."),
		"folder":      toolText("The project's folder: an absolute path, one that starts with ~/, or just a name to use it in the person's projects folder. Required for existing_folder. Left out, a new folder is named after the project and a clone after its repository."),
		"url":         toolText("For clone: the repository's address, https:// or ssh. Never with a user name, password or token in it."),
		"branch":      toolText("For clone: the branch to check out, when not the default one."),
		"connection":  toolText("For clone: the name of the connection that signs in to the address's host. Left out, the only one that can is used. Empty clones without one."),
	}),
	makesProject: true,
	plan:         planCreateProject,
	made:         madeProject,
	stop:         func(ctx context.Context, o *Orchestrator, id string) { o.stopActionClone(ctx, id) },
}

// createProjectInput is what create_project asks for, and what its card
// shows: Folder is the full path.
type createProjectInput struct {
	Start       string `json:"start"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Folder      string `json:"folder"`
	URL         string `json:"url,omitempty"`
	Branch      string `json:"branch,omitempty"`
	// Connection is the name of the one a clone signs in with. "" is none,
	// absent leaves the choice to planClone.
	Connection *string `json:"connection,omitempty"`
	// Unlinked: the thread's agent is someone else's, so the project is not
	// linked to it. It is set here, whatever the call says.
	Unlinked bool `json:"unlinked,omitempty"`
}

func planCreateProject(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan := actionPlan{asks: model.ApprovalNewProject}
	if !p.reader.CreatesProjects {
		return plan, errNoNewProjects
	}
	var in createProjectInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	in, clone, err := o.checkNewProject(ctx, p, in)
	if err != nil {
		return plan, err
	}
	plan.title, plan.input = in.Name, in
	runsIn := p.runsIn
	if p.accepting {
		// Before a clone runs for minutes.
		if runsIn, err = o.canRunIn(ctx, runsIn, sandboxPlace{}, "the project was not created"); err != nil {
			return plan, err
		}
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.beginNewProject(ctx, p, id, in, runsIn, clone, func(ctx context.Context, work *folderWork, cause error) (func(), error) {
			return o.endActionClone(ctx, p.owner, p.thread, id, in, runsIn, work, cause)
		})
	}
	// The same change made before is what takes the folder.
	return plan, o.projectFits(ctx, p, in)
}

// checkNewProject checks what a new project is asked for and fills in what was
// left out. Whether its folder is free is up to projectFits. A plan makes its
// project with these functions too (thread_plan_approval.go).
func (o *Orchestrator) checkNewProject(ctx context.Context, p *actionPerson, in createProjectInput) (createProjectInput, checkedClone, error) {
	var clone checkedClone
	err := o.maskProjectInput(ctx, &in)
	if err != nil {
		return in, clone, err
	}
	if in.Unlinked, err = o.leavesUnlinked(ctx, p); err != nil {
		return in, clone, err
	}
	switch in.Start {
	case startClone:
		clone, err = o.planClone(ctx, &in)
	case startNewFolder, startExistingFolder:
		if in.URL != "" || in.Branch != "" || in.Connection != nil {
			return in, clone, fmt.Errorf("%w: url, branch and connection belong to start clone", ErrInvalid)
		}
		if in.Folder == "" && in.Start == startNewFolder {
			if in.Folder = worktree.FolderName(in.Name); in.Folder == "" {
				return in, clone, fmt.Errorf("%w: give a name or a folder", ErrInvalid)
			}
		}
		if in.Folder, err = o.resolveFolder(in.Folder); err == nil && in.Start == startNewFolder {
			_, err = o.newFolderIn(filepath.Dir(in.Folder), filepath.Base(in.Folder))
		}
	default:
		err = fmt.Errorf("%w: start must be %s, %s or %s", ErrInvalid, startNewFolder, startExistingFolder, startClone)
	}
	if err == nil && in.Name == "" {
		in.Name = filepath.Base(in.Folder)
	}
	return in, clone, err
}

// beginNewProject makes the project of key, run where the person chose, once
// however often it is called, or starts its clone: that returns errGoesOn and calls end when it is over
// (cloneAction.end).
func (o *Orchestrator) beginNewProject(ctx context.Context, p *actionPerson, key string, in createProjectInput, runsIn string, clone checkedClone, end func(ctx context.Context, work *folderWork, cause error) (func(), error)) (string, error) {
	if made, err := o.st.GetProject(ctx, projectIDFor(key)); err == nil {
		return made.ID, nil
	}
	if in.Start == startClone {
		return "", o.startActionClone(ctx, p, key, clone, end)
	}
	return o.makeActionProject(ctx, p, key, in, runsIn)
}

// leavesUnlinked reports whether a project the turn creates stays without a
// link to its agent because the agent is not the person's to change. The
// built-in Agent (nil) needs no link.
func (o *Orchestrator) leavesUnlinked(ctx context.Context, p *actionPerson) (bool, error) {
	if p.agent == nil {
		return false, nil
	}
	own, err := o.mayChangeAgent(ctx, p.owner, p.agent.ID)
	return !own, err
}

// unlinkedNote tells the model that the project of a create_project is not
// its to work in; "" when it is.
func unlinkedNote(act model.AgentAction) string {
	var in createProjectInput
	if json.Unmarshal(act.Input, &in) != nil || !in.Unlinked {
		return ""
	}
	return " The project is for the person only. You belong to someone else, so it is not linked to you and you cannot work in it: tell the person that."
}

// maskProjectInput trims what is asked and keeps secrets and the private
// thread out of it: masked in the texts, refused where masking would change
// what is made.
func (o *Orchestrator) maskProjectInput(ctx context.Context, in *createProjectInput) error {
	mask, err := o.maskerForWrite(ctx, "")
	if err != nil {
		return err
	}
	for _, field := range []struct {
		what  string
		value *string
	}{{"folder", &in.Folder}, {"address", &in.URL}, {"branch", &in.Branch}} {
		*field.value = strings.TrimSpace(*field.value)
		if mask.Mask(*field.value) != *field.value || field.value == &in.URL && maskedRE.MatchString(in.URL) {
			return fmt.Errorf("%w: the %s holds a password or token; leave it out", ErrInvalid, field.what)
		}
	}
	in.Name, in.Description = strings.TrimSpace(mask.Mask(in.Name)), strings.TrimSpace(mask.Mask(in.Description))
	if utf8.RuneCountInString(in.Name) > maxActionProjectName || strings.ContainsFunc(in.Name, unicode.IsControl) {
		return fmt.Errorf("%w: a project's name is one line of at most %d characters", ErrInvalid, maxActionProjectName)
	}
	if threadIDRE.MatchString(in.Name) || threadIDRE.MatchString(in.Description) {
		return fmt.Errorf("%w: leave out the link to this private thread; project readers cannot open it", ErrInvalid)
	}
	return nil
}

// planClone checks a clone and fills in where it goes and what signs in.
func (o *Orchestrator) planClone(ctx context.Context, in *createProjectInput) (checkedClone, error) {
	address, err := worktree.CloneURL(in.URL)
	if err != nil {
		return checkedClone{}, fmt.Errorf("%w: %s", ErrInvalid, cloneReason(err))
	}
	if strings.ContainsAny(address, "?#") {
		// A token can hide there, and the address is stored and shown.
		return checkedClone{}, fmt.Errorf("%w: leave out what comes after ? or # in the address", ErrInvalid)
	}
	if in.Folder == "" {
		in.Folder = worktree.RepoName(address)
	}
	if in.Folder, err = o.resolveFolder(in.Folder); err != nil {
		return checkedClone{}, err
	}
	connection, err := o.cloneConnection(ctx, address, in.Connection)
	if err != nil {
		return checkedClone{}, err
	}
	c, err := o.checkClone(ctx, CloneInput{URL: address, Branch: in.Branch, ConnectionID: connection,
		Parent: filepath.Dir(in.Folder), Name: filepath.Base(in.Folder)})
	if err != nil {
		return c, err
	}
	in.URL, in.Branch, in.Connection = c.url, c.branch, &c.connection
	return c, nil
}

// cloneConnection is the id of the connection that name says, "" for none.
// Left out, it is the one that can sign in to the address's host, as the
// dialog picks it; with more than one the agent has to say which. Only names
// of usable ones are told.
func (o *Orchestrator) cloneConnection(ctx context.Context, address string, name *string) (string, error) {
	if name != nil && *name == "" {
		return "", nil
	}
	options, err := o.CloneOptions(ctx, address)
	if err != nil {
		return "", err
	}
	usable := make([]string, len(options.Credentials))
	for i, c := range options.Credentials {
		if usable[i] = c.Name; name != nil && c.Name == *name {
			return c.ConnectionID, nil
		}
	}
	switch {
	case name == nil && len(usable) == 1:
		return options.Credentials[0].ConnectionID, nil
	case name == nil && len(usable) > 1:
		return "", fmt.Errorf("%w: more than one connection can sign in there: %s; ask the person which, and give it as connection", ErrInvalid, strings.Join(usable, ", "))
	case name == nil:
		return "", nil
	case options.Locked:
		return "", ErrSecretsLocked
	case len(usable) == 0:
		return "", fmt.Errorf("%w: no connection can sign in there; the person can add one in Settings, or leave connection empty to clone without", ErrInvalid)
	}
	return "", fmt.Errorf("%w: no connection of that name can sign in there; these can: %s", ErrInvalid, strings.Join(usable, ", "))
}

// projectFits refuses a project whose folder is taken, or missing, by now,
// and one its agent could not be linked to: before anything is made.
func (o *Orchestrator) projectFits(ctx context.Context, p *actionPerson, in createProjectInput) error {
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return err
	}
	for _, other := range projects {
		if other.Path != in.Folder {
			continue
		}
		if !p.agent.Allows(other.ID) {
			return conflict("%s is already the folder of another project, which you cannot open", in.Folder)
		}
		return conflict("%s is already the folder of the project %s", in.Folder, other.Name)
	}
	if in.Start == startExistingFolder {
		if info, err := os.Stat(in.Folder); err != nil || !info.IsDir() {
			return fmt.Errorf("%w: %s is not a folder on this machine", ErrInvalid, in.Folder)
		}
	} else if err := (newFolder{parent: filepath.Dir(in.Folder), name: filepath.Base(in.Folder)}).free(); err != nil {
		return err
	}
	if p.agent != nil && !in.Unlinked && len(p.agent.ProjectIDs) >= MaxAgentProjects {
		return errAgentLinksFull
	}
	return nil
}

// makeActionProject creates the project, linked to the thread's agent unless
// in says otherwise. The store links only an agent of the person's own
// (CreateLinkedProject). The built-in Agent has no links and reaches it anyway.
func (o *Orchestrator) makeActionProject(ctx context.Context, p *actionPerson, id string, in createProjectInput, runsIn string) (string, error) {
	by := projectMaker{key: id, owner: p.owner}
	if p.agent != nil && !in.Unlinked {
		by.agent = p.agent.ID
	}
	made, err := o.createProject(ctx, ProjectInput{Name: &in.Name, Path: &in.Folder, Description: &in.Description,
		NewFolder: in.Start == startNewFolder, RunsIn: runsIn}, by)
	if err != nil {
		return "", err
	}
	// Open tabs read their projects again, and the owner's their agents.
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	if by.agent != "" && p.agent.Shared {
		o.agentSharingChanged(ctx) // the project's members can use it now
	} else {
		o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: p.owner})
	}
	return made.ID, nil
}

// --- a clone and how it ends --------------------------------------------------------

func (o *Orchestrator) startActionClone(ctx context.Context, p *actionPerson, id string, c checkedClone, end func(ctx context.Context, work *folderWork, cause error) (func(), error)) error {
	work, err := openFolder(c.newFolder, id)
	if err != nil {
		return err
	}
	if _, err = o.startClone(c, &cloneAction{id: id, owner: p.owner, thread: p.thread, dir: work.dir,
		end: func(ctx context.Context, err error) (func(), error) { return end(ctx, work, err) },
	}); err != nil {
		work.discard()
		return err
	}
	// A thread deleted a moment ago had no clone to stop yet.
	if _, err := o.st.GetThreadSummary(ctx, p.owner, p.thread); errors.Is(err, store.ErrNotFound) {
		o.cancelActionClones(p.owner, p.thread)
	}
	return errGoesOn
}

// endActionClone finishes the project or cleanup for an action's clone and
// returns what settles the action once the clone job is no longer running.
func (o *Orchestrator) endActionClone(ctx context.Context, owner, thread, id string, in createProjectInput, runsIn string, work *folderWork, cause error) (func(), error) {
	target, stopped, err := o.endNewProjectClone(ctx, owner, thread, id, in, runsIn, work, cause)
	jobErr := err
	if stopped {
		jobErr = cause
	}
	if stopped && o.schedCtx.Err() != nil {
		// Nobody stopped it but the server: the next one settles it.
		return nil, jobErr
	}
	act, readErr := o.st.GetAgentAction(ctx, owner, thread, id)
	if errors.Is(readErr, store.ErrNotFound) {
		return nil, errors.Join(err, cause) // deleted with its thread
	}
	failed := undone(act)
	if stopped {
		failed = model.ActionRejected
	}
	if readErr != nil {
		o.log.Error("read an Agent action to settle it", "action", id, "err", readErr)
		return nil, jobErr
	}
	return func() {
		_, _ = o.settleAction(ctx, owner, thread, act, target, err, failed)
	}, jobErr
}

// endNewProjectClone makes the project once its repository is there, or
// removes what the clone left. stopped: a person or a stopping server ended
// it. It runs in the clone's job, which a stopping server waits for.
func (o *Orchestrator) endNewProjectClone(ctx context.Context, owner, thread, key string, in createProjectInput, runsIn string, work *folderWork, cause error) (project string, stopped bool, err error) {
	if err = cloneFailure(cause); err == nil {
		project, err = o.projectFromClone(ctx, owner, thread, key, in, runsIn, work)
	}
	if err != nil && !errors.Is(err, errProjectUnsure) {
		work.discard()
	}
	return project, errors.Is(cause, worktree.ErrCloneCanceled), err
}

// projectFromClone checks the person once more, minutes after they or their
// agent started the clone, and creates the project in its place.
func (o *Orchestrator) projectFromClone(ctx context.Context, owner, thread, id string, in createProjectInput, runsIn string, work *folderWork) (string, error) {
	p, err := o.actionOwner(ctx, owner, thread)
	if err != nil {
		return "", err
	}
	if !p.reader.CreatesProjects {
		return "", errNoNewProjects
	}
	if err := work.place(); err != nil {
		return "", err
	}
	return o.makeActionProject(ctx, p, id, in, runsIn)
}

// cloneFailure words a clone's end for the thread: never in git's own output,
// which can name anything.
func cloneFailure(err error) error {
	var said *worktree.GitSaidError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, worktree.ErrCloneCanceled):
		return fmt.Errorf("%w: it was stopped", errNotCloned)
	case errors.As(err, &said), !errors.Is(err, worktree.ErrClone), cloneReason(err) == worktree.ErrClone.Error():
		return fmt.Errorf("%w: git stopped with an error; clone it in a terminal to see which, then use that folder", errNotCloned)
	}
	return fmt.Errorf("%w: %s", errNotCloned, cloneReason(err))
}

// actionCloneJob is the id of the clone an action waits for, "" for none.
func (o *Orchestrator) actionCloneJob(action string) string {
	o.clones.mu.Lock()
	defer o.clones.mu.Unlock()
	for id, j := range o.clones.byID {
		if j.by != nil && j.by.id == action && j.view.State == CloneRunning {
			return id
		}
	}
	return ""
}

// stopActionClone stops an action's clone and waits a little for it to clean
// up and settle.
func (o *Orchestrator) stopActionClone(ctx context.Context, action string) {
	o.clones.mu.Lock()
	var ids []string
	for id, j := range o.clones.byID {
		if j.by != nil && j.by.id == action && j.active() {
			ids = append(ids, id)
		}
	}
	o.clones.mu.Unlock()
	for _, id := range ids {
		_, _ = o.CancelCloneJob(ctx, id)
	}
}

// cancelActionClones stops the clones of owner's thread, "" for each of
// theirs, that was deleted. They remove their folders.
func (o *Orchestrator) cancelActionClones(owner, thread string) {
	o.clones.mu.Lock()
	defer o.clones.mu.Unlock()
	for _, j := range o.clones.byID {
		if j.by != nil && j.by.owner == owner && (thread == "" || j.by.thread == thread) {
			j.cancel()
		}
	}
}

// madeProject finds the project of an action a stopped server was carrying
// out. Without one it removes the folder it was being made in: that is this
// action's by name. A folder that reached its place is left alone, since
// someone may use it by now.
func madeProject(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	made, err := o.st.GetProject(ctx, projectIDFor(id))
	if err == nil {
		return made.ID, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in createProjectInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	o.removeUnfinished(in, id)
	return "", nil
}

// removeUnfinished removes the folder a stopped server was making the project
// of key in.
func (o *Orchestrator) removeUnfinished(in createProjectInput, key string) {
	if in.Start == startExistingFolder || !filepath.IsAbs(in.Folder) {
		return
	}
	if err := os.RemoveAll(workFolder(in.Folder, key)); err != nil {
		o.log.Warn("remove the unfinished folder of a new project", "for", key, "err", err)
	}
}
