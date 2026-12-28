//go:build unix

package container

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestInterpolate(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"plain", "plain", true},
		{"cost $$5", "cost $5", true},
		{"${GO_VERSION:-1.23}", "1.23", true},
		{"${GO_VERSION-1.20}-bookworm", "1.20-bookworm", true},
		{"${REGISTRY:-${MIRROR:-docker.io}}/library/go", "docker.io/library/go", true},
		{"${EXTRA:+--verbose}", "", true},
		{"a $ b", "a $ b", true},
		{"${HOME}", "", false},
		{"$HOME/x", "", false},
		{"${TOKEN:?set a token}", "", false},
		{"${UNCLOSED", "", false},
		{"${1BAD:-x}", "", false},
	}
	for _, c := range cases {
		got, ok := interpolate(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("interpolate(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// parseIn writes files into a project and parses its definition.
func parseIn(t *testing.T, files map[string]string) (*Devcontainer, error) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	raw, err := os.ReadFile(dir + "/.devcontainer/devcontainer.json")
	if err != nil {
		t.Fatal(err)
	}
	return ParseDevcontainer(".devcontainer/devcontainer.json", raw, root)
}

// The service's build is used, from paths relative to the first compose
// file; its run options and the other services are not.
func TestComposeServiceBuild(t *testing.T) {
	d, err := parseIn(t, map[string]string{
		".devcontainer/devcontainer.json": `{
			"dockerComposeFile": ["../docker-compose.yml", "docker-compose.extend.yml"],
			"service": "app",
			"runServices": ["app", "db"],
			"workspaceFolder": "/workspaces/x",
			"containerEnv": {"FROM_DEFINITION": "1", "APP_ENV": "definition"}
		}`,
		"docker-compose.yml": `
x-common: &common
  environment:
    APP_ENV: dev
    SHARED: "yes"
services:
  app:
    <<: *common
    build:
      context: .
      dockerfile: .devcontainer/Dockerfile
      target: ${TARGET:-dev}
      args:
        GO_VERSION: 1.20
        USER_UID: ${UID}
      ssh: [default]
    ports: ["8080:8080"]
    volumes: ["..:/workspaces:cached"]
    privileged: true
    command: sleep infinity
  db:
    image: postgres:16
    ports: ["5432:5432"]
`,
		".devcontainer/docker-compose.extend.yml": `
services:
  app:
    build:
      args:
        - EXTRA=from-override
        - FROM_ENV
    environment:
      - DB_HOST=db
      - SECRET
`,
		".devcontainer/Dockerfile": "FROM golang:1.20\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Unsupported != "" || d.Image != "" {
		t.Fatalf("definition = %+v", d)
	}
	if !slices.Equal(d.ComposeFiles, []string{"docker-compose.yml", ".devcontainer/docker-compose.extend.yml"}) || d.Service != "app" {
		t.Errorf("compose = %v %q", d.ComposeFiles, d.Service)
	}
	if d.Dockerfile != ".devcontainer/Dockerfile" || d.Context != "." || d.Target != "dev" {
		t.Errorf("build = %q %q %q", d.Dockerfile, d.Context, d.Target)
	}
	// "1.20" stays as written; the arguments that need the environment
	// are left out.
	if !slices.Equal(d.Args, []string{"EXTRA=from-override", "GO_VERSION=1.20"}) {
		t.Errorf("args = %v", d.Args)
	}
	wantEnv := []EnvVar{{"APP_ENV", `"definition"`}, {"DB_HOST", `"db"`}, {"FROM_DEFINITION", `"1"`}, {"SHARED", `"yes"`}}
	if !slices.Equal(d.Env, wantEnv) {
		t.Errorf("env = %v, want %v", d.Env, wantEnv)
	}
	notes := strings.Join(d.Notes, "\n")
	for _, want := range []string{"FROM_ENV", "USER_UID", "SECRET", "ssh", "command, ports, privileged, volumes", "not started: db", "workspaceFolder"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "postgres") || strings.Contains(notes, "5432") {
		t.Errorf("notes describe the other service:\n%s", notes)
	}
}

func TestComposeServiceImage(t *testing.T) {
	d, err := parseIn(t, map[string]string{
		".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yaml", "service": "dev",
			"features": {"ghcr.io/devcontainers/features/go:1": {}}}`,
		".devcontainer/compose.yaml": "services:\n  dev:\n    image: ${REGISTRY:-mcr.microsoft.com}/devcontainers/base:bookworm\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Image != "mcr.microsoft.com/devcontainers/base:bookworm" || d.Dockerfile != "" || len(d.Features) != 1 {
		t.Errorf("definition = %+v", d)
	}
}

func TestComposeRefuses(t *testing.T) {
	def := func(extra string) string {
		return `{"dockerComposeFile": "compose.yml", "service": "app"` + extra + `}`
	}
	broken := map[string]map[string]string{
		"missing file":   {".devcontainer/devcontainer.json": def("")},
		"missing svc":    {".devcontainer/devcontainer.json": def(""), ".devcontainer/compose.yml": "services:\n  db:\n    image: postgres\n"},
		"no service":     {".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml"}`, ".devcontainer/compose.yml": "services: {}\n"},
		"neither":        {".devcontainer/devcontainer.json": def(""), ".devcontainer/compose.yml": "services:\n  app:\n    ports: [80]\n"},
		"bad yaml":       {".devcontainer/devcontainer.json": def(""), ".devcontainer/compose.yml": "services: [\n"},
		"outside":        {".devcontainer/devcontainer.json": `{"dockerComposeFile": "../../compose.yml", "service": "app"}`},
		"variable image": {".devcontainer/devcontainer.json": def(""), ".devcontainer/compose.yml": "services:\n  app:\n    image: ${IMAGE}\n"},
		"context outside": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    build: ../..\n"},
		"no Dockerfile": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    build: .\n"},
		"option image": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    image: --privileged\n"},
	}
	for name, files := range broken {
		if d, err := parseIn(t, files); err == nil {
			t.Errorf("%s: parsed as %+v, want an error", name, d)
		}
	}

	unsupported := map[string]map[string]string{
		"extends": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    extends: {file: base.yml, service: x}\n"},
		"inline": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    build:\n      dockerfile_inline: FROM x\n"},
		"remote context": {".devcontainer/devcontainer.json": def(""),
			".devcontainer/compose.yml": "services:\n  app:\n    build: https://github.com/acme/dev.git\n"},
	}
	for name, files := range unsupported {
		d, err := parseIn(t, files)
		if err != nil || d.Unsupported == "" {
			t.Errorf("%s: = %+v, %v; want unsupported", name, d, err)
		}
	}
}

// A compose definition resolves to the service's build as the base, and a
// changed compose file makes a new image.
func TestResolveImageCompose(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"dockerComposeFile": "docker-compose.yml", "service": "app"}`,
		".devcontainer/docker-compose.yml": "services:\n  app:\n    build:\n      context: ..\n      dockerfile: .devcontainer/Dockerfile\n" +
			"  db:\n    image: postgres:16\n    volumes: [\"/:/host\"]\n",
		".devcontainer/Dockerfile": "FROM golang:1.23\n",
	})
	ctx := context.Background()
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != KindDevcontainer || plan.Service != "app" || plan.Dockerfile != ".devcontainer/Dockerfile" ||
		plan.build == nil || plan.build.context != "." || !strings.HasPrefix(plan.Base, ProjectImageRepo+"-base:") {
		t.Fatalf("plan = %+v", plan)
	}
	write(t, dir, map[string]string{
		".devcontainer/docker-compose.yml": "services:\n  app:\n    image: golang:1.24\n",
	})
	changed, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if changed.Base != "golang:1.24" || changed.build != nil || changed.Image == plan.Image {
		t.Errorf("changed plan = %+v", changed)
	}
}
