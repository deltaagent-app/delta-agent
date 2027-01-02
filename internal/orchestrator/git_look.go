package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// Delta Agent's own Git trusts nothing an isolated agent can have written
// (package gitguard). The Git a person runs in a terminal does, and nothing
// here can stop it. So the sweep looks at the repository of every run in a
// container, in the sandbox or under the agent user, and the task says when
// that Git would meet something:
//
//   - a file the container had mounted read-only was replaced on the host
//     (git config, git push -u), so the container can write it until the
//     task's next run. A run in the sandbox mounts none of them: its task has
//     a Git folder of its own;
//   - the configuration has a setting that may run a program and was not there
//     before the first such task;
//   - the folder no longer leads to its own repository.
//
// Each is a warning on the task while it lasts, and a timeline event with a
// line in the conversation the first time. What an agent planted stays after
// its run, so an ended run is looked at once more, and again until the
// configuration is clean. Runs on a runner are looked at by the runner.

// gitLookTimeout bounds one look at a repository.
const gitLookTimeout = 5 * time.Second

// gitKeysShown bounds how many settings a message names.
const gitKeysShown = 5

const (
	eventGitWritable = "git.config_writable"
	eventGitProgram  = "git.config_program"
	eventGitMoved    = "git.repository_moved"
)

var (
	msgGitWritable = i18n.Define("server.status.gitWritable",
		"Git on this task's machine replaced {files} while the task's container was running. The container can now write there, "+
			"and the Git you run yourself trusts it. Stop the task and retry it to protect it again. "+
			"Before you use Git in this repository, check its settings: git --no-pager config --local --list",
		"Status line in a task's conversation. {files} is one or more paths. Keep the command as it is.")
	msgGitProgram = i18n.Define("server.status.gitProgram",
		"The Git configuration of this task's repository has settings that may run a program and were not there before its first task: {settings}. "+
			"Delta Agent runs no Git there until they are gone, but the Git you run yourself would use them. "+
			"If you did not add them, remove them from .git/config with a text editor before you use Git there.",
		"Status line in a task's conversation. {settings} is a list of Git setting names such as core.fsmonitor.")
	msgGitMoved = i18n.Define("server.status.gitMoved",
		"The .git of this task's folder no longer leads to the repository it had when the task started. "+
			"Delta Agent runs no Git there. Do not use Git there yourself before you know what changed it.",
		"Status line in a task's conversation.")

	msgWarnGitWritable = i18n.Define("server.task.warning.gitWritable",
		"the container can write {files}, which the Git you run yourself trusts; stop and retry the task to protect it again",
		"Advisory on a task in a container. {files} is one or more paths. Lowercase: several advisories are joined with a semicolon.")
	msgWarnGitProgram = i18n.Define("server.task.warning.gitProgram",
		"the repository's Git configuration may run a program: check {settings} in .git/config before you use Git there",
		"Advisory on a task. {settings} is a list of Git setting names such as core.fsmonitor. Lowercase: several advisories are joined with a semicolon.")
	msgWarnGitMoved = i18n.Define("server.task.warning.gitMoved",
		"the folder's .git no longer leads to its own repository; do not use Git there before you know why",
		"Advisory on a task. Lowercase: several advisories are joined with a semicolon.")
)

// gitWatch is the sweep's view of the repository one run works in. Only the
// sweep goroutine touches it.
type gitWatch struct {
	runID, runnerID, dir string
	sandboxed            bool
	// ended is set once the run is over and was looked at since.
	ended bool
	// told are the events on the timeline already, with what they name.
	told map[string]bool
}

// gitIsolated reports whether agents run in a container or as another user.
func (o *Orchestrator) gitIsolated() bool {
	return o.containerEnabled() || o.conf().AgentUser.Enabled()
}

