package container

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Image pulls. The images Delta Agent has the engine pull (a
// configured [container] image, a project's named image, a devcontainer's
// image or Compose service image, and the FROM images of its Dockerfile)
// are pulled with the registry login the server stores for the image's
// registry (RegistryLogins, the same logins private features download
// with), when one reaches the project:
//
//   - Docker: the server asks the engine itself, through the engine API on
//     the daemon's unix socket (the endpoint `docker context inspect`
//     reports with the server's environment), with the login in that one
//     request's X-Registry-Auth header, as the docker CLI sends it. It is
//     written to no file and no argument, and the engine keeps it for that
//     pull only. An engine that is not on a unix socket (ssh://, tcp://)
//     is left to pull with its own login, and the reason is given if the
//     registry refuses.
//   - Podman: `podman pull --authfile` with an auth file holding only that
//     registry's login, written owner-only into a private folder for the
//     one pull and removed when it ends.
//
// A Dockerfile build pulls its FROM images itself with the engine's own
// login, so the ones whose registry has a stored login are pulled first
// (dockerfileImages) and the build finds them present. A build that is to
// fetch newer bases (Pull) then has the others pulled first too and runs
// without --pull, which would ask every registry again without the login.
//
// Without a stored login the engine pulls with its own (`docker login` or
// `podman login` as the server's user), as before. Either way, a pull or
// build that a registry refuses says which registry wants a login and the
// two ways to give one.

// dockerHub is the registry of an image named without one.
const dockerHub = "docker.io"

// imageRegistry is the registry an image reference pulls from, in lower
// case, as a registry login names it: the reference's first part when it
// has a dot or a port or is localhost, else Docker Hub.
func imageRegistry(ref string) string {
	first, _, ok := strings.Cut(ref, "/")
	if !ok || (!strings.ContainsAny(first, ".:") && first != "localhost") {
		return dockerHub
	}
	first = strings.ToLower(first)
	if first == "index.docker.io" || first == "registry-1.docker.io" {
		return dockerHub
	}
	return first
}

// loginHosts are the names a login for registry may be stored under:
// Docker Hub goes by three.
func loginHosts(registry string) []string {
	if registry == dockerHub {
		return []string{dockerHub, "index.docker.io", "registry-1.docker.io"}
	}
	return []string{registry}
}

// pullLogin is the stored login for registry: nil when there is none. A
// lookup that fails is returned as err, and leaves the pull to the
// engine's own login.
func pullLogin(ctx context.Context, logins RegistryLogins, registry string) (*RegistryLogin, error) {
	if logins == nil {
		return nil, nil
	}
	for _, host := range loginHosts(registry) {
		l, err := logins(ctx, host)
		if err != nil {
			return nil, err
		}
		if l != nil && l.Password != "" {
			return l, nil
		}
	}
	return nil, nil
}

// Pull fetches image, writing the engine's output to opts.Out: with the
// stored login for its registry when opts.Logins has one that reaches the
// project, else with the engine's own login. A registry's refusal says
// what to do.
func Pull(ctx context.Context, r Runtime, image string, opts BuildOptions) error {
	registry := imageRegistry(image)
	login, why := pullLogin(ctx, opts.Logins, registry)
	return pullAs(ctx, r, image, registry, login, why, opts)
}

// pullAs pulls image with login, or with the engine's own login when it is
// nil; why is the reason a stored login could not be used.
func pullAs(ctx context.Context, r Runtime, image, registry string, login *RegistryLogin, why error, opts BuildOptions) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	var sock string
	if login != nil && r.Name != Podman {
		var err error
		if sock, err = dockerSocket(ctx, r); err != nil {
			login, why = nil, fmt.Errorf("the stored registry login for %s cannot be given to this engine: %w", registry, err)
		}
	}
	var tail tailBuffer
	w := io.MultiWriter(out, &tail)
	var err error
	switch {
	case login != nil:
		fmt.Fprintf(out, "== pulling %s with the registry login of %s for %s\n", image, login.Username, registry)
		// The engine's output is held and goes to the log without the
		// password, should a registry's answer in it echo the password.
		var held bytes.Buffer
		if r.Name == Podman {
			err = podmanPull(ctx, r, image, registry, *login, opts.ScratchDir, &held)
		} else {
			err = dockerAPIPull(ctx, sock, image, registry, *login, &held)
		}
		io.WriteString(w, login.redact(held.String()))
	default:
		fmt.Fprintf(out, "== pulling %s\n", image)
		cmd := exec.CommandContext(ctx, r.Binary, "pull", image)
		cmd.Stdout, cmd.Stderr = w, w
		err = cmd.Run()
	}
	if err == nil {
		return nil
	}
	if login != nil {
		// An engine's or registry's answer quoted in an error never
		// carries the password, whatever it echoed.
		if msg := login.redact(err.Error()); msg != err.Error() {
			err = errors.New(msg)
		}
	}
	err = fmt.Errorf("pull %s: %w", image, err)
	if registryRefused(tail.String() + "\n" + err.Error()) {
		return fmt.Errorf("%w; %s", err, refusalHint(r, registry, login, why))
	}
	return err
}

