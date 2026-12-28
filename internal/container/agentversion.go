package container

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"time"
)

// RunImageID reads the immutable image the engine actually launched, even
// when the project's image tag has since been rebuilt.
func RunImageID(ctx context.Context, rt Runtime, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := output(ctx, rt.Binary, "container", "inspect", "--format", "{{.Image}}", name)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", errors.New("container has no image ID")
	}
	return id, nil
}

// AgentVersionTimeout bounds one isolated CLI probe on either machine.
const AgentVersionTimeout = time.Minute

// AgentVersionOutput runs a built-in CLI in the inspected image with no
// mounts or network. A killed engine client can leave its container running
// despite --rm. Remove only this probe, with a separate bounded context.
func AgentVersionOutput(ctx context.Context, rt Runtime, imageID, kind, instance string) ([]byte, error) {
	name := "platform-version-" + rand.Text()
	opts, err := RunOptions(rt, Spec{
		Name: name, Network: NetworkNone, Workdir: "/tmp", Home: "/tmp",
		UID: os.Getuid(), GID: os.Getgid(),
		Labels: map[string]string{"dev.platform.instance.api": instance},
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, AgentVersionTimeout)
	defer cancel()
	out, err := output(ctx, rt.Binary, append(opts, "--pull=never", imageID, kind, "--version")...)
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), Remove(context.WithoutCancel(ctx), rt, name))
	}
	return out, err
}