// noteGitMounts records what run's container, about to start in dir on h, has
// mounted read-only. Without it a lost mount goes unnoticed, which is no reason
// not to start.
func (o *Orchestrator) noteGitMounts(ctx context.Context, h *host, run model.Run, dir string) {
	ctx, cancel := context.WithTimeout(ctx, gitLookTimeout)
	defer cancel()
	var err error
	switch {
	case !h.remote():
		err = o.guard.Started(ctx, run.ID, dir)
	case h.rc.hello.Has(runnerapi.FeatureGitLook):
		req := runnerapi.GitLookRequest{RunID: run.ID, Dir: dir, Start: true}
		err = h.call(ctx, gitLookTimeout, runnerapi.PathGitLook, req, nil)
	}
	if err != nil {
		o.log.Warn("git mounts of a container not recorded", "run", run.ID, "err", err)
	}
}

// lookGit looks at w's repository where the run is. ok is false when that
// machine gives no answer now.
func (o *Orchestrator) lookGit(ctx context.Context, w *gitWatch, end bool) (look gitguard.Look, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, gitLookTimeout)
	defer cancel()
	if w.runnerID == "" {
		look, err := o.guard.Look(ctx, w.runID, w.dir)
		if err != nil {
			o.log.Debug("look at a run's repository", "run", w.runID, "err", err)
			return look, false
		}
		if end {
			o.guard.Ended(w.runID)
		}
		return look, true
	}
	rc := o.runnerConn(w.runnerID)
	if rc == nil {
		return look, false
	}
	if !rc.hello.Has(runnerapi.FeatureGitLook) {
		return look, true
	}
	var out runnerapi.GitLookResponse
	req := runnerapi.GitLookRequest{RunID: w.runID, Dir: w.dir, End: end}
	if err := rc.callWithin(ctx, gitLookTimeout, runnerapi.PathGitLook, req, &out); err != nil {
		o.log.Debug("look at a run's repository on its runner", "run", w.runID, "err", err)
		return look, false
	}
	return gitguard.Look{Replaced: out.Replaced, Programs: out.Programs, Moved: out.Moved}, true
}

// watchGit looks at the repository of every live isolated run, and of ended
// ones until nothing is left to warn about. runs is the sweep's snapshot.
func (o *Orchestrator) watchGit(ctx context.Context, runs []sweepRun) {
	if !o.gitIsolated() {
		// Only the sandbox isolates a run then.
		runs = slices.DeleteFunc(slices.Clone(runs), func(r sweepRun) bool { return !r.sandboxed })
		for id, w := range o.gitWatches {
			if w.sandboxed {
				continue
			}
			if o.setGitLook(id, gitguard.Look{}) {
				o.publish(events.TaskUpdated, id, "", 0)
			}
			delete(o.gitWatches, id)
		}
	}
	if o.gitWatches == nil {
		o.gitWatches = make(map[string]*gitWatch)
	}
	// A runner that does not answer in time is not asked again this pass: the
	// other runs need the rest of it.
	silent := make(map[string]bool)
	lookGit := func(w *gitWatch, end bool) (gitguard.Look, bool) {
		if silent[w.runnerID] {
			return gitguard.Look{}, false
		}
		begun := time.Now()
		look, ok := o.lookGit(ctx, w, end)
		if !ok && w.runnerID != "" && time.Since(begun) >= gitLookTimeout {
			silent[w.runnerID] = true
		}
		return look, ok
	}
	live := make(map[string]bool, len(runs))
	for _, r := range runs {
		live[r.taskID] = true
		w := o.gitWatches[r.taskID]
		if w == nil || w.runID != r.runID {
			if w != nil && !w.ended {
				_, _ = lookGit(w, true)
			}
			w = &gitWatch{runID: r.runID, runnerID: r.runnerID, dir: r.dir, sandboxed: r.sandboxed, told: o.gitTold(ctx, r.taskID, r.runID)}
			o.gitWatches[r.taskID] = w
		}
		if look, ok := lookGit(w, false); ok {
			o.tellGit(ctx, r.taskID, w, look)
		}
	}
	for id, w := range o.gitWatches {
		// A run that the snapshot leaves out can still be going, on a runner
		// that is away.
		if live[id] || o.runStillActive(id, w.runID) {
			continue
		}
		look, ok := lookGit(w, true)
		if !ok {
			continue
		}
		w.ended = true
		look.Replaced = nil // the container is gone
		if _, err := o.st.GetTask(ctx, id); errors.Is(err, store.ErrNotFound) {
			look = gitguard.Look{}
		} else {
			o.tellGit(ctx, id, w, look)
		}
		if len(look.Programs) == 0 && !look.Moved {
			o.setGitLook(id, look)
			delete(o.gitWatches, id)
		}
	}
}

