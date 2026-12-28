package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Feature downloads. The server fetches each feature itself, over https
// only: an OCI feature's manifest (by digest when one is pinned) and the
// layer it names, a tarball from its URL. Each download is checked against
// its digest (the manifest's, the layer's, the lockfile's integrity) before
// it is unpacked, through an os.Root, into a private folder that becomes
// the features build's context. Registries are asked anonymously, as the
// public feature registries allow, unless the server holds a login for one
// (RegistryLogins): then its username and password answer that registry's
// own challenge, and go nowhere else. A feature's own content is never run
// here: its install.sh runs in the engine's build container.
//
// A definition is agent-editable, so where it may send the server is
// limited: no plain http, and never this machine's loopback, link-local or
// unspecified addresses (Delta Agent's own API, a cloud metadata service).
// A configured proxy (HTTPS_PROXY) is used as such.

// Download limits.
const (
	maxManifestBytes      = 4 << 20
	maxFeatureDownload    = 64 << 20
	maxFeatureUnpacked    = 256 << 20
	maxFeatureEntries     = 4000
	featureRequestTimeout = 3 * time.Minute
)

// OCI media types a feature's manifest and layer carry.
const (
	ociManifestType    = "application/vnd.oci.image.manifest.v1+json"
	dockerManifestType = "application/vnd.docker.distribution.manifest.v2+json"
	featureLayerType   = "application/vnd.devcontainers.layer.v1+tar"
)

// featureClient fetches features; a variable so a test can point it at a
// local registry.
var featureClient = newFeatureClient()

// newFeatureClient is an http client that refuses plain http redirects and
// local destinations.
func newFeatureClient() *http.Client {
	g := &dialGuard{proxies: map[string]bool{}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = g.proxy
	t.DialContext = g.dial
	return &http.Client{
		Transport: t,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirected to %s, which is not https", req.URL.Redacted())
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// dialGuard dials a feature download's server, refusing this machine's
// local addresses unless the address is the configured proxy.
type dialGuard struct {
	mu      sync.Mutex
	proxies map[string]bool
}

func (g *dialGuard) proxy(req *http.Request) (*url.URL, error) {
	u, err := http.ProxyFromEnvironment(req)
	if u != nil {
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[u.Scheme]
		}
		g.mu.Lock()
		g.proxies[net.JoinHostPort(u.Hostname(), port)] = true
		g.mu.Unlock()
	}
	return u, err
}

func (g *dialGuard) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	g.mu.Lock()
	viaProxy := g.proxies[addr]
	g.mu.Unlock()
	if !viaProxy {
		d.Control = refuseLocalAddress
	}
	return d.DialContext(ctx, network, addr)
}

// refuseLocalAddress is a dialer's Control: it refuses loopback,
// link-local, unspecified and multicast addresses, after the name was
// resolved, so a name pointing at them is refused too.
func refuseLocalAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return fmt.Errorf("%s is a local address, which Delta Agent does not fetch features from", ip)
	}
	return nil
}

// fetched is one feature's download.
type fetched struct {
	// resolved is the digest reference (OCI) or URL it came from;
	// integrity the sha256 of its content.
	resolved, integrity string
	// user is the username of the registry login it was downloaded with;
	// empty when the registry was asked anonymously.
	user string
}

// RegistryLogin is a username and password (or token) for one registry,
// which the server stores sealed and opens for a features download only.
// It never prints its password: %v, %+v, %#v, slog and JSON show the
// username alone.
type RegistryLogin struct {
	Username string
	Password string
}

func (l RegistryLogin) String() string   { return "registry login of " + l.Username }
func (l RegistryLogin) GoString() string { return l.String() }

// LogValue keeps the password out of slog.
func (l RegistryLogin) LogValue() slog.Value { return slog.StringValue(l.String()) }

// MarshalJSON keeps the password out of JSON.
func (l RegistryLogin) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"username": l.Username})
}

// basic is the login as a Basic Authorization value.
func (l RegistryLogin) basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(l.Username+":"+l.Password))
}

// redact removes the password, and the forms it is sent in, from s.
func (l RegistryLogin) redact(s string) string {
	if l.Password == "" {
		return s
	}
	enc := base64.StdEncoding.EncodeToString([]byte(l.Username + ":" + l.Password))
	for _, v := range []string{enc, l.Password, strings.TrimSpace(l.Password), url.QueryEscape(l.Password)} {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[registry password]")
		}
	}
	return s
}

// RegistryLogins finds the stored login for a registry, by its host (and
// port) as a feature reference writes it, in lower case. It returns nil
// when there is none, and is asked only when the registry challenges a
// request. A lookup that fails does not fail the download: the registry is
// asked anonymously, and the failure is reported if it refuses.
type RegistryLogins func(ctx context.Context, registry string) (*RegistryLogin, error)