// podmanPull runs `podman pull --authfile` with an auth file holding only
// login, owner-only in a private folder under scratch, removed afterwards.
func podmanPull(ctx context.Context, r Runtime, image, registry string, login RegistryLogin, scratch string, out io.Writer) error {
	if scratch == "" {
		scratch = os.TempDir()
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(scratch, "auth-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	auth, err := json.Marshal(map[string]any{"auths": map[string]any{
		registry: map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(login.Username + ":" + login.Password))},
	}})
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "auth.json")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(auth)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.Binary, "pull", "--authfile", file, image)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

// dockerSocket is the unix socket of the Docker daemon the engine's client
// talks to with this process's environment (DOCKER_HOST, DOCKER_CONTEXT,
// the current context).
func dockerSocket(ctx context.Context, r Runtime) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	raw, err := output(ctx, r.Binary, "context", "inspect", "--format", "{{json .Endpoints.docker}}")
	if err != nil {
		return "", fmt.Errorf("docker context inspect: %w", err)
	}
	var ep struct{ Host string }
	if err := json.Unmarshal(bytes.TrimSpace(raw), &ep); err != nil {
		return "", fmt.Errorf("docker context inspect: %w", err)
	}
	sock, ok := strings.CutPrefix(ep.Host, "unix://")
	if !ok || sock == "" {
		return "", fmt.Errorf("its endpoint %s is not a unix socket", ep.Host)
	}
	return sock, nil
}

// dockerMessage is one line of the engine's answer to a pull.
type dockerMessage struct {
	ID             string                         `json:"id"`
	Status         string                         `json:"status"`
	Progress       string                         `json:"progress"`
	Error          string                         `json:"error"`
	ErrorDetail    struct{ Message string }       `json:"errorDetail"`
	ProgressDetail struct{ Current, Total int64 } `json:"progressDetail"`
}

// dockerAPIPull asks the Docker daemon on sock to pull image with login,
// sent in the request's X-Registry-Auth header. Status lines go to out,
// progress bars do not.
func dockerAPIPull(ctx context.Context, sock, image, registry string, login RegistryLogin, out io.Writer) error {
	name, tag := splitImageRef(image)
	server := registry
	if registry == dockerHub {
		server = "https://index.docker.io/v1/"
	}
	auth, err := json.Marshal(map[string]string{"username": login.Username, "password": login.Password, "serveraddress": server})
	if err != nil {
		return err
	}
	q := url.Values{"fromImage": {name}}
	if tag != "" {
		q.Set("tag", tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Registry-Auth", base64.URLEncoding.EncodeToString(auth))
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		DisableKeepAlives: true,
	}}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the Docker engine on %s: %w", sock, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var m struct{ Message string }
		if json.Unmarshal(body, &m) == nil && m.Message != "" {
			return errors.New(m.Message)
		}
		return fmt.Errorf("the Docker engine answered %s", resp.Status)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var m dockerMessage
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("read the Docker engine's answer: %w", err)
		}
		switch {
		case m.ErrorDetail.Message != "":
			return errors.New(m.ErrorDetail.Message)
		case m.Error != "":
			return errors.New(m.Error)
		case m.Progress != "" || m.ProgressDetail.Total > 0:
		case m.ID != "":
			fmt.Fprintf(out, "%s: %s\n", m.ID, m.Status)
		case m.Status != "":
			fmt.Fprintln(out, m.Status)
		}
	}
}

// splitImageRef splits a reference for the engine API: the name, and its
// digest, else its tag, else latest.
func splitImageRef(ref string) (name, tag string) {
	if n, digest, ok := strings.Cut(ref, "@"); ok {
		name, _ = splitImageRef(n)
		return name, digest
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		return ref[:colon], ref[colon+1:]
	}
	return ref, "latest"
}

// refusedRE matches how Docker, BuildKit and Podman report a registry that
// refused a pull for want of a login, or a login it rejected. "permission
// denied" (a socket) is not one.
var refusedRE = regexp.MustCompile(`(?im)unauthorized|authentication required|access denied|` +
	`access to the resource is denied|no basic auth credentials|may require 'docker login'|` +
	`(^|[^n] |: )denied:|403 forbidden|insufficient_scope|invalid username/password|authorization failed`)

