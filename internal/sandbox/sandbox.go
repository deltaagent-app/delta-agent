// Package sandbox carries out a run's sandbox recipe (model.SandboxRecipe)
// for the server and the runner alike: it refuses a recipe this build cannot
// carry out, and turns one into what a container starts with. How the recipe
// is made is the orchestrator's (sandbox_recipe.go).
package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
)

// refusal is what the gateway answers for a host the recipe does not allow,
// with why nobody is asked about it.
func refusal(r *model.SandboxRecipe) string {
	const no = "this task's sandbox does not allow this host"
	switch {
	case r.Mode == model.PermissionReadOnly:
		return no + ": in Read only a task reaches its model and nothing else, and nobody is asked"
	case r.Mode == model.PermissionSandbox:
		return no + ": this task runs unattended, so nobody is asked. " +
			"Go on without it, and say in your reply which host, with its port, the work needs"
	case r.Hosts.Other.Want == model.SandboxAsk && r.Hosts.Other.Now != model.SandboxAsk:
		return no + ", and a runner of an older build cannot ask a person about it. " +
			"Say in your reply which host, with its port, the work needs"
	}
	return no
}

// carriedOut are the values of each rule's Now that this build carries out. A
// rule that learns to enforce more adds its word here, in the same change.
var carriedOut = []struct {
	name string
	rule func(*model.SandboxRecipe) model.SandboxRule
	now  []string
}{
	{"commits", func(r *model.SandboxRecipe) model.SandboxRule { return r.Commits },
		[]string{model.SandboxNone, model.SandboxOwnBranch, model.SandboxAnyBranch}},
	{"push", func(r *model.SandboxRecipe) model.SandboxRule { return r.Push },
		[]string{model.SandboxNone, model.SandboxAgent, model.SandboxAsk, model.SandboxOwnBranch}},
	{"api", func(r *model.SandboxRecipe) model.SandboxRule { return r.API },
		[]string{model.SandboxReading, model.SandboxTask}},
	{"ask_secrets", func(r *model.SandboxRecipe) model.SandboxRule { return r.AskSecrets },
		[]string{model.SandboxNone, model.SandboxAsk, model.SandboxRefuse}},
	{"tools", func(r *model.SandboxRecipe) model.SandboxRule { return r.Tools },
		[]string{model.SandboxAgent, model.SandboxReading, model.SandboxAllowedAsk, model.SandboxAllowed, model.SandboxAllButAsk}},
	{"hosts", func(r *model.SandboxRecipe) model.SandboxRule { return r.Hosts.Other },
		// Any host is a direct network, or a run from before the gateway told
		// public addresses apart.
		[]string{model.SandboxRefuse, model.SandboxPublic, model.SandboxAnyHost, model.SandboxAsk}},
}

// Check refuses a recipe that a container of this build cannot carry out: an
// unknown version, part or rule, or a combination it has no way to enforce.
// The start then fails, since leaving a rule out would show a limit that does
// not hold.
func Check(r *model.SandboxRecipe) error {
	if r == nil {
		return errors.New("the run has no sandbox recipe")
	}
	if r.Version != model.SandboxRecipeVersion {
		return fmt.Errorf("sandbox recipe version %d is not one this build carries out (%d)", r.Version, model.SandboxRecipeVersion)
	}
	switch r.Mode {
	case model.PermissionReadOnly, model.PermissionAsk, model.PermissionSandbox, model.PermissionFull:
	default:
		return fmt.Errorf("the sandbox has no permission mode %q", r.Mode)
	}
	seen := map[string]bool{}
	for _, m := range r.Mounts {
		switch m.Part {
		case model.SandboxWorkspace, model.SandboxGit, model.SandboxArtifacts, model.SandboxHome, model.SandboxTemp,
			model.SandboxSignInFolder, model.SandboxPersonal:
		default:
			return fmt.Errorf("the sandbox has no part %q", m.Part)
		}
		if m.Access != model.SandboxRead && m.Access != model.SandboxWrite {
			return fmt.Errorf("the sandbox has no access %q for %s", m.Access, m.Part)
		}
		if seen[m.Part] {
			return fmt.Errorf("the sandbox lists %s twice", m.Part)
		}
		seen[m.Part] = true
	}
	for _, part := range []string{model.SandboxHome, model.SandboxTemp} {
		if r.Access(part) != model.SandboxWrite {
			return fmt.Errorf("a container always has a writable %s folder; this recipe asks for another", part)
		}
	}
	// What is mounted beside the home holds only for a home of the task's own:
	// an agent's has its sign-in in it.
	if !r.OwnHome() && (seen[model.SandboxSignInFolder] || seen[model.SandboxPersonal]) {
		return errors.New("the sandbox recipe has a sign-in folder or personal files without a home of the task's own")
	}
	if seen[model.SandboxPersonal] && r.Access(model.SandboxPersonal) != model.SandboxRead {
		return errors.New("the sandbox recipe lets the task write the person's own files")
	}
	workspace := r.Access(model.SandboxWorkspace)
	if workspace == "" {
		return errors.New("the sandbox recipe has no workspace")
	}
	// The git folder can lie inside the workspace, where one mount holds both.
	if r.Access(model.SandboxGit) != workspace {
		return errors.New("a container cannot give the git folder another access than the workspace yet")
	}
	if seen[model.SandboxArtifacts] && r.Access(model.SandboxArtifacts) != model.SandboxWrite {
		return errors.New("the sandbox recipe has an artifact folder that cannot be written")
	}
	for _, c := range carriedOut {
		if now := c.rule(r).Now; !slices.Contains(c.now, now) {
			return fmt.Errorf("this build cannot carry out %q for %s", now, c.name)
		}
	}
	// What switches the search off is the agent's own setting, and the recipe
	// must say so.
	if s := r.WebSearch; s != nil && *s != (model.SandboxRule{Want: model.SandboxNone, Now: model.SandboxAgent}) &&
		*s != (model.SandboxRule{Want: model.SandboxProvider, Now: model.SandboxProvider}) {
		return fmt.Errorf("this build cannot carry out %q as %q for web_search", s.Want, s.Now)
	}
	// No commits holds because the git folder cannot be written.
	if (r.Commits.Now == model.SandboxNone) != (workspace == model.SandboxRead) {
		return errors.New("the sandbox recipe's commits and git folder contradict each other")
	}
	// Its own branch is all it can change only in a Git folder of its own. A
	// recipe from before tasks had one says any branch, and shares.
	if r.Commits.Now == model.SandboxOwnBranch && !r.OwnGit() || r.Commits.Now == model.SandboxAnyBranch && r.OwnGit() {
		return errors.New("the sandbox recipe's commits and the Git folder it shares contradict each other")
	}
	switch r.Network {
	case "":
	case model.SandboxDirect:
		if r.Mode == model.PermissionReadOnly {
			return errors.New("read only reaches its model and nothing else, so it has no direct network")
		}
		if r.Hosts.Other.Now != model.SandboxAnyHost {
			return errors.New("a direct network refuses no host, which this recipe asks for")
		}
	default:
		return fmt.Errorf("the sandbox has no network %q", r.Network)
	}
	_, _, err := hostRules(r)
	return err
}