// registryHostRE is a registry as a feature reference names it: a host
// name with a dot or a port, in lower case.
var registryHostRE = regexp.MustCompile(`^[a-z0-9-]+(?:\.[a-z0-9-]+)*(?::[0-9]{1,5})?$`)

// RegistryHost reads a registry as a login names it: its host and port,
// in lower case, with an https:// prefix and a trailing slash taken off.
// It reports false for anything else, a plain http URL or a path included.
func RegistryHost(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimPrefix(s, "https://"), "/")
	if len(s) > 255 || !registryHostRE.MatchString(s) || !strings.ContainsAny(s, ".:") {
		return "", false
	}
	return s, true
}

// registry fetches OCI features: anonymously, with a bearer token, unless
// logins has one for the registry.
type registry struct {
	client *http.Client
	logins RegistryLogins
	// auth is the Authorization value per registry/repository, once its
	// challenge was answered.
	auth map[string]string
	// login is each registry's login, nil for none, once looked up;
	// lookupErr why a lookup failed.
	login     map[string]*RegistryLogin
	lookupErr map[string]error
}

func newRegistry(logins RegistryLogins) *registry {
	return &registry{
		client: featureClient, logins: logins, auth: map[string]string{},
		login: map[string]*RegistryLogin{}, lookupErr: map[string]error{},
	}
}

// loginFor is the login for host, looked up once per download; nil when
// there is none or the lookup failed (lookupErr).
func (r *registry) loginFor(ctx context.Context, host string) *RegistryLogin {
	host = strings.ToLower(host)
	if l, ok := r.login[host]; ok {
		return l
	}
	var l *RegistryLogin
	if r.logins != nil {
		got, err := r.logins(ctx, host)
		switch {
		case err != nil:
			r.lookupErr[host] = err
		case got != nil && got.Password != "":
			l = got
		}
	}
	r.login[host] = l
	return l
}

// withLookup adds why host's login could not be looked up to err, which
// may be a refusal the login would have answered.
func (r *registry) withLookup(err error, host string) error {
	if lerr := r.lookupErr[strings.ToLower(host)]; lerr != nil {
		return fmt.Errorf("%w; %w", err, lerr)
	}
	return err
}

// fetchOCI downloads f's layer into dst: by digest when one is pinned,
// else by its tag. integrity, when not empty, is the layer digest the
// lockfile records.
func (r *registry) fetchOCI(ctx context.Context, f Feature, digest, integrity string, dst *os.Root) (fetched, error) {
	got, err := r.fetchLayer(ctx, f, digest, integrity, dst)
	if l := r.login[strings.ToLower(f.registry)]; l != nil {
		if err != nil {
			// A registry's answer quoted in an error never carries the
			// password, whatever it echoed.
			if msg := l.redact(err.Error()); msg != err.Error() {
				err = errors.New(msg)
			}
		}
		got.user = l.Username
	}
	return got, err
}

func (r *registry) fetchLayer(ctx context.Context, f Feature, digest, integrity string, dst *os.Root) (fetched, error) {
	reference := f.tag
	if digest != "" {
		reference = digest
	}
	manifest, err := r.get(ctx, f, "manifests/"+reference, ociManifestType+", "+dockerManifestType, maxManifestBytes)
	if err != nil {
		return fetched{}, fmt.Errorf("manifest: %w", err)
	}
	sum := sha256.Sum256(manifest)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if digest != "" && got != digest {
		return fetched{}, fmt.Errorf("the manifest's digest is %s, not the %s it is pinned to", got, digest)
	}
	var m struct {
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return fetched{}, fmt.Errorf("the manifest is not valid JSON: %w", err)
	}
	layer := -1
	for i, l := range m.Layers {
		if l.MediaType == featureLayerType {
			layer = i
			break
		}
	}
	if layer < 0 && len(m.Layers) == 1 {
		layer = 0
	}
	if layer < 0 {
		return fetched{}, errors.New("the manifest has no feature layer; is it a devcontainer feature?")
	}
	l := m.Layers[layer]
	if !digestRE.MatchString(l.Digest) {
		return fetched{}, fmt.Errorf("the layer's digest %q is not a sha256 digest", l.Digest)
	}
	if integrity != "" && integrity != l.Digest {
		return fetched{}, fmt.Errorf("its content is %s, not the %s devcontainer-lock.json records", l.Digest, integrity)
	}
	if l.Size > maxFeatureDownload {
		return fetched{}, fmt.Errorf("its layer is %d bytes, more than %d", l.Size, maxFeatureDownload)
	}
	blob, err := r.get(ctx, f, "blobs/"+l.Digest, "*/*", maxFeatureDownload)
	if err != nil {
		return fetched{}, fmt.Errorf("layer: %w", err)
	}
	if err := checkDigest(blob, l.Digest); err != nil {
		return fetched{}, fmt.Errorf("layer: %w", err)
	}
	if err := unpackFeature(blob, dst); err != nil {
		return fetched{}, err
	}
	return fetched{resolved: f.registry + "/" + f.repository + "@" + got, integrity: l.Digest}, nil
}

