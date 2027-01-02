package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// Feature modules.
//
// A module is a group of optional features: issues, fleet, library,
// artifacts, bake-offs, automations, connections, git review, insights. The
// global set is config.toml's [modules] enabled with its live override
// (modules.enabled); a project's own switches (project.modules) turn any
// module on or off for that project.
//
// The orchestrator enforces what a module means for agents: a module that is
// off is not taught (its context section and guide are left out), gives
// nothing (connections are not loaded), starts no work (subtask blocks,
// schedule occurrences and trigger fires are refused) and files nothing (an
// artifact, learnings or issue block stays in the agent's reply, see
// heldBlocks). It never deletes anything, and the API keeps answering:
// hiding a page is the UI's half.

// projectModules returns the effective module set of a project: the global
// set with the project's own switches applied. An unfiled task (no project)
// follows the global set, and so does a project whose row cannot be read, so
// a transient read error never changes what a task is taught.
func (o *Orchestrator) projectModules(ctx context.Context, projectID string) modules.Set {
	global := o.conf().Modules.Set()
	projectID = strings.TrimSpace(projectID)
	if projectID == "" || o.st == nil {
		return global
	}
	overrides, err := o.st.ProjectModules(ctx, projectID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, context.Canceled) {
			o.log.Debug("modules: read project switches", "project", projectID, "err", err)
		}
		return global
	}
	return global.With(overrides)
}

// moduleOn reports whether module key is on in a project.
func (o *Orchestrator) moduleOn(ctx context.Context, projectID, key string) bool {
	return o.projectModules(ctx, projectID).On(key)
}

// fillProjectModules sets the response-only effective module list.
func (o *Orchestrator) fillProjectModules(p *model.Project) {
	if p == nil {
		return
	}
	if p.Modules == nil {
		p.Modules = map[string]bool{}
	}
	p.EnabledModules = o.conf().Modules.Set().With(p.Modules).Keys()
}

// normalizeProjectModules checks a project's module switches: every key
// names a module. An empty or nil map clears them, so the project follows
// the global set again.
func normalizeProjectModules(in map[string]bool) (map[string]bool, error) {
	out := make(map[string]bool, len(in))
	for key, on := range in {
		key = strings.TrimSpace(key)
		if !modules.Known(key) {
			return nil, fmt.Errorf("%w: modules: unknown module %q (choose from %s)",
				ErrInvalid, key, strings.Join(modules.Keys(), ", "))
		}
		out[key] = on
	}
	return out, nil
}

// moduleOffReason is the human sentence for a refusal caused by a module
// that is off in a project.
func moduleOffReason(key string) string {
	return fmt.Sprintf("the %s module is off in this project (Settings > Modules)", moduleLabel(key))
}

// moduleLabel is a module's name as Settings shows it, or its key.
func moduleLabel(key string) string {
	for _, m := range modules.Catalog() {
		if m.Key == key {
			return m.Label
		}
	}
	return key
}

// msgBlockHeld is the status line of a block held because its module is off.
// Each branch is a module whose block the tailer holds; other names any
// other by its label.
var msgBlockHeld = i18n.Define("server.status.blockHeld",
	"{module, select, "+
		"artifacts {Artifact not published: the Artifacts module is off in this project (Settings > Modules).} "+
		"library {Learning not proposed: the Library module is off in this project (Settings > Modules).} "+
		"issues {Issue not filed: the Issues module is off in this project (Settings > Modules).} "+
		"other {Block not used: the {label} module is off in this project (Settings > Modules).}} "+
		"The block stays in the reply above.",
	"Status line in a task's conversation, for a block the agent wrote whose module is off. "+
		"Artifacts, Library and Issues are module names as Settings > Modules shows them; {label} is another module's.")

// heldBlocks speaks for the blocks of one agent reply that the tailer left
// in place because their module is off in the project: a delta-agent:artifact
// block with Artifacts off, delta-agent:learnings with Library off, and
// delta-agent:issue with Issues off. Filing them would put the
// finding where the human cannot see it, under a page the project hid, and
// the stripped reply would not show it either; so the block stays in the
// reply and one status line per module says why nothing was filed. Each
// gets a timeline row like a refused subtask block.
func (o *Orchestrator) heldBlocks(ctx context.Context, taskID, runID string, held []string) {
	for _, key := range held {
		o.timeline(ctx, taskID, runID, heldBlockEvent(key), map[string]any{
			"reason": "module_off", "module": key,
		})
		o.appendRunStatus(ctx, taskID, runID, msgBlockHeld, i18n.Args{"module": key, "label": moduleLabel(key)})
	}
}

// blockHeldBefore reports whether the run already stored this reply with a
// block of the kind complete finds, which only a module that was off leaves
// there. The conversation said then that the block was not filed, so reading
// the log again (a restart, a runner that reconnects) must not file it, even
// with the module on by now. A reply stored without the block, or not at all,
// was not held: its capture runs again, in case the first one was cut short.
func (o *Orchestrator) blockHeldBefore(ctx context.Context, runID, sourceKey string, complete func(string) bool) bool {
	stored, err := o.st.MessageBySource(ctx, runID, sourceKey)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("modules: read stored reply", "run", runID, "err", err)
		}
		return false
	}
	return stored != nil && !stored.Partial && complete(stored.Content)
}

// replyRef is one reply's place in its run's log: what tells it apart from
// any other when the log is read again. at is the log's own time for it.
type replyRef struct {
	runID     string
	sourceKey string
	at        time.Time
}

// replyCaptured reports whether a reply's blocks of a module were handled
// when the reply was read before.
func (o *Orchestrator) replyCaptured(ctx context.Context, reply replyRef, module string) bool {
	blocks, done, err := o.st.ReplyCaptured(ctx, reply.runID, reply.sourceKey, module, reply.at)
	if err != nil && ctx.Err() == nil {
		o.log.Warn("modules: read reply mark", "run", reply.runID, "module", module, "err", err)
	}
	return err == nil && (done || blocks > 0)
}

// markReplyCaptured records that a reply's blocks of a module were handled.
// A reader that was stopped marks nothing: its writes were refused as well.
func (o *Orchestrator) markReplyCaptured(ctx context.Context, reply replyRef, module string) {
	if err := o.st.MarkReplyCaptured(ctx, reply.runID, reply.sourceKey, module); err != nil && ctx.Err() == nil {
		o.log.Warn("modules: mark reply", "run", reply.runID, "module", module, "err", err)
	}
}

// heldBlockEvent is the timeline row that records a held block.
func heldBlockEvent(key string) string {
	switch key {
	case modules.Artifacts:
		return "artifact.refused"
	case modules.Library:
		return "learning.refused"
	case modules.Issues:
		return "issue.refused"
	}
	return key + ".refused"
}
