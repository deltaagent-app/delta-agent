package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// storedProjects lists the projects that are not archived, read from the
// database without writing to it; none when there is no database yet.
func storedProjects(ctx context.Context, cfg config.Config) ([]model.Project, error) {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer st.Close()
	projects, err := st.ListProjects(ctx, store.ProjectFilter{})
	if err != nil {
		return nil, fmt.Errorf("%w (a database older than this build: start the server once to upgrade it)", err)
	}
	return projects, nil
}

// findProject is the project named by arg: its id, its name (ignoring
// case) or its folder.
func findProject(projects []model.Project, arg string) (*model.Project, error) {
	arg = strings.TrimSpace(arg)
	for i := range projects {
		if projects[i].ID == arg {
			return &projects[i], nil
		}
	}
	var named []*model.Project
	for i := range projects {
		if strings.EqualFold(projects[i].Name, arg) {
			named = append(named, &projects[i])
		}
	}
	if len(named) == 1 {
		return named[0], nil
	}
	if len(named) > 1 {
		return nil, fmt.Errorf("%d projects are named %q; give the project's id or folder", len(named), arg)
	}
	if abs, err := filepath.Abs(config.Expand(arg)); err == nil {
		for i := range projects {
			if filepath.Clean(projects[i].Path) == abs {
				return &projects[i], nil
			}
		}
	}
	return nil, fmt.Errorf("no project %q (give its id, name or folder)", arg)
}

// projectPlan is the image p's task containers run in, on rt.
func projectPlan(ctx context.Context, cfg config.Config, p model.Project, rt container.Runtime) (container.ImagePlan, error) {
	return container.ResolveImage(ctx, container.ImageRequest{
		Source: p.ContainerImageSource, Image: p.ContainerImage,
		ProjectDir: p.Path, DefaultImage: cfg.Container.Image,
		UID: os.Getuid(), GID: os.Getgid(), AgentRoot: rt.AgentIsRoot(), Home: cfg.Container.Home,
	})
}

// Where a project's image comes from, and what a built image installed.
// [container] is a setting; devcontainer, service and features are the
// devcontainer's own words.
var (
	msgPlanBuiltin = i18n.Define("server.health.container.plan.builtin", "Delta Agent's built-in image",
		"Settings › Health: where a project's task containers' image comes from.")
	msgPlanConfigured = i18n.Define("server.health.container.plan.configured", "the [container] image",
		"Settings › Health: where a project's image comes from: the image the [container] setting names. Keep [container].")
	msgPlanImage = i18n.Define("server.health.container.plan.image", "the project's image {base} with the agents added",
		"Settings › Health: where a project's image comes from. {base} is an image name.")
	msgPlanDevcontainer = i18n.Define("server.health.container.plan.devcontainer",
		"devcontainer {definition}"+
			"{compose, select, yes {, service {service} of {composeFiles}} other {}}"+
			"{built, select, yes {, built from {dockerfile}} other { on {base}}}"+
			"{featured, select, yes {, with features {features}} other {}}, with the agents added",
		"Settings › Health: where a project's image comes from: its devcontainer. {definition}, {composeFiles} and {dockerfile} are files; {service} a Compose service; {base} an image; {features} a list of feature ids. devcontainer is the format's name.")
	msgFeature = i18n.Define("server.health.container.feature",
		"{id}{version, select, none {} other { {version}}}{source, select, none {} other { from {source}}}{dependency, select, yes { (a dependency)} other {}}",
		"Settings › Health: one devcontainer feature a project's image installed. {id} and {version} are the feature's; {source} where it came from (an image reference), or none.")
)

// describePlan says where plan's image comes from: a *i18n.Msg, or for a
// kind this build does not know, the kind.
func describePlan(plan container.ImagePlan) any {
	switch plan.Kind {
	case container.KindBuiltin:
		return msgPlanBuiltin.Msg(nil)
	case container.KindConfigured:
		return msgPlanConfigured.Msg(nil)
	case container.KindImage:
		return msgPlanImage.Msg(i18n.Args{"base": plan.Base})
	case container.KindDevcontainer:
		return msgPlanDevcontainer.Msg(i18n.Args{
			"definition": plan.Definition,
			"compose":    yesNo(plan.Service != ""), "service": plan.Service, "composeFiles": strings.Join(plan.ComposeFiles, " + "),
			"built": yesNo(plan.Dockerfile != ""), "dockerfile": plan.Dockerfile, "base": plan.Base,
			"featured": yesNo(len(plan.Features) > 0), "features": strings.Join(plan.Features, ", "),
		})
	}
	return plan.Kind
}