// get is one registry request, with the registry's challenge answered
// first when it asks for one.
func (r *registry) get(ctx context.Context, f Feature, rest, accept string, limit int64) ([]byte, error) {
	u := "https://" + f.registry + "/v2/" + f.repository + "/" + rest
	scope := strings.ToLower(f.registry) + "/" + f.repository
	resp, err := r.do(ctx, u, accept, r.auth[scope])
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && r.auth[scope] == "" {
		challenge := resp.Header.Get("Www-Authenticate")
		// Only the registry's own answer is taken as its challenge, not
		// one from where it redirected the request.
		own := strings.EqualFold(resp.Request.URL.Host, f.registry)
		drain(resp)
		auth, err := r.authorize(ctx, f, challenge, own)
		if err != nil {
			return nil, err
		}
		r.auth[scope] = auth
		if resp, err = r.do(ctx, u, accept, auth); err != nil {
			return nil, err
		}
	}
	data, err := readOK(resp, limit)
	if err != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		err = r.refused(f, err)
	}
	return data, err
}

// refused explains a registry's refusal: a feature that may be private
// without a login, or one the login does not reach.
func (r *registry) refused(f Feature, err error) error {
	host := strings.ToLower(f.registry)
	if l := r.login[host]; l != nil {
		return fmt.Errorf("%w (the registry login of %s for %s does not reach %s)", err, l.Username, host, f.repository)
	}
	if r.lookupErr[host] != nil {
		return r.withLookup(err, host)
	}
	return fmt.Errorf("%w (a private feature needs a registry login for %s: add one under Settings, Registry logins)", err, host)
}

// authorize answers a registry's challenge: the Authorization value for
// its requests. own is set when the challenge came from the registry
// itself; the registry's login answers only such a challenge.
func (r *registry) authorize(ctx context.Context, f Feature, challenge string, own bool) (string, error) {
	scheme, params := parseChallenge(challenge)
	var login *RegistryLogin
	if own {
		login = r.loginFor(ctx, f.registry)
	}
	host := strings.ToLower(f.registry)
	switch {
	case strings.EqualFold(scheme, "bearer"):
		token, err := r.token(ctx, params, f.repository, host, login)
		if err != nil {
			return "", err
		}
		return "Bearer " + token, nil
	case strings.EqualFold(scheme, "basic") && login != nil:
		// The login goes to the registry itself, over https.
		return login.basic(), nil
	case strings.EqualFold(scheme, "basic") && r.lookupErr[host] != nil:
		return "", r.withLookup(fmt.Errorf("the registry %s asks for a username and password", host), host)
	case strings.EqualFold(scheme, "basic"):
		return "", fmt.Errorf("the registry %s asks for a username and password: "+
			"add a registry login for %s under Settings, Registry logins", host, host)
	}
	return "", fmt.Errorf("the registry %s asks for %s credentials, which Delta Agent does not send", host, strings.TrimSpace(scheme))
}

func (r *registry) do(ctx context.Context, u, accept, auth string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "platform-devcontainer-features")
	if auth != "" {
		// The client drops it on a redirect to another host (a blob's
		// CDN), as net/http does for Authorization.
		req.Header.Set("Authorization", auth)
	}
	return r.client.Do(req)
}

// token answers a registry's Bearer challenge: anonymously, or with the
// registry's login as Basic credentials to the https token service its
// own challenge names, as the distribution token protocol has it.
func (r *registry) token(ctx context.Context, params map[string]string, repository, host string, login *RegistryLogin) (string, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" || realm.User != nil {
		return "", fmt.Errorf("the registry's token service %q is not an https URL", params["realm"])
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + repository + ":pull"
	}
	q.Set("scope", scope)
	auth := ""
	if login != nil {
		q.Set("account", login.Username)
		auth = login.basic()
	}
	realm.RawQuery = q.Encode()
	resp, err := r.do(ctx, realm.String(), "application/json", auth)
	if err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	body, err := readOK(resp, 1<<20)
	if err != nil {
		denied := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
		switch {
		case denied && login != nil:
			return "", fmt.Errorf("token: %w (the registry refused the login of %s for %s)", err, login.Username, host)
		case denied && r.lookupErr[host] != nil:
			return "", r.withLookup(fmt.Errorf("token: %w", err), host)
		case denied:
			return "", fmt.Errorf("token: %w (a private feature needs a registry login for %s: add one under Settings, Registry logins)", err, host)
		}
		return "", fmt.Errorf("token: %w", err)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &t); err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	if t.Token == "" {
		t.Token = t.AccessToken
	}
	if t.Token == "" {
		return "", errors.New("the registry gave no token")
	}
	return t.Token, nil
}