// gitTold reads back what the timeline says of run, for a server that was
// restarted.
func (o *Orchestrator) gitTold(ctx context.Context, taskID, runID string) map[string]bool {
	told := map[string]bool{}
	list, err := o.st.TaskEvents(ctx, taskID, eventGitWritable, eventGitProgram, eventGitMoved)
	if err != nil {
		o.log.Debug("read timeline", "task", taskID, "err", err)
	}
	for _, ev := range list {
		if ev.RunID == runID {
			names, _ := ev.Payload["names"].(string)
			told[ev.Type+" "+names] = true
		}
	}
	return told
}

// tellGit puts look on the task.
func (o *Orchestrator) tellGit(ctx context.Context, taskID string, w *gitWatch, look gitguard.Look) {
	tell := func(typ, arg, names string, m i18n.Message) {
		if w.told[typ+" "+names] {
			return
		}
		w.told[typ+" "+names] = true
		o.log.Warn("sweep: a person's own Git is exposed", "task", taskID, "event", typ, "names", names)
		o.timeline(ctx, taskID, w.runID, typ, map[string]any{"names": names})
		o.appendRunStatus(ctx, taskID, w.runID, m, i18n.Args{arg: names})
	}
	if len(look.Replaced) > 0 {
		tell(eventGitWritable, "files", strings.Join(look.Replaced, ", "), msgGitWritable)
	}
	if len(look.Programs) > 0 {
		tell(eventGitProgram, "settings", gitKeys(look.Programs), msgGitProgram)
	}
	if look.Moved {
		tell(eventGitMoved, "names", "", msgGitMoved)
	}
	if o.setGitLook(taskID, look) {
		o.publish(events.TaskUpdated, taskID, w.runID, 0)
	}
}

// setGitLook keeps look for the task's warnings and reports whether it is
// another one than before.
func (o *Orchestrator) setGitLook(taskID string, look gitguard.Look) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	old := o.gitLooks[taskID]
	if slices.Equal(old.Replaced, look.Replaced) && slices.Equal(old.Programs, look.Programs) && old.Moved == look.Moved {
		return false
	}
	if o.gitLooks == nil {
		o.gitLooks = make(map[string]gitguard.Look)
	}
	o.gitLooks[taskID] = look
	if len(look.Replaced) == 0 && len(look.Programs) == 0 && !look.Moved {
		delete(o.gitLooks, taskID)
	}
	return true
}

// addGitWarnings adds what the last look at the task's repository found.
func (o *Orchestrator) addGitWarnings(w *warnings, taskID string) {
	o.mu.Lock()
	look := o.gitLooks[taskID]
	o.mu.Unlock()
	if len(look.Replaced) > 0 {
		w.add(msgWarnGitWritable, i18n.Args{"files": strings.Join(look.Replaced, ", ")})
	}
	if len(look.Programs) > 0 {
		w.add(msgWarnGitProgram, i18n.Args{"settings": gitKeys(look.Programs)})
	}
	if look.Moved {
		w.add(msgWarnGitMoved, nil)
	}
}

// gitKeys names the first settings of keys.
func gitKeys(keys []string) string {
	if len(keys) > gitKeysShown {
		return strings.Join(keys[:gitKeysShown], ", ") + ", …"
	}
	return strings.Join(keys, ", ")
}