// describePlanText is describePlan in English, for the command line.
func describePlanText(plan container.ImagePlan) string {
	if m, ok := describePlan(plan).(*i18n.Msg); ok {
		return i18n.Render(m)
	}
	return plan.Kind
}

// describeFeature is one installed feature, for doctor.
func describeFeature(f container.InstalledFeature) *i18n.Msg {
	args := i18n.Args{"id": f.ID, "version": "none", "source": "none", "dependency": yesNo(f.Dependency)}
	if f.Version != "" {
		args["version"] = f.Version
	}
	switch {
	case f.Resolved != "":
		args["source"] = f.Resolved
	case f.Ref != "":
		args["source"] = f.Ref
	}
	return msgFeature.Msg(args)
}

// buildOptions are the engine options for building a project's image from
// the command line: the build context copy goes under the data directory,
// a context holding the server's state is refused, and the registry logins
// that reach projectID download its private features and pull its private
// base images.
func buildOptions(cfg config.Config, out io.Writer, projectID string) container.BuildOptions {
	return container.BuildOptions{
		Out:        out,
		ScratchDir: filepath.Join(cfg.Storage.DataDir, "container", "build"),
		Protected:  []string{cfg.Storage.DataDir, cfg.Server.DB},
		Logins:     cliRegistryLogins(cfg, projectID),
	}
}

// cliRegistryLogins looks a registry's login up for a build from the
// command line, reading the database without writing to it, only when a
// registry asks for credentials.
func cliRegistryLogins(cfg config.Config, projectID string) container.RegistryLogins {
	return func(ctx context.Context, registry string) (*container.RegistryLogin, error) {
		st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		defer st.Close()
		l, err := orchestrator.RegistryLoginsOffline(cfg, st, projectID)(ctx, registry)
		if errors.Is(err, orchestrator.ErrSecretsLocked) {
			return nil, fmt.Errorf("%w (with token_sha256 only the server opens the key: start a task of the project, which builds its image there)", err)
		}
		return l, err
	}
}

// The project image checks. {project} is a project's name; {error} a raw
// error, in English; a note is the devcontainer reading's own, in English.
var (
	msgProjectsTitle = i18n.Define("server.health.container.projects.title", "Project images",
		"Settings › Health: the title of the check of which image each project's task containers run in.")
	msgProjectTitle = i18n.Define("server.health.container.project.title", "Image of project {project}",
		"Settings › Health: the title of the check of the image one project's task containers run in.")
	msgProjectsUnread = i18n.Define("server.health.container.projects.unread", "container images of projects: {error}",
		"Settings › Health: a check's finding, in lower case like the other findings: the projects could not be read.")
	msgProjectBroken = i18n.Define("server.health.container.project.broken",
		"project {project}: {error}; its tasks fail to start until it is fixed or another image is chosen in its settings",
		"Settings › Health: a check's finding: a project's image cannot be worked out, such as from a broken devcontainer.")
	msgProjectRunsIn = i18n.Define("server.health.container.project.runsIn",
		"project {project} runs in {image} ({plan})"+
			"{state, select, unread { (could not inspect it: {error})} "+
			"outdated {; its agents are older than Delta Agent's image, so it is rebuilt when the next task starts} "+
			"build {; it is built when the next task starts (minutes), or run `delta-agent container build --project {id}`} "+
			"other {}}",
		"Settings › Health: a check's finding. {image} is an image name; {plan} says where it comes from, worded by its own message; {id} is the project's id. The command in backticks stays as it is.")
	msgProjectFeature = i18n.Define("server.health.container.project.feature", "project {project}: feature {feature}",
		"Settings › Health: a check's finding: a feature the project's image installed, worded by its own message.")
	msgProjectNote = i18n.Define("server.health.container.project.note", "project {project}: {note}",
		"Settings › Health: a check's finding. {note} is a note on the project's devcontainer, worded by its own message.")
	msgProjectsDefault = i18n.Define("server.health.container.projects.default",
		"{count, plural, one {# project runs} other {# projects run}} in the default image {image}",
		"Settings › Health: a check's finding. {image} is an image name.")
)

