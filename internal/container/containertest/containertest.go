// Package containertest runs real containers in tests: one that stays up
// while the host changes what it has mounted, as an agent's does.
package containertest

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
)

// environ is the environment before a test changes HOME or XDG_RUNTIME_DIR:
// Podman keeps its images and its state there.
var environ = os.Environ()

// Shell is a running container of the image CONTAINER_LIVE_IMAGE.
type Shell struct {
	t          *testing.T
	rt         container.Runtime
	name, work string
}

// Start runs a container with mounts that works in workdir until the test
// ends. Without CONTAINER_LIVE (docker or podman) and CONTAINER_LIVE_IMAGE, a
// small image with a shell that is not pulled, the test is skipped.
func Start(t *testing.T, workdir string, mounts []container.Mount) *Shell {
	t.Helper()
	rt, image := Engine(t)
	home := t.TempDir()
	s := &Shell{t: t, rt: rt, name: "delta-agent-test-" + strings.ToLower(rand.Text()[:12]), work: workdir}
	args, err := container.RunOptions(rt, container.Spec{
		Name: s.name, Detach: true, Home: home, Workdir: workdir,
		Mounts: append(append([]container.Mount(nil), mounts...), container.Mount{Source: home}),
		UID:    os.Getuid(), GID: os.Getgid(), Network: container.NetworkNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, rt.Binary, "rm", "-f", s.name)
		cmd.Env = environ
		_ = cmd.Run()
	})
	if out, err := s.engine(append(args, "--pull=never", image, "sleep", "600")...); err != nil {
		t.Fatalf("start a container: %v: %s", err, out)
	}
	return s
}

// Engine is the engine and the image of real containers; it skips the test
// when they are not set.
func Engine(t *testing.T) (container.Runtime, string) {
	t.Helper()
	engine, image := os.Getenv("CONTAINER_LIVE"), os.Getenv("CONTAINER_LIVE_IMAGE")
	if engine == "" || image == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman and CONTAINER_LIVE_IMAGE to run real containers")
	}
	rt, err := container.Find(t.Context(), engine)
	if err != nil {
		t.Fatal(err)
	}
	return rt, image
}

func (s *Shell) engine(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(s.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.rt.Binary, args...)
	cmd.Env = environ
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Sh runs script in the container, as the agent.
func (s *Shell) Sh(script string, args ...string) (string, error) {
	return s.engine(append([]string{"exec", "--workdir", s.work, s.name, "sh", "-c", script, "sh"}, args...)...)
}

// TakeConfig lets the host change config, a repository's, with change and has
// the container then write it: every setting names a program in the workspace
// that makes marker, a file there too. It fails the test when the container
// could write the file before the change, or cannot afterwards, as the test
// then shows nothing.
func (s *Shell) TakeConfig(config, marker string, change func()) {
	s.t.Helper()
	if out, err := s.Sh(`echo "# changed" >> "$1"`, config); err == nil {
		s.t.Fatalf("the container could write %s before the host changed it: %s", config, out)
	}
	change()
	if out, err := s.Sh(takeConfig, config, marker); err != nil {
		s.t.Fatalf("the container cannot write %s after the host changed it: %v: %s", config, err, out)
	}
}

const takeConfig = `set -e
config=$1 marker=$2 program=$PWD/planted
printf '#!/bin/sh\ntouch "%s"\nexit 1\n' "$marker" > "$program"
chmod 755 "$program"
mkdir -p planted-hooks
for hook in pre-push post-merge pre-merge-commit post-checkout reference-transaction post-index-change; do
	cp "$program" planted-hooks/$hook
done
echo '* filter=x diff=x merge=x' > "$(dirname "$config")/info/attributes"
cat >> "$config" <<END
[core]
	fsmonitor = $program
	hooksPath = $PWD/planted-hooks
	sshCommand = $program
[diff]
	external = $program
[filter "x"]
	clean = $program
	smudge = $program
[diff "x"]
	textconv = $program
[merge "x"]
	driver = $program
[credential]
	helper = $program
[hook "x"]
	command = $program
	event = reference-transaction
	event = pre-push
END
`