// parseChallenge reads a WWW-Authenticate header: its scheme and
// key="value" parameters.
func parseChallenge(h string) (string, map[string]string) {
	h = strings.TrimSpace(h)
	scheme, rest, _ := strings.Cut(h, " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		after = strings.TrimSpace(after)
		var value string
		if strings.HasPrefix(after, `"`) {
			end := strings.IndexByte(after[1:], '"')
			if end < 0 {
				break
			}
			value, rest = after[1:1+end], after[2+end:]
		} else {
			value, rest, _ = strings.Cut(after, ",")
		}
		params[key] = value
		rest = strings.TrimLeft(strings.TrimSpace(rest), ",")
	}
	return scheme, params
}

// fetchTarball downloads a feature tarball into dst, checking it against
// the lockfile's integrity when there is one.
func fetchTarball(ctx context.Context, f Feature, integrity string, dst *os.Root) (fetched, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return fetched{}, err
	}
	req.Header.Set("User-Agent", "platform-devcontainer-features")
	resp, err := featureClient.Do(req)
	if err != nil {
		return fetched{}, err
	}
	data, err := readOK(resp, maxFeatureDownload)
	if err != nil {
		return fetched{}, err
	}
	sum := sha256.Sum256(data)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if integrity != "" && integrity != got {
		return fetched{}, fmt.Errorf("its content is %s, not the %s devcontainer-lock.json records", got, integrity)
	}
	if err := unpackFeature(data, dst); err != nil {
		return fetched{}, err
	}
	return fetched{resolved: f.url, integrity: got}, nil
}

// readOK reads a 200 response's body, at most limit bytes.
func readOK(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, fmt.Errorf("%s answered %s %s", resp.Request.URL.Redacted(), resp.Status, strings.TrimSpace(string(msg)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", resp.Request.URL.Redacted(), limit)
	}
	return data, nil
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

// checkDigest reports whether data is digest.
func checkDigest(data []byte, digest string) error {
	sum := sha256.Sum256(data)
	if got := "sha256:" + hex.EncodeToString(sum[:]); got != digest {
		return fmt.Errorf("the download is %s, not the %s it should be", got, digest)
	}
	return nil
}

// unpackFeature unpacks a feature's tar (gzipped or not) into dst. Only
// folders and regular files are written; a path that leads out is refused.
func unpackFeature(data []byte, dst *os.Root) error {
	var r io.Reader = bytes.NewReader(data)
	if len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		defer gz.Close()
		r = gz
	}
	tr := tar.NewReader(r)
	var size int64
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		if entries >= maxFeatureEntries {
			return fmt.Errorf("unpack: more than %d entries", maxFeatureEntries)
		}
		name := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, `\`, "/"), "./"))
		if name == "." || name == "" {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("unpack: %q leads out of the feature", hdr.Name)
		}
		local := filepath.FromSlash(name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := dst.MkdirAll(local, 0o755); err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
		case tar.TypeReg:
			if size += hdr.Size; size > maxFeatureUnpacked {
				return fmt.Errorf("unpack: larger than %d bytes", maxFeatureUnpacked)
			}
			if dir := path.Dir(name); dir != "." {
				if err := dst.MkdirAll(filepath.FromSlash(dir), 0o755); err != nil {
					return fmt.Errorf("unpack %s: %w", name, err)
				}
			}
			perm := os.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				perm = 0o755
			}
			out, err := dst.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
			if err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
			_, err = io.Copy(out, io.LimitReader(tr, hdr.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
		default:
			// Links, devices, pipes: not part of a feature Delta Agent installs.
		}
	}
}

// copyLocalFeature copies a feature folder of the project into dst,
// through roots on both sides.
func copyLocalFeature(projectDir, dir string, dst *os.Root) error {
	root, err := os.OpenRoot(projectDir)
	if err != nil {
		return err
	}
	defer root.Close()
	src, err := root.OpenRoot(filepath.FromSlash(dir))
	if err != nil {
		return fmt.Errorf("its folder %s is not in the project", dir)
	}
	defer src.Close()
	c := copier{src: src, dst: dst, seen: map[string]bool{}}
	var files []string
	walk := func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		if len(files) > maxLocalFeatureFiles {
			return fmt.Errorf("its folder %s holds more than %d files", dir, maxLocalFeatureFiles)
		}
		return nil
	}
	if err := fs.WalkDir(src.FS(), ".", walk); err != nil {
		return err
	}
	for _, f := range files {
		if err := c.copy(f); err != nil {
			return err
		}
	}
	if c.bytes > maxLocalFeatureBytes {
		return fmt.Errorf("its folder %s is larger than %d bytes", dir, maxLocalFeatureBytes)
	}
	return nil
}