// checkProjectImages reports which image each project's task containers
// run in. A project in the default image is counted, not listed, unless
// its devcontainer is set aside for a reason worth reading. With rt nil
// the images are not inspected.
func checkProjectImages(cfg config.Config, rt *container.Runtime, rep health.Reporter) {
	ctx := context.Background()
	projects, err := storedProjects(ctx, cfg)
	if err != nil {
		rep.Check(probeFailed("projects", msgProjectsTitle, msgProjectsUnread, err))
		return
	}
	defaults := 0
	for _, p := range projects {
		var runtime container.Runtime
		if rt != nil {
			runtime = *rt
		}
		plan, err := projectPlan(ctx, cfg, p, runtime)
		if err != nil {
			rep.Check(containerCheck("project."+p.ID, health.Warn, msgProjectTitle, msgProjectBroken,
				i18n.Args{"project": p.Name, "error": err.Error()}))
			continue
		}
		if !plan.Layered() && len(plan.Notes) == 0 {
			defaults++
			continue
		}
		state, inspectErr := "none", error(nil)
		if rt != nil {
			status, err := container.ImageStatus(ctx, *rt, plan)
			switch {
			case err != nil:
				state, inspectErr = "unread", err
			case status == container.StatusReady:
				state = "ready"
			case status == container.StatusOutdated:
				state = "outdated"
			case plan.Layered():
				state = "build"
			}
		}
		rep.Check(projectImageCheck(p, plan, state, inspectErr))
		notes, noteMsgs := plan.Notes, plan.NotesMsg
		if rt != nil && plan.FeaturesImage != "" {
			// What the built image installed.
			if rec, err := container.ImageFeatures(ctx, *rt, plan.FeaturesImage); err == nil && rec != nil {
				for _, f := range rec.Features {
					rep.Check(projectFeatureCheck(p, f))
				}
				if len(rec.NotesMsg) > 0 {
					for len(noteMsgs) < len(notes) {
						noteMsgs = append(noteMsgs, nil)
					}
					noteMsgs = append(noteMsgs, rec.NotesMsg...)
				}
				notes = append(notes, rec.Notes...)
			}
		}
		for i, n := range notes {
			note := any(n)
			if i < len(noteMsgs) && noteMsgs[i] != nil {
				note = noteMsgs[i]
			}
			rep.Check(containerCheck("project."+p.ID+".note", health.Info, msgProjectTitle, msgProjectNote,
				i18n.Args{"project": p.Name, "note": note}))
		}
	}
	if defaults > 0 {
		image, _ := containerImage(cfg)
		rep.Check(containerCheck("projects.default", health.Info, msgProjectsTitle, msgProjectsDefault,
			i18n.Args{"count": defaults, "image": image}))
	}
}

// projectFeatureCheck names a feature p's built image installed.
func projectFeatureCheck(p model.Project, f container.InstalledFeature) health.Check {
	return containerCheck("project."+p.ID+".feature", health.Info, msgProjectTitle, msgProjectFeature,
		i18n.Args{"project": p.Name, "feature": describeFeature(f)})
}

// projectImageCheck says which image p's task containers run in, and its
// state: ready, outdated, build (not built yet), unread (inspectErr), or
// none when it was not inspected.
func projectImageCheck(p model.Project, plan container.ImagePlan, state string, inspectErr error) health.Check {
	args := i18n.Args{"project": p.Name, "image": plan.Image, "plan": describePlan(plan), "state": state, "id": p.ID}
	if inspectErr != nil {
		args["error"] = inspectErr.Error()
	}
	status := health.Info
	if state == "ready" {
		status = health.OK
	}
	c := containerCheck("project."+p.ID, status, msgProjectTitle, msgProjectRunsIn, args)
	if state == "build" {
		c.Fix = health.RunCommand("delta-agent container build --project " + p.ID)
	}
	return c
}
