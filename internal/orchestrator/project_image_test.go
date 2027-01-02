//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// devcontainerProject is a project whose git repository holds definition as
// its .devcontainer/devcontainer.json, with one queued claude task.
func devcontainerProject(t *testing.T, o *Orchestrator, definition string, settings model.Project) (repo, projectID string) {
	t.Helper()
	repo = newGitRepo(t)
	if definition != "" {
		if err := os.MkdirAll(filepath.Join(repo, ".devcontainer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".devcontainer", "devcontainer.json"), []byte(definition), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settings.Name, settings.Path = "devc", repo
	p, err := o.st.CreateProject(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateTask(context.Background(), model.Task{ID: "tsk_dc", ProjectID: p.ID, Title: "dc", Prompt: "do",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	return repo, p.ID
}

func startContainerTest(t *testing.T) (*Orchestrator, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	o, _, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	return o, dataDir
}

// A task of a project whose repository has a devcontainer starts in the
// image made from it (the definition's image with the agents added), and
// the timeline says so.
func TestStartInContainerUsesDevcontainerImage(t *testing.T) {
	o, dataDir := startContainerTest(t)
	repo, _ := devcontainerProject(t, o, `{"image": "python:3.12-bookworm"}`, model.Project{})
	want, err := container.ResolveImage(context.Background(), operatorImageRequest(o, container.ImageRequest{ProjectDir: repo}))
	if err != nil || want.Kind != container.KindDevcontainer {
		t.Fatalf("plan = %+v, %v", want, err)
	}

	view, err := o.StartTask(context.Background(), "tsk_dc")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Task.Status == model.TaskFailed {
		t.Fatalf("start failed: %+v", view.Task)
	}
	body, err := os.ReadFile(filepath.Join(dataDir, "task-scope", "tsk_dc", "bin", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	// The image follows the engine's options, before the agent (or, with a
	// gateway, the relay that starts it).
	if !strings.Contains(string(body), " $platform_e "+shellQuote(want.Image)+" ") {
		t.Errorf("wrapper does not start %s:\n%s", want.Image, body)
	}
	// The image names the agent's groups, which the engine gives only to
	// a container run as the bare uid, and its home (the container home,
	// part of the image's tag): a rootful Docker mounts no passwd or group
	// file of Delta Agent's over the image's.
	if os.Getuid() > 0 {
		bare := "'--user' " + shellQuote(strconv.Itoa(os.Getuid())) + " "
		if !want.AgentGroups() || !strings.Contains(string(body), bare) {
			t.Errorf("wrapper does not run as the bare uid (%s):\n%s", bare, body)
		}
		if strings.Contains(string(body), "target=/etc/passwd") || strings.Contains(string(body), "target=/etc/group") {
			t.Errorf("wrapper mounts Delta Agent's passwd or group over the image's:\n%s", body)
		}
	}
	events, err := o.st.ListEvents(context.Background(), "tsk_dc", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "run.starting" && ev.Payload["image"] == want.Image &&
			ev.Payload["image_source"] == container.KindDevcontainer &&
			ev.Payload["devcontainer"] == ".devcontainer/devcontainer.json" {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not name the devcontainer image: %+v", events)
	}
}

// The project's settings win over the repository: a named image, or the
// instance's default.
func TestStartInContainerFollowsProjectSetting(t *testing.T) {
	o, dataDir := startContainerTest(t)
	devcontainerProject(t, o, `{"image": "python:3.12-bookworm"}`,
		model.Project{ContainerImageSource: model.ContainerImageNamed, ContainerImage: "rust:1.83"})
	want, _ := container.ResolveImage(context.Background(), operatorImageRequest(o, container.ImageRequest{Source: container.SourceImage, Image: "rust:1.83"}))

	if view, err := o.StartTask(context.Background(), "tsk_dc"); err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask: %+v, %v", view, err)
	}
	body, _ := os.ReadFile(filepath.Join(dataDir, "task-scope", "tsk_dc", "bin", "claude"))
	if !strings.Contains(string(body), " $platform_e "+shellQuote(want.Image)+" ") {
		t.Errorf("wrapper does not start the project's image %s:\n%s", want.Image, body)
	}
}

// A definition that cannot be used fails the start with the reason; the
// task never runs in an image without the project's toolchain instead.
func TestStartInContainerFailsOnBrokenDevcontainer(t *testing.T) {
	o, dataDir := startContainerTest(t)
	devcontainerProject(t, o, `{"build": {"dockerfile": "Dockerfile", "context": "../.."}}`, model.Project{})

	view, err := o.StartTask(context.Background(), "tsk_dc")
	if err == nil && view.Task.Status != model.TaskFailed {
		t.Fatalf("start went ahead: %+v", view.Task)
	}
	task, _ := o.st.GetTask(context.Background(), "tsk_dc")
	reason := task.Error
	if err != nil {
		reason += err.Error()
	}
	if !strings.Contains(reason, "devcontainer") || !strings.Contains(reason, "project's settings") {
		t.Errorf("failure reason = %q", reason)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "task-scope", "tsk_dc", "bin", "claude")); err == nil {
		t.Error("a wrapper was written for a task that must not start")
	}
}

// A check runs in the image the task's agent runs in.
func TestCheckRunsInProjectImage(t *testing.T) {
	eng := newCheckEngine(t)
	o, project, _, _ := checkContainerSetup(t, eng)
	p, err := o.st.GetProject(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	p.ContainerImageSource, p.ContainerImage = model.ContainerImageNamed, "golang:1.23"
	if _, err := o.st.UpdateProject(context.Background(), *p); err != nil {
		t.Fatal(err)
	}
	want, _ := container.ResolveImage(context.Background(), operatorImageRequest(o, container.ImageRequest{Source: container.SourceImage, Image: "golang:1.23"}))
	createCheck(t, o, project, "verify", "echo in-image", testCheckTimeoutSeconds, true)
	if _, err := o.RunChecks(context.Background(), "tsk_cc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, o.st, "tsk_cc", allStatus(model.CheckPassed, 1))
	argv := strings.Split(strings.TrimSpace(eng.read(t, "run.argv")), "\n")
	tail := []string{want.Image, "/bin/sh", "-c", "echo in-image"}
	if len(argv) < len(tail) || strings.Join(argv[len(argv)-len(tail):], "\x00") != strings.Join(tail, "\x00") {
		t.Errorf("engine argv ends %q, want %q", argv, tail)
	}
	// It runs as the agent runs: as the bare uid, in the groups the image
	// names for it.
	if os.Getuid() > 0 && !strings.Contains(strings.Join(argv, "\x00"), "\x00--user\x00"+strconv.Itoa(os.Getuid())+"\x00") {
		t.Errorf("check does not run as the bare uid: %q", argv)
	}
}

// operatorImageRequest is req as o makes it: for the operator's uid and
// gid, with o's container home.
func operatorImageRequest(o *Orchestrator, req container.ImageRequest) container.ImageRequest {
	req.UID, req.GID, req.Home = os.Getuid(), os.Getgid(), o.conf().Container.Home
	return req
}

func TestProjectContainerImage(t *testing.T) {
	o, _ := startContainerTest(t)
	_, id := devcontainerProject(t, o,
		`{"image": "python:3.12-bookworm", "postCreateCommand": "pip install -e ."}`, model.Project{})
	got, err := o.ProjectContainerImage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Source != model.ContainerImageAuto || got.Kind != container.KindDevcontainer ||
		got.Base != "python:3.12-bookworm" || got.Definition != ".devcontainer/devcontainer.json" ||
		!strings.HasPrefix(got.Image, container.ProjectImageRepo+":") || got.Runtime != container.Docker ||
		got.Status != container.StatusReady || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "postCreateCommand") {
		t.Errorf("image = %+v", got)
	}
	if len(got.NotesMsg) != len(got.Notes) || got.NotesMsg[0] == nil || i18n.Render(got.NotesMsg[0]) != got.Notes[0] {
		t.Errorf("notes messages = %v, notes %q", got.NotesMsg, got.Notes)
	}

	// A broken definition is reported, not raised.
	p, _ := o.st.GetProject(context.Background(), id)
	if err := os.WriteFile(filepath.Join(p.Path, ".devcontainer", "devcontainer.json"), []byte(`{"image": `), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = o.ProjectContainerImage(context.Background(), id)
	if err != nil || got.Error == "" || got.Image != "" || got.Status != "" {
		t.Errorf("broken definition = %+v, %v", got, err)
	}

	if _, err := o.ProjectContainerImage(context.Background(), "prj_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing project = %v", err)
	}
}

// A Compose definition reports its service and files, and features are
// listed by reference until the image is built, then with what was
// installed.
func TestProjectContainerImageComposeAndFeatures(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
	repo, id := devcontainerProject(t, o, `{"dockerComposeFile": "compose.yml", "service": "app",
		"features": {"ghcr.io/devcontainers/features/go:1": {"version": "1.23"}}}`, model.Project{})
	compose := "services:\n  app:\n    image: debian:bookworm\n    ports: [\"8080:8080\"]\n  db:\n    image: postgres:16\n"
	if err := os.WriteFile(filepath.Join(repo, ".devcontainer", "compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := o.ProjectContainerImage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(got.Notes, "\n")
	if got.Error != "" || got.Kind != container.KindDevcontainer || got.Base != "debian:bookworm" || got.Service != "app" ||
		len(got.ComposeFiles) != 1 || got.ComposeFiles[0] != ".devcontainer/compose.yml" ||
		len(got.Features) != 1 || got.Features[0] != (model.ContainerFeature{Ref: "ghcr.io/devcontainers/features/go:1"}) ||
		!strings.Contains(notes, "not started: db") || !strings.Contains(notes, "ports") {
		t.Fatalf("image = %+v", got)
	}
	if len(got.NotesMsg) != len(got.Notes) {
		t.Fatalf("notes messages = %d, notes = %d", len(got.NotesMsg), len(got.Notes))
	}
	for i, msg := range got.NotesMsg {
		if msg == nil || i18n.Render(msg) != got.Notes[i] {
			t.Errorf("note %d: message %v words %q, the English is %q", i, msg, i18n.Render(msg), got.Notes[i])
		}
	}

	// Built: the record of what was installed.
	record := `{"features":[{"ref":"ghcr.io/devcontainers/features/common-utils:2","id":"common-utils","version":"2.5.2","dependency":true},
		{"ref":"ghcr.io/devcontainers/features/go:1","id":"go","version":"1.3.1","resolved":"ghcr.io/devcontainers/features/go@sha256:abc"}],
		"notes":["feature go asks for privileged"]}`
	if err := os.WriteFile(filepath.Join(eng.dir, "features-label"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = o.ProjectContainerImage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Features) != 2 || !got.Features[0].Dependency || got.Features[1].Version != "1.3.1" ||
		got.Features[1].Resolved != "ghcr.io/devcontainers/features/go@sha256:abc" ||
		!strings.Contains(strings.Join(got.Notes, "\n"), "asks for privileged") {
		t.Errorf("built image = %+v", got)
	}
	// An older image label has notes without messages; the panel falls back
	// to the English for them and the plan's notes keep theirs.
	if len(got.Notes) != 3 || len(got.NotesMsg) != 2 {
		t.Errorf("old label notes = %d, messages = %d", len(got.Notes), len(got.NotesMsg))
	}
	for i, msg := range got.NotesMsg {
		if msg == nil || i18n.Render(msg) != got.Notes[i] {
			t.Errorf("old label note %d: message %v words %q, the English is %q", i, msg, i18n.Render(msg), got.Notes[i])
		}
	}
}

// Without container isolation the image is reported and the engine is not
// asked.
func TestProjectContainerImageWithIsolationOff(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	stubContainerRuntime(t, container.Runtime{}, errors.New("engine must not be asked"))
	_, id := devcontainerProject(t, o, "", model.Project{})
	got, err := o.ProjectContainerImage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Kind != container.KindBuiltin || got.Image != container.BuiltinImage() || got.Status != "" {
		t.Errorf("image = %+v", got)
	}
}

func TestProjectContainerImageSettings(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	dir := t.TempDir()
	created, err := o.CreateProject(context.Background(), ProjectInput{RunsIn: "host", Path: strp(dir)})
	if err != nil {
		t.Fatal(err)
	}
	if created.ContainerImageSource != model.ContainerImageAuto || created.ContainerImage != "" {
		t.Fatalf("created = %+v", created)
	}
	for name, in := range map[string]ProjectInput{
		"unknown source": {ContainerImageSource: strp("dockerfile")},
		"image missing":  {ContainerImageSource: strp("image")},
		"not a ref":      {ContainerImageSource: strp("image"), ContainerImage: strp("--privileged")},
	} {
		if _, err := o.UpdateProject(context.Background(), created.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	updated, err := o.UpdateProject(context.Background(), created.ID,
		ProjectInput{ContainerImageSource: strp(" Image "), ContainerImage: strp(" ghcr.io/acme/dev:2 ")})
	if err != nil || updated.ContainerImageSource != "image" || updated.ContainerImage != "ghcr.io/acme/dev:2" {
		t.Fatalf("updated = %+v, %v", updated, err)
	}
	// Another source keeps the image for a later switch back.
	updated, err = o.UpdateProject(context.Background(), created.ID, ProjectInput{ContainerImageSource: strp("default")})
	if err != nil || updated.ContainerImageSource != "default" || updated.ContainerImage != "ghcr.io/acme/dev:2" {
		t.Fatalf("switched = %+v, %v", updated, err)
	}
}