// hostRules are the recipe's hosts as the gateway's rules: those this build
// knows for the agent's model, and those a person listed or configured.
func hostRules(r *model.SandboxRecipe) (builtin, listed []egress.Rule, err error) {
	if builtin, err = egress.ParseRules(r.Hosts.Model); err == nil {
		listed, err = egress.ParseRules(slices.Concat(r.Hosts.OwnModel, r.Hosts.List))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("the sandbox recipe's hosts: %w", err)
	}
	return builtin, listed, nil
}

// Direct reports whether the run has a network of its own. Its gateway then
// serves Delta Agent's API and is no proxy.
func Direct(r *model.SandboxRecipe) bool { return r != nil && r.Network == model.SandboxDirect }

// Policy is what the run's gateway lets through: the recipe's hosts, and in
// Full auto every public one. It is nil on a direct network, where the gateway
// is not the way out.
func Policy(r *model.SandboxRecipe) (*egress.Policy, error) {
	if err := Check(r); err != nil {
		return nil, err
	}
	if Direct(r) {
		return nil, nil
	}
	if r.Hosts.Other.Now == model.SandboxAnyHost {
		return egress.NewOpenPolicy(), nil
	}
	builtin, listed, err := hostRules(r)
	if err != nil {
		return nil, err
	}
	p := egress.NewSandboxPolicy(r.Hosts.Other.Now == model.SandboxPublic, builtin, listed)
	p.Refusal = refusal(r)
	return p, nil
}

// ReadOnlyGit is tree, the mounts of a workspace and its git folder, with all
// but the workspace read-only: for what runs next to a task that has a Git
// folder of its own, on files its agent wrote.
func ReadOnlyGit(tree []container.Mount, cwd string) []container.Mount {
	out := slices.Clone(tree)
	git := filepath.Join(cwd, ".git")
	for i := range out {
		out[i].ReadOnly = out[i].ReadOnly || out[i].Source != cwd
	}
	mounted := slices.ContainsFunc(out, func(m container.Mount) bool { return cmp.Or(m.Target, m.Source) == git })
	if info, err := os.Lstat(git); !mounted && err == nil && info.IsDir() {
		// Right behind the workspace: what is mounted inside it stays on top.
		at := slices.IndexFunc(out, func(m container.Mount) bool { return m.Source == cwd })
		out = slices.Insert(out, at+1, container.Mount{Source: git, ReadOnly: true})
	}
	return out
}

// Mounts gives tree, the mounts of the workspace cwd and its git folder, the
// access the recipe allows. With a read-only workspace every one of them is
// read-only, and the artifact folder is mounted over it writable; it is
// created first, since the container cannot.
//
// A recipe that gives the run the home every container shares starts nothing:
// the sign-ins of all agents are in it. Check takes one, for the gateway of a
// run that had it before agents had homes of their own.
//
// The result belongs in front of the container's other mounts.
func Mounts(r *model.SandboxRecipe, tree []container.Mount, cwd string) ([]container.Mount, error) {
	if err := Check(r); err != nil {
		return nil, err
	}
	if !r.ApartHome() {
		return nil, errors.New("the sandbox recipe gives the agent the home every container shares, where other agents' sign-ins are")
	}
	out := slices.Clone(tree)
	if r.Access(model.SandboxWorkspace) == model.SandboxWrite {
		return out, nil
	}
	for i := range out {
		out[i].ReadOnly = true
	}
	if r.Access(model.SandboxArtifacts) == "" {
		return out, nil
	}
	dir, err := artifactFolder(cwd)
	if err != nil {
		return nil, err
	}
	return append(out, container.Mount{Source: dir}), nil
}

// artifactFolder creates the artifact folder of the workspace cwd. A link in
// its place, which a repository can hold, is refused: the engine would follow
// it and make whatever it points at writable.
func artifactFolder(cwd string) (string, error) {
	dir := filepath.Join(cwd, artifacts.WorkDir)
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		return "", fmt.Errorf("the artifact folder %s is not a folder", dir)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the artifact folder: %w", err)
	}
	if _, err := artifacts.EnsureWorkDir(cwd); err != nil {
		return "", fmt.Errorf("the artifact folder: %w", err)
	}
	return dir, nil
}
