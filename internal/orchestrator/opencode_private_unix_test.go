//go:build unix

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeOpenCode27 is an opencode that answers as OpenCode 2.7 does: a server
// lists nothing until plugin.list was asked of it three times, so one that
// lives for one call (--standalone) never lists anything. Mistral's models
// and default need its variable. With $dir/old it is a release that cannot
// serve over --stdio and answers one call only once it is loaded.
const fakeOpenCode27 = `#!/bin/sh
dir=${0%/*}
echo "$*" >>"$dir/calls"
loaded() { [ -e "$dir/old" ] || [ "$(grep -c '^api plugin.list --server' "$dir/calls")" -ge 3 ]; }
case "$1 $2" in
"serve --stdio")
	[ ! -e "$dir/old" ] || exit 1
	[ -n "$OPENCODE_SERVER_PASSWORD" ] || exit 1
	echo '{"url":"http://127.0.0.1:1"}'
	cat >/dev/null
	exit ;;
"models --standalone")
	echo mistral/mistral-5-nano
	exit ;;
"api session.create")
	echo '{"data":{"id":"ses_fake","location":{"directory":"'"$PWD"'"}}}'
	exit ;;
esac
case "$*" in
*" --server http://127.0.0.1:1 "*) [ -n "$OPENCODE_SERVER_PASSWORD" ] || exit 1 ;;
*" --standalone "*) [ -e "$dir/old" ] || { echo '{"location":{"directory":"/x"},"data":[]}'; exit; } ;;
*) exit 1 ;;
esac
for last; do :; done
printf '{"location":{"directory":"%s"},"data":' "${last#location\[directory\]=}"
case "$2" in
plugin.list) if loaded; then echo '[{"id":"p"}]}'; else echo '[]}'; fi ;;
model.list)
	if loaded && [ -n "$MISTRAL_API_KEY" ]; then
		echo '[{"id":"mistral-5-nano","providerID":"mistral","name":"Mistral 5 Nano","variants":[{"id":"low"},{"id":"high"}]}]}'
	else
		echo '[]}'
	fi ;;
model.default)
	if loaded && [ -n "$MISTRAL_API_KEY" ]; then echo '{"id":"mistral-5-nano","providerID":"mistral"}}'; else echo 'null}'; fi ;;
esac
`

// installOpenCode27 puts fakeOpenCode27 on PATH and returns its folder.
func installOpenCode27(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(fakeOpenCode27), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MISTRAL_API_KEY", "")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "")
	return dir
}

func openCodeCalls(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The models of a held key come with their names and effort levels from a
// private server that stays up until they are loaded, and from one call to a
// release that cannot be kept up.
func TestOpenCodeProviderModelsFromPrivateServer(t *testing.T) {
	for _, old := range []bool{false, true} {
		dir := installOpenCode27(t)
		if old {
			if err := os.WriteFile(filepath.Join(dir, "old"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		o, _ := newTestOrchestrator(t)
		// The folder's name reaches OpenCode as it is.
		repo := filepath.Join(t.TempDir(), `a b $c`)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		got, err := o.opencodeProviderModelList(ctx, o.localHost(), "", repo, []string{"MISTRAL_API_KEY=x"})
		calls := openCodeCalls(t, dir)
		if err != nil || len(got) != 1 || got[0].Name != "Mistral 5 Nano" || len(got[0].Variants) != 2 {
			t.Fatalf("old %v: list = %+v, %v; calls:\n%s", old, got, err, calls)
		}
		if !strings.Contains(calls, "location[directory]="+repo+"\n") {
			t.Errorf("old %v: calls do not name %q:\n%s", old, repo, calls)
		}
		if n := strings.Count(calls, "serve --stdio"); n != 1 {
			t.Errorf("old %v: %d servers started, want 1:\n%s", old, n, calls)
		}
	}
}

// A container's OpenCode has no service that outlives a command, so a task
// without a model gets its default from one private server in one container,
// which also knows the providers Delta Agent holds a key for.
func TestOpenCodeDefaultModelInContainer(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Podman, Binary: eng.bin, Rootless: true}, nil)
	dataDir, repo := t.TempDir(), newGitRepo(t)
	o, _, _ := newPhase3Test(t, containerConfig(t, dataDir))
	dir := installOpenCode27(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "opencode", Account: "mistral", Method: model.LoginAPIKey, Value: heldMistralKey}); err != nil {
		t.Fatal(err)
	}
	var commands [][]string
	old := containerOutput
	t.Cleanup(func() { containerOutput = old })
	containerOutput = func(ctx context.Context, _ string, args ...string) ([]byte, error) {
		argv := args[slices.Index(args, container.BuiltinImage())+1:]
		commands = append(commands, argv)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = repo
		return cmd.Output()
	}

	id, err := o.createOpenCodeSession(ctx, o.localHost(), repo, "", "")
	calls := openCodeCalls(t, dir)
	if err != nil || id != "ses_fake" {
		t.Fatalf("createOpenCodeSession = %q, %v; calls:\n%s", id, err, calls)
	}
	if want := `"model":{"id":"mistral-5-nano","providerID":"mistral"}`; !strings.Contains(calls, want) {
		t.Errorf("session.create without %s:\n%s", want, calls)
	}
	if len(commands) != 2 {
		t.Errorf("%d containers, want one for the default and one for the session: %q", len(commands), commands)
	}
	if line := strings.Join(slices.Concat(commands...), " "); strings.Contains(line, heldMistralKey) {
		t.Errorf("the held key is on a container's command line: %s", line)
	}

	// The menu lists the held provider's models from the same kind of server.
	menu := o.opencodeModels(ctx, o.localHost(), "")
	if menu.Error != "" || len(menu.Models) != 1 || menu.Models[0].Label != "Mistral 5 Nano" ||
		!slices.Equal(menu.Models[0].Efforts, []string{"low", "high"}) || menu.DefaultModel != "mistral/mistral-5-nano" {
		t.Errorf("menu = %+v", menu)
	}
}
