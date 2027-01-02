//go:build unix

package container

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestLiveDevcontainerImages builds real project images with the engine on
// this machine: devcontainers whose Go toolchain comes from the published
// Go feature, installed for root and for a user of its own, a folder a
// local feature gives only to the remote user's uid, and a Docker Compose
// definition whose service builds from a Dockerfile next to a database
// service. Each image must run `go` or the service's own file and the agent
// CLIs as a task's agent runs: as the operator's uid, with the run options
// a task container gets. The Go feature's GOPATH belongs to its golang
// group, and the remote user's own folder to the uid it was renumbered to:
// the agent must be able to write both. The image's own group names show,
// and the agent's passwd entry names the container home, its $HOME. It
// downloads from ghcr.io, the toolchains' own sites and the Go module proxy
// and takes minutes, so it is skipped unless CONTAINER_LIVE names the engine:
//
//	CONTAINER_LIVE=docker go test -run TestLiveDevcontainerImages -timeout 60m ./internal/container
//
// The images stay behind, tagged delta-agent-project*, as a task's
// would.
func TestLiveDevcontainerImages(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to build real images")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()
	rt, err := Find(ctx, engine)
	if err != nil {
		t.Fatal(err)
	}
	opts := BuildOptions{Out: testWriter{t}, ScratchDir: filepath.Join(t.TempDir(), "build")}
	// home is the container home, as [container] home names it.
	home := filepath.Join(t.TempDir(), "container-home")
	if err := EnsureHome(home); err != nil {
		t.Fatal(err)
	}
	// request is what the orchestrator asks for a project in dir.
	request := func(dir string) ImageRequest {
		return ImageRequest{ProjectDir: dir, UID: os.Getuid(), GID: os.Getgid(), Home: home, AgentRoot: rt.AgentIsRoot()}
	}
	// run runs argv in a container of plan's image with a task container's
	// options: the operator's uid (and, for an image that names them, its
	// groups), no capabilities, the container home mounted, and work, when
	// set, mounted as the working directory.
	run := func(t *testing.T, plan ImagePlan, work string, argv ...string) string {
		t.Helper()
		spec := Spec{
			Home: home, Workdir: home, Mounts: []Mount{{Source: home}},
			UID: os.Getuid(), GID: os.Getgid(), AgentGroups: plan.AgentGroups(),
		}
		if work != "" {
			spec.Workdir = work
			spec.Mounts = append(spec.Mounts, Mount{Source: work})
		}
		if rt.NeedsPasswd() {
			userFile, groupFile, err := WriteUserFiles(t.TempDir(), home)
			if err != nil {
				t.Fatal(err)
			}
			spec.UserFile, spec.GroupFile = userFile, groupFile
		}
		args, err := RunOptions(rt, spec)
		if err != nil {
			t.Fatal(err)
		}
		args = append(append(args, plan.Image), argv...)
		out, err := exec.CommandContext(ctx, rt.Binary, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", rt.Name, strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	// goModDownload fills the module cache in the image's GOPATH as the
	// agent, and checks the agent's groups: its own gid first, the
	// feature's golang group, never root's.
	goModDownload := func(t *testing.T, plan ImagePlan) {
		t.Helper()
		if !plan.AgentGroups() && os.Getuid() > 0 {
			t.Fatalf("a devcontainer plan for uid %d does not name the agent's groups", os.Getuid())
		}
		work := t.TempDir()
		write(t, work, map[string]string{
			"go.mod": "module example.com/m\n\ngo 1.23\n\nrequire golang.org/x/text v0.21.0\n",
		})
		out := run(t, plan, work, "sh", "-c", `set -e
			echo "uid=$(id -u) gid=$(id -g) groups=$(id -G)"
			echo "gopath=$(go env GOPATH) owner=$(stat -c %U:%G:%a "$(go env GOPATH)")"
			go mod download
			ls "$(go env GOMODCACHE)/golang.org/x"`)
		t.Logf("as the agent:\n%s", out)
		if !strings.Contains(out, "text@v0.21.0") {
			t.Errorf("go mod download did not fill the module cache:\n%s", out)
		}
		if rt.AgentIsRoot() {
			return
		}
		want := fmt.Sprintf("uid=%d gid=%d groups=%d ", os.Getuid(), os.Getgid(), os.Getgid())
		if !strings.Contains(out, want) {
			t.Errorf("agent ids = %q, want %q…", out, want)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "uid=") && strings.Contains(" "+strings.SplitN(line, "groups=", 2)[1]+" ", " 0 ") {
				t.Errorf("the agent is in root's group: %s", line)
			}
		}
	}

	t.Run("go feature", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, map[string]string{
			".devcontainer/devcontainer.json": `{
				// The toolchain comes from the feature, not the image.
				"image": "debian:bookworm-slim",
				"features": {"ghcr.io/devcontainers/features/go:1": {"version": "1.23.4"}}
			}`,
		})
		plan, err := ResolveImage(ctx, request(dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatal(err)
		}
		if out := run(t, plan, "", "go", "version"); !strings.Contains(out, "go1.23.4") {
			t.Errorf("go version = %q", out)
		}
		// Installed for root: GOPATH is root:golang 2775.
		goModDownload(t, plan)
		// The image's files name the agent's groups and its home: no
		// generated passwd or group hides them on a rootful Docker.
		names := run(t, plan, "", "sh", "-c", `id; stat -c '%U %G' /go; getent passwd "$(id -u)"; echo "HOME=$HOME"`)
		t.Logf("names:\n%s", names)
		if !rt.AgentIsRoot() {
			if !strings.Contains(names, "(golang)") || !strings.Contains(names, "\nroot golang\n") {
				t.Errorf("the image's group names are lost:\n%s", names)
			}
			if !strings.Contains(names, fmt.Sprintf(":%d:%d:", os.Getuid(), os.Getgid())) ||
				!strings.Contains(names, ":"+home+":") {
				t.Errorf("the agent's entry does not name the container home %s:\n%s", home, names)
			}
		}
		if !strings.Contains(names, "HOME="+home+"\n") {
			t.Errorf("$HOME is not the container home %s:\n%s", home, names)
		}
		if out := run(t, plan, "", "sh", "-c", "command -v claude && command -v git"); !strings.Contains(out, "claude") {
			t.Errorf("agents = %q", out)
		}
		rec, err := ImageFeatures(ctx, rt, plan.FeaturesImage)
		if err != nil || rec == nil || len(rec.Features) == 0 {
			t.Fatalf("record = %+v, %v", rec, err)
		}
		last := rec.Features[len(rec.Features)-1]
		if last.ID != "go" || !strings.HasPrefix(last.Resolved, "ghcr.io/devcontainers/features/go@sha256:") {
			t.Errorf("installed = %+v", rec.Features)
		}
		if status, err := ImageStatus(ctx, rt, plan); err != nil || status != StatusReady {
			t.Errorf("status = %q, %v", status, err)
		}
	})

	t.Run("go feature for a user of its own", func(t *testing.T) {
		// The definition's remoteUser has a uid that is not the
		// operator's: the agent layer renumbers it to the operator's uid
		// and chowns its files. GOPATH is dev:golang 2775, and the agent
		// writes it through the golang group too.
		uid := os.Getuid() + 500
		dir := t.TempDir()
		write(t, dir, map[string]string{
			".devcontainer/devcontainer.json": `{
				"build": {"dockerfile": "Dockerfile"},
				"remoteUser": "dev",
				"features": {"ghcr.io/devcontainers/features/go:1": {"version": "1.23.4"}}
			}`,
			".devcontainer/Dockerfile": fmt.Sprintf("FROM debian:bookworm-slim\nRUN useradd -m -u %d dev\n", uid),
		})
		plan, err := ResolveImage(ctx, request(dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatal(err)
		}
		owner := os.Getuid()
		if rt.AgentIsRoot() {
			owner = 0
		}
		if out := run(t, plan, "", "stat", "-c", "%u", "/go"); strings.TrimSpace(out) != strconv.Itoa(owner) {
			t.Errorf("GOPATH owner = %q, want the agent's uid %d the remote user was renumbered to", out, owner)
		}
		goModDownload(t, plan)
	})

	t.Run("remote user's own folder", func(t *testing.T) {
		// A feature folder owned only by the remote user's uid, mode 755:
		// the layer renumbers the user to the operator's uid and chowns
		// what it owned, so the agent can write it.
		uid := os.Getuid() + 500
		dir := t.TempDir()
		write(t, dir, map[string]string{
			".devcontainer/devcontainer.json": `{
				"build": {"dockerfile": "Dockerfile"},
				"remoteUser": "dev",
				"features": {"./only": {}}
			}`,
			".devcontainer/Dockerfile":                     fmt.Sprintf("FROM debian:bookworm-slim\nRUN useradd -m -u %d dev\n", uid),
			".devcontainer/only/devcontainer-feature.json": `{"id": "only", "version": "1.0.0"}`,
			".devcontainer/only/install.sh": "#!/bin/sh\nset -e\nmkdir -p /opt/feature-only\n" +
				"printf 'kept\\n' > /opt/feature-only/data\n" +
				"chown \"$_REMOTE_USER\" /opt/feature-only /opt/feature-only/data\n" +
				"chmod 755 /opt/feature-only\nchmod 644 /opt/feature-only/data\n",
		})
		plan, err := ResolveImage(ctx, request(dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatal(err)
		}
		out := run(t, plan, "", "sh", "-c", `set -e
			echo "uid=$(id -u) gid=$(id -g) groups=$(id -G)"
			echo "only=$(stat -c %u:%g:%a /opt/feature-only) data=$(stat -c %u:%g:%a /opt/feature-only/data)"
			touch /opt/feature-only/made
			printf 'written\n' >> /opt/feature-only/data
			cat /opt/feature-only/data`)
		t.Logf("as the agent:\n%s", out)
		owner := os.Getuid()
		if rt.AgentIsRoot() {
			owner = 0
		}
		if !strings.Contains(out, "only="+strconv.Itoa(owner)+":") {
			t.Errorf("the remote user's folder was not renumbered to the agent's uid %d:\n%s", owner, out)
		}
		if !strings.Contains(out, "kept\nwritten\n") {
			t.Errorf("the agent did not write the feature's own folder and file:\n%s", out)
		}
	})

	t.Run("compose service", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, map[string]string{
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "app", "workspaceFolder": "/w"}`,
			".devcontainer/compose.yml": `services:
  app:
    build:
      context: ..
      dockerfile: .devcontainer/Dockerfile
      args: {MARK: from-compose}
    volumes: ["..:/w:cached"]
    command: sleep infinity
  db:
    image: postgres:16
    ports: ["5432:5432"]
`,
			".devcontainer/Dockerfile": "FROM debian:bookworm-slim\nARG MARK\nCOPY marker.txt /marker.txt\nRUN echo \"$MARK\" >> /marker.txt\n",
			"marker.txt":               "from-context\n",
		})
		plan, err := ResolveImage(ctx, request(dir))
		if err != nil {
			t.Fatal(err)
		}
		if plan.Service != "app" || plan.build == nil {
			t.Fatalf("plan = %+v", plan)
		}
		if err := EnsureImage(ctx, rt, plan, opts); err != nil {
			t.Fatal(err)
		}
		if out := run(t, plan, "", "cat", "/marker.txt"); out != "from-context\nfrom-compose\n" {
			t.Errorf("marker = %q", out)
		}
		// A changed context file is a new base: no manual rebuild needed.
		write(t, dir, map[string]string{"marker.txt": "changed\n"})
		changed, err := ResolveImage(ctx, request(dir))
		if err != nil {
			t.Fatal(err)
		}
		if changed.Image == plan.Image {
			t.Fatal("a changed context file kept the image")
		}
		if status, _ := ImageStatus(ctx, rt, changed); status != StatusMissing {
			t.Errorf("status after a context change = %q", status)
		}
		if err := EnsureImage(ctx, rt, changed, opts); err != nil {
			t.Fatal(err)
		}
		if out := run(t, changed, "", "cat", "/marker.txt"); out != "changed\nfrom-compose\n" {
			t.Errorf("marker after the change = %q", out)
		}
	})
}

// testWriter logs the engine's output.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// TestLivePrivateFeature installs a feature from a registry that wants a
// login, with the engine on this machine: the registry is served here over
// TLS on this machine's first non-loopback address (the downloader refuses
// loopback), challenges for Bearer tokens whose service takes the login, and
// redirects blobs as ghcr.io does. The feature installs with the login; without
// it the build fails saying to add one. Afterwards the image's history,
// configuration and every file are searched for the password. Skipped unless
// CONTAINER_LIVE names the engine:
//
//	CONTAINER_LIVE=docker go test -run TestLivePrivateFeature ./internal/container
func TestLivePrivateFeature(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to build a real image")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	rt, err := Find(ctx, engine)
	if err != nil {
		t.Fatal(err)
	}
	ip := liveAddress(t)
	cert, pool := liveCertificate(t, ip)

	reg := &privateRegistry{fakeRegistry: &fakeRegistry{manifests: map[string][]byte{}, blobs: map[string][]byte{}}}
	reg.add("acme/features/tools", featureTar(t, true, map[string]string{
		"devcontainer-feature.json": `{"id": "acme-tools", "version": "1.2.0", "options": {"channel": {"type": "string", "default": "stable"}}}`,
		"install.sh":                "#!/bin/sh\nset -e\nmkdir -p /usr/local/share/acme-tools\necho \"$CHANNEL\" > /usr/local/share/acme-tools/channel\n",
	}))
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(reg.serve)}}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	reg.host = ln.Addr().String()
	// The real downloader, trusting the test's certificate.
	client := newFeatureClient()
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
	old := featureClient
	featureClient = client
	defer func() { featureClient = old }()

	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": fmt.Sprintf(`{"image": "debian:bookworm-slim",
			"features": {"%s/acme/features/tools:1": {"channel": "beta"}}}`, reg.host),
	})
	plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Command(rt.Binary, "rmi", "-f", plan.FeaturesImage).Run()
	var log bytes.Buffer
	out := io.MultiWriter(testWriter{t}, &log)
	opts := BuildOptions{Out: out, ScratchDir: filepath.Join(t.TempDir(), "build")}

	// Without the login the registry refuses, and the build says why.
	if err := buildFeatures(ctx, rt, plan, opts, out); err == nil || !strings.Contains(err.Error(), "registry login for "+reg.host) {
		t.Fatalf("without a login: %v", err)
	}
	var asked []string
	opts.Logins = loginsOf(reg.host, &asked)
	if err := buildFeatures(ctx, rt, plan, opts, out); err != nil {
		t.Fatal(err)
	}
	engineOut := func(args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(ctx, rt.Binary, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", rt.Name, strings.Join(args, " "), err, b)
		}
		return string(b)
	}
	if got := engineOut("run", "--rm", plan.FeaturesImage, "cat", "/usr/local/share/acme-tools/channel"); got != "beta\n" {
		t.Errorf("the feature's install wrote %q", got)
	}
	used := false
	for _, r := range reg.requests() {
		used = used || r.auth == basicValue(privateUser, privatePassword)
	}
	if !used || !strings.Contains(log.String(), "with the registry login of "+privateUser) {
		t.Errorf("the login was not used: %+v", reg.requests())
	}

	// The password is nowhere in the image or the build's output. The
	// patterns reach grep on stdin, so they are not in its arguments.
	if leaks(log.String()) {
		t.Error("the build output holds the password")
	}
	if s := engineOut("image", "history", "--no-trunc", plan.FeaturesImage) + engineOut("image", "inspect", plan.FeaturesImage); leaks(s) {
		t.Error("the image's history or configuration holds the password")
	}
	grep := exec.CommandContext(ctx, rt.Binary, "run", "--rm", "-i", plan.FeaturesImage, "sh", "-c",
		"cat > /tmp/platform-patterns && grep -rlF -f /tmp/platform-patterns --exclude=platform-patterns "+
			"--exclude-dir=proc --exclude-dir=sys --exclude-dir=dev / ; echo grep-done")
	grep.Stdin = strings.NewReader(privatePassword + "\n" +
		base64.StdEncoding.EncodeToString([]byte(privateUser+":"+privatePassword)) + "\n")
	found, err := grep.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(found)), "grep-done") {
		t.Fatalf("search the image: %v\n%s", err, found)
	}
	if files := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(found)), "grep-done")); files != "" {
		t.Errorf("files in the image hold the password:\n%s", files)
	}
}

// liveAddress is this machine's first up, non-loopback IPv4 address.
func liveAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			return n.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address to serve the registry on")
	return ""
}

// liveCertificate is a self-signed certificate for ip, and a pool that
// trusts it.
func liveCertificate(t *testing.T, ip string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "platform test registry"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP(ip)},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