// registryRefused reports engine output that says a registry refused.
func registryRefused(s string) bool { return refusedRE.MatchString(s) }

// serverUser is the name of the user this process runs as, whose engine
// login a pull without a stored one uses; a variable for tests.
var serverUser = func() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "uid " + strconv.Itoa(os.Getuid())
}

// refusalHint says what to do about a registry that refused a pull: the
// stored login it refused, why the stored one was not used, or the two
// ways to give one.
func refusalHint(r Runtime, registry string, login *RegistryLogin, why error) string {
	engine := r.Name + " login " + registry
	switch {
	case login != nil:
		return fmt.Sprintf("the registry %s refused the registry login of %s: check its username and password, "+
			"and that it may read this image, under Settings, Registry logins", registry, login.Username)
	case why != nil:
		return fmt.Sprintf("%v; or sign the engine in as %s, the user the server runs as: %s", why, serverUser(), engine)
	}
	return fmt.Sprintf("the image needs a login for %s (or is not there): add a registry login for %s "+
		"under Settings, Registry logins, or sign the engine in as %s, the user the server runs as: %s",
		registry, registry, serverUser(), engine)
}

// buildBases is what the pulls before a Dockerfile build found: the
// images pulled (or present) with a stored login, and why a stored login
// could not be used for a registry.
type buildBases struct {
	withLogin map[string]bool
	why       map[string]error
	refs      []string
}

// pullBuildBases pulls the images refs (dockerfileImages) whose registry
// has a stored login: when missing, or every time with opts.Pull, which
// then pulls the others too with the engine's own login. It reports
// whether the build must run without --pull.
func pullBuildBases(ctx context.Context, r Runtime, refs []string, opts BuildOptions) (buildBases, bool, error) {
	bb := buildBases{withLogin: map[string]bool{}, why: map[string]error{}, refs: refs}
	if opts.Logins == nil {
		return bb, false, nil
	}
	logins := map[string]*RegistryLogin{}
	for _, ref := range refs {
		registry := imageRegistry(ref)
		if _, ok := logins[registry]; !ok {
			l, err := pullLogin(ctx, opts.Logins, registry)
			logins[registry] = l
			if err != nil {
				bb.why[registry] = err
			}
		}
		if logins[registry] != nil {
			bb.withLogin[ref] = true
		}
	}
	if len(bb.withLogin) == 0 {
		return bb, false, nil
	}
	for _, ref := range refs {
		registry := imageRegistry(ref)
		if l := logins[registry]; l != nil {
			if !opts.Pull {
				ok, err := ImageExists(ctx, r, ref)
				if err != nil {
					return bb, false, fmt.Errorf("inspect image %s: %w", ref, err)
				}
				if ok {
					continue
				}
			}
			if err := pullAs(ctx, r, ref, registry, l, nil, opts); err != nil {
				return bb, false, err
			}
		} else if opts.Pull {
			if err := pullAs(ctx, r, ref, registry, nil, bb.why[registry], opts); err != nil {
				return bb, false, err
			}
		}
	}
	return bb, opts.Pull, nil
}

// refusal explains a build a registry refused: the image of the build
// whose name the engine's output quotes, else the only one pulled without
// a stored login, else any.
func (bb buildBases) refusal(r Runtime, output string) string {
	var candidates []string
	for _, ref := range bb.refs {
		if !bb.withLogin[ref] {
			candidates = append(candidates, ref)
		}
	}
	pick := ""
	for _, ref := range candidates {
		if name, _ := splitImageRef(ref); strings.Contains(output, name) {
			pick = ref
			break
		}
	}
	if pick == "" && len(candidates) == 1 {
		pick = candidates[0]
	}
	if pick != "" {
		registry := imageRegistry(pick)
		return "a registry refused to let the build pull " + pick + ": " + refusalHint(r, registry, nil, bb.why[registry])
	}
	return fmt.Sprintf("a registry refused to let the build pull an image: add a registry login for it under "+
		"Settings, Registry logins, or sign the engine in as %s, the user the server runs as: %s login <registry>",
		serverUser(), r.Name)
}

// tailBuffer keeps the last tailSize bytes written to it: where an
// engine's output says why it failed.
type tailBuffer struct{ b []byte }

const tailSize = 16 << 10

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2*tailSize {
		t.b = append([]byte(nil), t.b[len(t.b)-tailSize:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	if len(t.b) > tailSize {
		return string(t.b[len(t.b)-tailSize:])
	}
	return string(t.b)
}
