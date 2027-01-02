package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// An OpenCode without `opencode api` fails the start by name, version and
// what to do, with and without a chosen model. Any other failure stays what
// it was.
func TestOpenCodeTooOldToStart(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		cfg           func(*config.Config)
		image         string
		want          []string
	}{
		{"this machine", "1.19.6", nil, "", []string{"OpenCode 1.19.6 is too old", "2.0.0 or later", "@opencode/cli"}},
		{"built image", "1.19.6", func(c *config.Config) { c.Container.Enabled = true }, "",
			[]string{"OpenCode 1.19.6 in the container image", "delta-agent container build --pull"}},
		{"configured image", "1.19.6", func(c *config.Config) { c.Container.Enabled, c.Container.Image = true, "team/agents:1" }, "",
			[]string{"in the container image team/agents:1", "Update it in that image"}},
		{"project's image", "1.19.6", func(c *config.Config) { c.Container.Enabled = true }, "team/app:2",
			[]string{"in the project's container image", "delta-agent container build --project prj_"}},
		{"new enough", "opencode v2.7.0", nil, "", nil},
		{"says nothing", "", nil, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := newPhase3Test(t, tc.cfg)
			ctx := context.Background()
			p, err := o.st.CreateProject(ctx, model.Project{Name: "p", Path: t.TempDir(), ContainerImage: tc.image,
				ContainerImageSource: map[bool]string{true: model.ContainerImageNamed, false: model.ContainerImageDefault}[tc.image != ""]})
			if err != nil {
				t.Fatal(err)
			}
			o.opencodeAPI = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
			o.openCodeVersion = func(context.Context, *host, string) ([]byte, error) { return []byte(tc.version), nil }
			for _, mdl := range []string{"", "opencode/free"} {
				task := model.Task{ID: "tsk_o", ProjectID: p.ID, AgentKind: "opencode", AgentModel: mdl, RepoPath: p.Path}
				_, err := o.launchArgs(ctx, task, &model.Run{AgentKind: "opencode"})
				var refused *StartRefusedError
				if errors.As(err, &refused) != (len(tc.want) > 0) {
					t.Fatalf("model %q: %v", mdl, err)
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("model %q: %v, want %q", mdl, err, want)
					}
				}
			}
		})
	}
}

// Without an engine for the sandbox a start is a refusal a person can act on,
// not an error of the server. On a Mac it names the engines there.
func TestNoEngineOnAMacNamesTheEngines(t *testing.T) {
	old := sandboxOS
	t.Cleanup(func() { sandboxOS = old })
	sandboxOS = "darwin"
	o, _, _ := newPhase3Test(t, nil)
	_, err := o.sandboxBubblewrap(context.Background(), "")
	var refused *StartRefusedError
	if !errors.As(err, &refused) || !errors.Is(err, errSandboxNoEngine) || !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v (%T)", err, err)
	}
	for _, want := range []string{"Docker Desktop or Podman", "switch [container] on"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
}
