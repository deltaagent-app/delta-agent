package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestFindProject(t *testing.T) {
	dir := t.TempDir()
	projects := []model.Project{
		{ID: "prj_a", Name: "API", Path: dir},
		{ID: "prj_b", Name: "web", Path: "/srv/web"},
		{ID: "prj_c", Name: "Web", Path: "/srv/web2"},
	}
	for arg, want := range map[string]string{"prj_b": "prj_b", "api": "prj_a", dir: "prj_a", dir + "/": "prj_a"} {
		p, err := findProject(projects, arg)
		if err != nil || p.ID != want {
			t.Errorf("findProject(%q) = %v, %v; want %s", arg, p, err, want)
		}
	}
	for _, arg := range []string{"web", "nope"} {
		if p, err := findProject(projects, arg); err == nil {
			t.Errorf("findProject(%q) = %v; want an error", arg, p)
		}
	}
}

// projectImagesFixture is a database of four projects: api on a
// devcontainer image with a lifecycle command, svc on a Compose service with
// a feature, plain on the default image and broken with a devcontainer that
// does not parse.
func projectImagesFixture(t *testing.T) config.Config {
	t.Helper()
	dataDir := t.TempDir()
	cfg := config.Config{}
	cfg.Storage.DataDir = dataDir
	cfg.Server.DB = filepath.Join(dataDir, "delta-agent.db")
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	devc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(devc, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devc, ".devcontainer", "devcontainer.json"),
		[]byte(`{"image": "golang:1.23", "postCreateCommand": "go mod download"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	compose := t.TempDir()
	if err := os.MkdirAll(filepath.Join(compose, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "dev",
			"features": {"ghcr.io/devcontainers/features/go:1": {}}}`,
		"compose.yml": "services:\n  dev:\n    image: debian:bookworm\n  cache:\n    image: redis\n",
	} {
		if err := os.WriteFile(filepath.Join(compose, ".devcontainer", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, ".devcontainer.json"), []byte(`{"image": `), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []model.Project{
		{Name: "api", Path: devc},
		{Name: "svc", Path: compose},
		{Name: "plain", Path: t.TempDir()},
		{Name: "broken", Path: broken},
	} {
		if _, err := st.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	return cfg
}

// Doctor lists the projects that run in their own image, with the notes on
// their devcontainer, and counts the rest.
func TestCheckProjectImages(t *testing.T) {
	cfg := projectImagesFixture(t)
	var c health.Collector
	checkProjectImages(cfg, nil, &c)
	text := printed(c.Report(time.Now(), health.Options{}).Checks)
	for _, want := range []string{
		"INFO  project api runs in delta-agent-project:",
		" (devcontainer .devcontainer/devcontainer.json on golang:1.23, with the agents added)\n",
		"INFO  project api: lifecycle commands do not run in task containers: postCreateCommand\n",
		" (devcontainer .devcontainer/devcontainer.json, service dev of .devcontainer/compose.yml on debian:bookworm, " +
			"with features ghcr.io/devcontainers/features/go:1, with the agents added)\n",
		"INFO  project svc: the other compose services are not started: cache\n",
		"WARN  project broken: devcontainer: .devcontainer.json is not valid JSON",
		"; its tasks fail to start until it is fixed or another image is chosen in its settings\n",
		"INFO  1 project runs in the default image delta-agent:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, text)
		}
	}
}

// A project's line says whether its image is ready, outdated or still to be
// built; the last quotes the build command, which becomes its fix.
func TestProjectImageCheck(t *testing.T) {
	p := model.Project{ID: "prj_a", Name: "api"}
	plan := container.ImagePlan{Kind: container.KindImage, Base: "node:22", Image: "delta-agent-project:abc"}
	lead := "project api runs in delta-agent-project:abc (the project's image node:22 with the agents added)"
	for _, tc := range []struct {
		state string
		err   error
		want  string
	}{
		{"ready", nil, "OK    " + lead + "\n"},
		{"none", nil, "INFO  " + lead + "\n"},
		{"unread", errors.New("exit status 125"), "INFO  " + lead + " (could not inspect it: exit status 125)\n"},
		{"outdated", nil, "INFO  " + lead + "; its agents are older than Delta Agent's image, so it is rebuilt when the next task starts\n"},
		{"build", nil, "INFO  " + lead + "; it is built when the next task starts (minutes), or run `delta-agent container build --project prj_a`\n" +
			"      fix: Run this command: delta-agent container build --project prj_a\n"},
	} {
		if got := health.Format(projectImageCheck(p, plan, tc.state, tc.err)); got != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.state, got, tc.want)
		}
	}
}
