// Package config loads and validates the platform configuration.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/updates"
)

// Config is the on-disk configuration surface.
type Config struct {
	Server        ServerConfig        `toml:"server"`
	Runtime       RuntimeConfig       `toml:"runtime"`
	Herdr         HerdrConfig         `toml:"herdr"`
	Agents        AgentsConfig        `toml:"agents"`
	Modules       ModulesConfig       `toml:"modules"`
	UI            UIConfig            `toml:"ui"`
	Queue         QueueConfig         `toml:"queue"`
	TaskScope     TaskScopeConfig     `toml:"task_scope"`
	AgentUser     AgentUserConfig     `toml:"agent_user"`
	Container     ContainerConfig     `toml:"container"`
	Sandbox       SandboxConfig       `toml:"sandbox"`
	Connections   ConnectionsConfig   `toml:"connections"`
	Git           GitConfig           `toml:"git"`
	Logs          LogsConfig          `toml:"logs"`
	Storage       StorageConfig       `toml:"storage"`
	Notifications NotificationsConfig `toml:"notifications"`
	Network       NetworkConfig       `toml:"network"`
	Pricing       PricingConfig       `toml:"pricing"`
	Updates       UpdatesConfig       `toml:"updates"`
	Auth          AuthConfig          `toml:"auth"`
	Support       SupportConfig       `toml:"support"`
	Voice         VoiceConfig         `toml:"voice"`
}

// UpdatesConfig controls the opt-in release check. Off by default: Delta Agent
// sends no request until an admin turns it on. When on, it GETs the public
// release manifest at most once a day with standard HTTP headers and no
// identifiers. Offline mode ([network] offline) makes no request either way.
type UpdatesConfig struct {
	Check bool `toml:"check"`
	// URL is the release manifest (latest.json). Empty takes the URL the
	// build was released with; a build without one cannot check.
	URL string `toml:"url"`
}

// SupportConfig is [support]: where Report a problem sends people.
type SupportConfig struct {
	// IssueURL is the issue tracker Delta Agent's problems are reported to: its
	// issues page or its new-issue form, on GitHub, GitLab, Gitea or
	// Forgejo. Report a problem and `delta-agent bug-report` open the form with
	// a title and the environment filled in; nothing is sent until the
	// person submits it, and they attach the bundle themselves. A missing key
	// takes DefaultIssueURL; an explicit "" switches the form off. Empty
	// offers the report's text to copy instead.
	IssueURL string `toml:"issue_url"`
}

// PublicIssueURL is Delta Agent's public issue tracker.
const PublicIssueURL = "https://github.com/deltaagent-app/delta-agent/issues"

// defaultIssueURL is injected through -ldflags by the official release's
// scripts (scripts/release.sh, scripts/publish-image.sh). It is empty in any
// other build, whose reports are not sent to the public tracker unasked.
var defaultIssueURL string

// DefaultIssueURL is the tracker this build uses when config.toml has no
// [support] issue_url, or "" when the build has none.
func DefaultIssueURL() string { return strings.TrimSpace(defaultIssueURL) }

// IssueURLFrom reads [support] issue_url from the text of a config.toml that
// does not load, as Load would. Text that cannot say what was chosen gives "":
// a switched-off tracker must not come back because of an error elsewhere.
func IssueURLFrom(text string) string {
	file := struct {
		Support SupportConfig `toml:"support"`
	}{SupportConfig{IssueURL: DefaultIssueURL()}}
	if _, err := toml.Decode(text, &file); err != nil {
		return ""
	}
	if err := finalizeSupport(&file.Support); err != nil {
		return ""
	}
	return file.Support.IssueURL
}

// VoiceConfig is [voice]: where the Agent chat's dictation sends recorded
// speech to be turned into text. Empty TranscribeURL keeps dictation off.
// Settings › Server overrides the endpoint's four fields live (KeyVoice) and
// holds a hosted key sealed; APIKeyFile stays config.toml's alone.
type VoiceConfig struct {
	// TranscribeURL is an OpenAI-compatible transcription endpoint
	// (multipart POST with a file field, JSON {"text": ...} back), such as
	// whisper.cpp's server started with --inference-path
	// /v1/audio/transcriptions. Plain http is accepted only for a loopback
	// host; credentials belong in a sealed key or APIKeyFile, not in the URL.
	TranscribeURL string `toml:"transcribe_url" json:"transcribe_url"`
	// Provider names the destination to people before their first
	// recording, such as "whisper.cpp on this server". Empty shows the
	// endpoint's host.
	Provider string `toml:"provider" json:"provider"`
	// Model is sent as the request's model field; empty sends none.
	Model string `toml:"model" json:"model"`
	// Language is an ISO 639-1 hint such as "en"; empty lets the engine
	// detect the language.
	Language string `toml:"language" json:"language"`
	// APIKeyFile holds a hosted endpoint's key, sent as a bearer token
	// when Settings holds none for the endpoint. It is read for each
	// recording and never returned or logged, and never part of an
	// override.
	APIKeyFile string `toml:"api_key_file" json:"-"`
}

// Endpoint is v without APIKeyFile: the part Settings overrides.
func (v VoiceConfig) Endpoint() VoiceConfig {
	v.APIKeyFile = ""
	return v
}

// NormalizeVoice trims and checks a [voice] endpoint from Settings with the
// rules config.toml's goes through. APIKeyFile is dropped: a path the server
// reads and sends away is set in config.toml alone.
func NormalizeVoice(v VoiceConfig) (VoiceConfig, error) {
	v.APIKeyFile = ""
	if err := finalizeVoice(&v); err != nil {
		return VoiceConfig{}, errors.New(strings.TrimPrefix(err.Error(), "config: "))
	}
	return v, nil
}

// MaxVoiceProvider is the longest [voice] provider label, in characters.
const MaxVoiceProvider = 60

// NetworkConfig governs outbound integrations of this server.
type NetworkConfig struct {
	Offline bool `toml:"offline"`
}

// CheckNetwork refuses settings that need ongoing external access. Silently
// dropping TLS or running a container task directly would weaken isolation.
func (c Config) CheckNetwork() error {
	if !c.Network.Offline {
		return nil
	}
	switch {
	case c.Server.TLS == TLSACME:
		return errors.New("offline mode requires certificate files or TLS off instead of automatic ACME renewal")
	case !c.Runtime.Direct() && c.Herdr.Remote != "":
		return errors.New("offline mode requires a local runtime instead of a remote herdr session")
	case c.Container.Enabled:
		return errors.New("offline mode requires container.enabled = false because the engine can pull images and run networked builds")
	}
	return nil
}

// DefaultPricingURL is models.dev's public catalog, the list prices OpenCode
// itself prices from.
const DefaultPricingURL = "https://models.dev/api.json"

// PricingConfig controls the list prices that put a cost on the usage of
// agents that report none (Codex, and OpenCode on a subscription). The
// binary carries a snapshot of the catalog; refreshing keeps new models
// priced between releases.
type PricingConfig struct {
	// Refresh is tri-state: unset means enabled. Enabled fetches the
	// catalog at most once a day into <data dir>/pricing.json; disabled
	// prices from that file if it exists, else from the built-in snapshot,
	// and makes no request.
	Refresh *bool `toml:"refresh"`
	// URL is the models.dev-format catalog to fetch. Empty takes
	// DefaultPricingURL.
	URL string `toml:"url"`
	// CachePath is where the fetched catalog is kept. Empty takes
	// <data dir>/pricing.json.
	CachePath string `toml:"cache_path"`
}

// RefreshEnabled reports whether the price catalog is fetched.
func (p PricingConfig) RefreshEnabled() bool { return p.Refresh == nil || *p.Refresh }

// TaskScopeConfig bounds each task agent and everything it starts in a
// transient systemd scope of its own. Without it a build burst runs in the
// session scope that also holds the desktop: it is never throttled and never
// the kernel OOM killer's preferred victim, so the desktop loses a renderer
// instead. The scope is per task, never per session.
type TaskScopeConfig struct {
	// Enabled is tri-state: unset means enabled. A host without a systemd user
	// manager skips the scope at run start instead of failing the run.
	Enabled *bool `toml:"enabled"`
	// MemoryHigh throttles and reclaims; MemoryMax is the hard line whose
	// breach kills inside this task's cgroup. Both are systemd sizes ("4G").
	MemoryHigh string `toml:"memory_high"`
	MemoryMax  string `toml:"memory_max"`
	// MemorySwapMax keeps a task from pushing swap over the edge by moving its
	// anonymous memory there. Empty takes the 1G default.
	MemorySwapMax string `toml:"memory_swap_max"`
	// OOMScoreAdjust raises the task's descendants for the kernel OOM killer,
	// above Chromium's renderer default (300) but below the buildguard burst
	// (600), so a global OOM takes a task's child rather than a browser
	// renderer. Inside the scope the agent itself runs below them at 0
	// (taskScopeAgentOOMScoreAdjust): a memcg OOM then prefers a child even
	// when the agent is the largest remaining process.
	OOMScoreAdjust int `toml:"oom_score_adjust"`
	// Slice places every task scope in one parent slice. It carries no limit
	// of its own unless SliceMemoryHigh sets one.
	Slice string `toml:"slice"`
	// SliceMemoryHigh is the memory.high of Slice itself: all task agents
	// together are throttled and reclaimed there before the desktop is. A
	// systemd size ("16G") or a share of the machine's memory ("50%"), set
	// on each machine that starts a run in a scope (taskslice.go). Empty,
	// the default, leaves the slice alone, as before.
	SliceMemoryHigh string `toml:"slice_memory_high"`
}

// TaskScopeEnabled reports whether runs get their own transient scope. Unset
// means enabled; the scope is the safe default.
func (c TaskScopeConfig) TaskScopeEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// AgentUserConfig runs task agents as a dedicated OS user instead of the
// operator's. The operator's account is usually in docker or sudo and, on WSL,
// can reach Windows through interop: an agent running as that account can
// become root and read anything, including the server's opened secrets key.
// A separate user that holds none of those rights confines an agent to the
// worktrees and projects Delta Agent grants it. The account, its sudo rule and
// the view of its home are set up once by `delta-agent agent-user setup`.
type AgentUserConfig struct {
	// Name is the account agents run as. Empty (the default) runs them as the
	// server's own user, exactly as before.
	Name string `toml:"name"`
	// HomeView is a directory where the server reads the agent user's home
	// (a bindfs mount that maps the agent's files to the server's user), so
	// it can tail the agent's own transcripts. Empty takes
	// <data dir>/agent-home.
	HomeView string `toml:"home_view"`
}

// Enabled reports whether agents run as a separate user.
func (c AgentUserConfig) Enabled() bool { return strings.TrimSpace(c.Name) != "" }

// AgentReadHome is where the server reads the agents' own files
// (transcripts, sessions, sign-ins): the view of the agent user's home, the
// container home, or "" for the server's own home.
func AgentReadHome(c Config) string {
	if c.AgentUser.Enabled() {
		return c.AgentUser.HomeView
	}
	if c.Container.Enabled {
		return c.Container.Home
	}
	return ""
}

// ContainerConfig runs each task agent in a Docker or Podman container that
// sees only the task's workspace, the repository's git directory and a home
// of its own, instead of everything the operator's account can reach. It
// needs no sudo, ACLs or systemd, so it also works on macOS and on WSL
// without systemd. The container's limits come from [task_scope].
type ContainerConfig struct {
	// Enabled runs agents in containers. Off (the default) runs them on the
	// host exactly as before.
	Enabled bool `toml:"enabled"`
	// Runtime is "docker" or "podman". Empty takes podman when it is
	// installed, else docker.
	Runtime string `toml:"runtime"`
	// Image is the image agents run in. Empty takes Delta Agent's built-in
	// image (Node with claude, codex, opencode and agy installed), built
	// locally the first time a task needs it. A custom image must put the
	// agent's binary on PATH.
	Image string `toml:"image"`
	// Network is the container's network: "full" (the default) reaches the
	// internet but, on Linux, not services on this machine's loopback (an
	// engine in a VM, Docker Desktop or a Podman machine, forwards
	// host.docker.internal there); "allowlist"
	// has no network of its own and reaches only the agent's model API and
	// the hosts in Allow, through Delta Agent's proxy; "host" shares the host's
	// network. On full and allowlist the agent reaches Delta Agent's API
	// through its run's gateway, with its run token only.
	Network string `toml:"network"`
	// Allow are the hosts an agent on the allowlist network may reach
	// besides its model API: "github.com", "*.githubusercontent.com" (the
	// subdomains), "git.example.com:8443". A host without a port allows 80
	// and 443. Ignored on the other networks.
	Allow []string `toml:"allow"`
	// CPUs caps the CPUs a container may use ("2", "1.5"). Empty sets no cap.
	CPUs string `toml:"cpus"`
	// MaxCPUs and MaxMemory are the most a project or a person starting a
	// task can set in a project that runs its tasks in the sandbox. Empty
	// takes the server's own limit, CPUs and [task_scope] memory_max; where
	// that is empty too there is no maximum.
	MaxCPUs   string `toml:"max_cpus"`
	MaxMemory string `toml:"max_memory"`
	// ModelAddresses are the addresses of models the agents were pointed at
	// instead of their maker's, "claude=http://192.0.2.20:11434": the
	// sandbox lets that agent reach them in every mode. They are set here
	// and nowhere else, since the agents can write to their own settings.
	// finalizeContainer leaves each as "<agent>=<host>:<port>".
	ModelAddresses []string `toml:"model_addresses"`
	// Home is the host directory that is the agent's home in every
	// container: the agents' sign-ins, settings and transcripts live here,
	// apart from the operator's own. Empty takes <data dir>/container-home.
	Home string `toml:"home"`
}

// ConnectionsConfig customizes the connection catalogue.
type ConnectionsConfig struct {
	// CatalogFile is the JSON file of additional catalogue entries shown
	// beside the built-in services (README, Custom catalogue entries). Empty
	// shows only the built-in catalogue. The file is read once at start-up; a
	// missing or invalid file fails the start rather than silently hiding
	// the entries.
	CatalogFile string `toml:"catalog_file"`
}

// Container networks.
const (
	ContainerNetworkFull      = "full"
	ContainerNetworkAllowlist = "allowlist"
	ContainerNetworkHost      = "host"
)

// containerImageRE is a conservative image reference: registry, path, tag
// and digest characters only, never an option.
var containerImageRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)

// containerCPUsRE is a positive decimal CPU count.
var containerCPUsRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// finalizeContainer validates [container] and fills its defaults.
func finalizeContainer(c *ContainerConfig, au AgentUserConfig, dataDir string) error {
	c.Runtime = strings.ToLower(strings.TrimSpace(c.Runtime))
	c.Image = strings.TrimSpace(c.Image)
	c.Network = strings.ToLower(strings.TrimSpace(c.Network))
	c.CPUs = strings.TrimSpace(c.CPUs)
	c.Home = strings.TrimSpace(c.Home)
	switch c.Runtime {
	case "", "docker", "podman":
	default:
		return fmt.Errorf("config: container.runtime %q must be \"docker\", \"podman\" or empty", c.Runtime)
	}
	if c.Network == "" {
		c.Network = ContainerNetworkFull
	}
	switch c.Network {
	case ContainerNetworkFull, ContainerNetworkAllowlist, ContainerNetworkHost:
	default:
		return fmt.Errorf("config: container.network %q must be \"full\", \"allowlist\" or \"host\"", c.Network)
	}
	allow := make([]string, 0, len(c.Allow))
	for _, entry := range c.Allow {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		rule, err := egress.ParseRule(entry)
		if err != nil {
			return fmt.Errorf("config: container.allow: %w", err)
		}
		if s := rule.String(); !slices.Contains(allow, s) {
			allow = append(allow, s)
		}
	}
	c.Allow = allow
	if c.Image != "" && !containerImageRE.MatchString(c.Image) {
		return fmt.Errorf("config: container.image %q is not an image reference", c.Image)
	}
	if c.CPUs != "" && !ValidCPUs(c.CPUs) {
		return fmt.Errorf("config: container.cpus %q is not a positive number of CPUs", c.CPUs)
	}
	if err := finalizeContainerSandbox(c); err != nil {
		return err
	}
	if c.Home == "" {
		c.Home = filepath.Join(dataDir, "container-home")
	}
	c.Home = filepath.Clean(Expand(c.Home))
	if !filepath.IsAbs(c.Home) {
		return fmt.Errorf("config: container.home %q is not an absolute path", c.Home)
	}
	if c.Enabled && au.Enabled() {
		return errors.New("config: set either [agent_user] or [container] enabled, not both")
	}
	return nil
}

// agentUserNameRE is the portable user-name grammar useradd accepts.
var agentUserNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

type ServerConfig struct {
	Addr string `toml:"addr"`
	DB   string `toml:"db"`
	// Auth says whether the API asks for a sign-in. AuthOn: always; a server
	// that starts without a token and without accounts makes one. AuthOff:
	// never, until a user account exists; finalize then drops Token and
	// TokenSHA256, so every check of them reads as no token. Empty, a file
	// from before the key: on when a token is set, and for an install whose
	// database does not exist yet (NeedsToken). A new config.toml says on.
	Auth string `toml:"auth"`
	// Token is the operator token in plain text, which agents can read here.
	Token string `toml:"token"`
	// TokenSHA256 is the hex SHA-256 of the operator token instead, so the
	// file holds nothing an agent could present. It cannot be combined with
	// Token.
	TokenSHA256 string `toml:"token_sha256"`
	// AllowedOrigins lists extra origins permitted for mutating requests when
	// they differ from the request host (reverse proxy or separate UI origin).
	AllowedOrigins []string `toml:"allowed_origins"`
	// AllowedHosts lists extra request Host names the API accepts. Loopback
	// names and the concrete host part of addr are always accepted; this is
	// the DNS-rebinding allow-list for remote/tailnet access.
	AllowedHosts []string `toml:"allowed_hosts"`
	// PublicURL is the address people browse to from other devices, such as
	// https://platform.example.com: the remote access switch. Its host is an
	// allowed host and its origin an allowed origin, notification links
	// point at it, and the server refuses to start without a token while it
	// is set (CheckExposure).
	PublicURL string `toml:"public_url"`
	// TLS is how Delta Agent serves HTTPS itself: "" (none: plain HTTP on addr,
	// behind a reverse proxy or tunnel), "acme" (a Let's Encrypt certificate
	// for public_url's host) or "files" (TLSCert and TLSKey, for example from
	// an ACME client or `tailscale cert`). HTTPS listens on HTTPSAddr; addr
	// stays the plain listener local clients and agents use.
	TLS string `toml:"tls"`
	// HTTPSAddr is the HTTPS listener while TLS is set; default ":443".
	HTTPSAddr string `toml:"https_addr"`
	// HTTPAddr, when set with TLS, is a plain HTTP listener that answers
	// ACME HTTP-01 challenges and redirects everything else to public_url.
	HTTPAddr string `toml:"http_addr"`
	// TLSCert and TLSKey are PEM files for TLS = "files". They are read
	// again when they change, so a renewed certificate needs no restart.
	TLSCert string `toml:"tls_cert"`
	TLSKey  string `toml:"tls_key"`
	// ACMEEmail is the contact the certificate authority may write to about
	// expiring certificates; optional.
	ACMEEmail string `toml:"acme_email"`
	// ACMECA is the ACME directory URL; default Let's Encrypt's production
	// directory. Its staging directory suits a first try.
	ACMECA string `toml:"acme_ca"`
	// ACMEDir caches the account key and certificates; default
	// <data dir>/acme.
	ACMEDir string `toml:"acme_dir"`
}

// TLS modes of [server] tls.
const (
	TLSOff   = ""
	TLSACME  = "acme"
	TLSFiles = "files"
)

// Values of [server] auth.
const (
	AuthOn  = "on"
	AuthOff = "off"
)

// DefaultHTTPSAddr is where HTTPS listens when [server] https_addr is unset.
const DefaultHTTPSAddr = ":443"

// AuthConfigured reports whether the API requires the operator's token.
func (s ServerConfig) AuthConfigured() bool {
	return s.Token != "" || s.TokenSHA256 != ""
}

// NeedsToken reports whether a server that starts with this configuration
// should have an operator token and has none. freshInstall says its database
// does not exist yet: a file without the auth key then means on, like the one
// Delta Agent writes, while an install that already ran without a token keeps
// running, with a warning, until its owner turns sign-in on.
func (s ServerConfig) NeedsToken(freshInstall bool) bool {
	if s.AuthConfigured() || s.Auth == AuthOff {
		return false
	}
	return s.Auth == AuthOn || freshInstall
}

// ServesTLS reports whether Delta Agent terminates HTTPS itself.
func (s ServerConfig) ServesTLS() bool { return s.TLS != TLSOff }

// PublicHost is public_url's host name without a port, or "".
func (s ServerConfig) PublicHost() string {
	u, err := url.Parse(s.PublicURL)
	if err != nil || s.PublicURL == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// Listeners are the addresses the server listens on: addr, then the HTTPS
// and redirect listeners when TLS is on.
func (s ServerConfig) Listeners() []string {
	out := []string{s.Addr}
	if s.ServesTLS() {
		out = append(out, s.HTTPSAddr)
		if s.HTTPAddr != "" {
			out = append(out, s.HTTPAddr)
		}
	}
	return out
}

// ErrExposedWithoutAuth is CheckExposure's refusal.
var ErrExposedWithoutAuth = errors.New("refusing to serve beyond this machine without a token")

// CheckExposure is the rule serve applies before it listens: a listener
// other machines may reach, or a public_url, needs the operator's token.
// Without one anyone who reaches the address could start agents, which run
// commands as this user.
func (s ServerConfig) CheckExposure() error {
	if s.AuthConfigured() {
		return nil
	}
	if s.Auth == AuthOff && (s.PublicURL != "" || slices.ContainsFunc(s.Listeners(), ListensBeyondLoopback)) {
		return fmt.Errorf("%w: [server] auth is \"off\", which is for 127.0.0.1 without a public_url only. Run `delta-agent token new` (it turns sign-in on and prints a sign-in link), then start again", ErrExposedWithoutAuth)
	}
	if s.PublicURL != "" {
		return fmt.Errorf("%w: [server] public_url is %s. Run `delta-agent token new` (it sets [server] token_sha256 and prints a sign-in link), then start again", ErrExposedWithoutAuth, s.PublicURL)
	}
	for _, addr := range s.Listeners() {
		if ListensBeyondLoopback(addr) {
			return fmt.Errorf("%w: it would listen on %s, which other machines may reach. Run `delta-agent token new` (it sets [server] token_sha256 and prints a sign-in link), or listen on 127.0.0.1 only", ErrExposedWithoutAuth, addr)
		}
	}
	return nil
}

// ListensBeyondLoopback reports whether other machines may reach an address
// a server listens on: any host other than a loopback IP or "localhost". An
// empty host (":8789") listens on every interface.
func ListensBeyondLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return false
	}
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// finalizeServerAccess validates public_url and the HTTPS settings.
func finalizeServerAccess(s *ServerConfig, dataDir string) error {
	u, err := NormalizePublicURL(s.PublicURL)
	if err != nil {
		return fmt.Errorf("config: server.public_url %w", err)
	}
	s.PublicURL = u
	s.TLS = strings.ToLower(strings.TrimSpace(s.TLS))
	if s.TLS == "off" || s.TLS == "none" {
		s.TLS = TLSOff
	}
	s.HTTPSAddr = strings.TrimSpace(s.HTTPSAddr)
	s.HTTPAddr = strings.TrimSpace(s.HTTPAddr)
	s.TLSCert = strings.TrimSpace(s.TLSCert)
	s.TLSKey = strings.TrimSpace(s.TLSKey)
	s.ACMEEmail = strings.TrimSpace(s.ACMEEmail)
	s.ACMECA = strings.TrimSpace(s.ACMECA)
	s.ACMEDir = strings.TrimSpace(s.ACMEDir)
	switch s.TLS {
	case TLSOff:
		// https_addr, http_addr and the certificate settings wait unused
		// while tls is off, so switching it off is one change.
		return nil
	case TLSACME, TLSFiles:
	default:
		return fmt.Errorf(`config: server.tls %q must be "", "acme" or "files"`, s.TLS)
	}
	if s.PublicURL == "" || !strings.HasPrefix(s.PublicURL, "https://") {
		return errors.New("config: server.tls needs server.public_url, the https:// address people browse to")
	}
	if s.HTTPSAddr == "" {
		s.HTTPSAddr = DefaultHTTPSAddr
	}
	for _, a := range []struct{ key, addr string }{{"https_addr", s.HTTPSAddr}, {"http_addr", s.HTTPAddr}} {
		if a.addr == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(a.addr); err != nil {
			return fmt.Errorf("config: server.%s %q must be host:port, such as :443", a.key, a.addr)
		}
		if sameListener(a.addr, s.Addr) {
			return fmt.Errorf("config: server.%s %q is the same address as server.addr", a.key, a.addr)
		}
	}
	if s.HTTPAddr != "" && sameListener(s.HTTPAddr, s.HTTPSAddr) {
		return errors.New("config: server.http_addr and server.https_addr must differ")
	}
	switch s.TLS {
	case TLSACME:
		host := s.PublicHost()
		if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
			return fmt.Errorf(`config: server.tls = "acme" needs a DNS name in server.public_url, not %q`, host)
		}
		if s.ACMECA != "" {
			if ca, err := url.Parse(s.ACMECA); err != nil || ca.Scheme != "https" || ca.Host == "" {
				return fmt.Errorf("config: server.acme_ca %q must be an https:// ACME directory URL", s.ACMECA)
			}
		}
		if s.ACMEDir == "" {
			s.ACMEDir = filepath.Join(dataDir, "acme")
		}
		s.ACMEDir = Expand(s.ACMEDir)
		if s.TLSCert != "" || s.TLSKey != "" {
			return errors.New(`config: server.tls_cert and server.tls_key are for server.tls = "files"`)
		}
	case TLSFiles:
		if s.TLSCert == "" || s.TLSKey == "" {
			return errors.New(`config: server.tls = "files" needs server.tls_cert and server.tls_key`)
		}
		s.TLSCert, s.TLSKey = Expand(s.TLSCert), Expand(s.TLSKey)
	}
	return nil
}

// sameListener reports whether two listen addresses take the same port on an
// overlapping interface.
func sameListener(a, b string) bool {
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil || ap != bp {
		return false
	}
	return ah == bh || ah == "" || bh == "" || ah == "0.0.0.0" || bh == "0.0.0.0" || ah == "::" || bh == "::"
}

// Runtime backends: where agents' terminals live.
const (
	// BackendHerdr runs agents in panes of an external herdr session.
	BackendHerdr = "herdr"
	// BackendDirect runs agents in Delta Agent's built-in terminal host
	// (`delta-agent host`), which needs no herdr installation.
	BackendDirect = "direct"
)

// RuntimeConfig selects where agents run.
type RuntimeConfig struct {
	// Backend is "herdr" or "direct". Both keep agents alive across restarts
	// of the Delta Agent server; direct starts its own host process instead of
	// herdr. A new install's config.toml names FreshBackend; a file that
	// leaves it out means herdr, the only backend when that file was written.
	Backend string `toml:"backend"`
	// HostSocket is the direct backend's socket. It defaults to
	// <data dir>/host.sock, so each instance has its own host.
	HostSocket string `toml:"host_socket"`
	// HostRows and HostCols size the direct backend's terminals (40 by 120
	// by default). A running host keeps the size it started with.
	HostRows int `toml:"host_rows"`
	HostCols int `toml:"host_cols"`
}

// FreshBackend is the backend a new install starts with: the built-in
// terminal host where it runs, so nothing else has to be installed, else
// herdr. The setup wizard offers the other one. config cannot import
// termhost, so this repeats termhost.Supported; a test in runtimebackend
// keeps the two in step.
func FreshBackend() string {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		return BackendDirect
	}
	return BackendHerdr
}

// Direct reports whether agents run in the built-in terminal host.
func (r RuntimeConfig) Direct() bool { return r.Backend == BackendDirect }

// HostSession is the session a run records when it runs in the built-in
// terminal host. A herdr session name cannot contain a slash, so it never
// names a herdr session.
const HostSession = "platform/host"

// RuntimeSession is the session new runs record: the herdr session, or
// HostSession under the direct backend.
func (c Config) RuntimeSession() string {
	if c.Runtime.Direct() {
		return HostSession
	}
	return c.Herdr.Session
}

type HerdrConfig struct {
	Session   string `toml:"session"`
	Binary    string `toml:"binary"`
	AutoStart bool   `toml:"auto_start"`
	// Protocol is the oldest herdr protocol accepted (herdr.MinProtocol). A
	// newer herdr is used too, with a warning in doctor.
	Protocol int `toml:"protocol"`
	// Remote is an experimental herdr --remote target passed to the headless
	// server command. Empty keeps the default local socket behavior.
	Remote string `toml:"remote"`
}

// LogsConfig selects the slog handler format.
type LogsConfig struct {
	Format string `toml:"format"` // text|json
}

// StorageConfig controls the data directory, database retention and the
// default backup directory.
type StorageConfig struct {
	// DataDir holds this instance's state. The database, worktrees and backups
	// default to paths under it. It defaults to $XDG_DATA_HOME/delta-agent; a
	// second instance on the same machine sets its own.
	DataDir string `toml:"data_dir"`
	// RetentionDays deletes terminal tasks older than this many days when > 0.
	RetentionDays int `toml:"retention_days"`
	// TrimToolOutputDays cuts the tool output of tasks that finished more
	// than this many days ago down to its first and last kilobyte, when > 0.
	// The tasks and the rest of their conversation stay.
	TrimToolOutputDays int `toml:"trim_tool_output_days"`
	// BackupDir is where `delta-agent backup` and the admin backup endpoint write
	// database copies. It defaults to <data dir>/backups.
	BackupDir string `toml:"backup_dir"`
	// MigrationBackups is how many copies taken before an upgrade migrates
	// the database are kept in BackupDir; 0 migrates without one. Unset
	// means DefaultMigrationBackups; read it through KeepMigrationBackups.
	MigrationBackups *int `toml:"migration_backups"`
	// ManualBackups is how many manual backups (Back up now, platform backup)
	// are kept in BackupDir; 0 keeps all of them. Unset means
	// DefaultManualBackups; read it through KeepManualBackups.
	ManualBackups *int `toml:"manual_backups"`
	// BackupTime is the local HH:MM time of the scheduled backup. Empty
	// disables scheduled backups.
	BackupTime string `toml:"backup_time"`
	// DailyBackups is how many daily scheduled copies are kept; 0 takes
	// none.
	DailyBackups int `toml:"daily_backups"`
	// WeeklyBackups is how many weekly scheduled copies are kept; 0 takes
	// none.
	WeeklyBackups int `toml:"weekly_backups"`
}

// DefaultMigrationBackups is [storage] migration_backups when it is unset.
const DefaultMigrationBackups = 1

// DefaultManualBackups is [storage] manual_backups when it is unset.
const DefaultManualBackups = 5

// KeepMigrationBackups is how many pre-migration copies to keep.
func (s StorageConfig) KeepMigrationBackups() int {
	if s.MigrationBackups == nil {
		return DefaultMigrationBackups
	}
	return *s.MigrationBackups
}

// KeepManualBackups is how many manual backups to keep; 0 keeps all.
func (s StorageConfig) KeepManualBackups() int {
	if s.ManualBackups == nil {
		return DefaultManualBackups
	}
	return *s.ManualBackups
}

// CustomAgent declares an agent kind the platform has no built-in descriptor
// for. A minimal entry supplies only kind/binary/args (terminal-only). Optional
// preset, adapter_file, protocol ("acp"), resume/model flags, transcript,
// status, and dialog fields turn it into a pluggable adapter with a native
// conversation view, resume, and approvals without modifying Delta Agent.
type CustomAgent struct {
	Kind           string                      `toml:"kind"`
	Label          string                      `toml:"label"`
	Binary         string                      `toml:"binary"`
	Args           []string                    `toml:"args"`
	Transcripts    string                      `toml:"transcripts"`
	Capabilities   []string                    `toml:"capabilities"`
	Protocol       string                      `toml:"protocol"`
	Preset         string                      `toml:"preset"`
	AdapterFile    string                      `toml:"adapter_file"`
	ResumeArgs     []string                    `toml:"resume_args"`
	SessionIDFlag  string                      `toml:"session_id_flag"`
	SessionIDFlags []string                    `toml:"session_id_flags"`
	ModelFlag      string                      `toml:"model_flag"`
	EffortFlag     string                      `toml:"effort_flag"`
	Efforts        []string                    `toml:"efforts"`
	Transcript     agentadapter.TranscriptSpec `toml:"transcript"`
	Status         agentadapter.StatusSpec     `toml:"status"`
	Dialog         agentadapter.DialogSpec     `toml:"dialog"`
}

// AdapterSpec converts a CustomAgent entry to its normalized agentadapter.Spec.
func (ca CustomAgent) AdapterSpec() agentadapter.Spec {
	return agentadapter.Spec{
		Kind:         ca.Kind,
		Label:        ca.Label,
		Binary:       ca.Binary,
		Args:         ca.Args,
		Protocol:     ca.Protocol,
		Capabilities: ca.Capabilities,
		Launch: agentadapter.LaunchSpec{
			ResumeArgs:     ca.ResumeArgs,
			SessionIDFlag:  ca.SessionIDFlag,
			SessionIDFlags: ca.SessionIDFlags,
			ModelFlag:      ca.ModelFlag,
			EffortFlag:     ca.EffortFlag,
			Efforts:        ca.Efforts,
		},
		Transcript: ca.Transcript,
		Status:     ca.Status,
		Dialog:     ca.Dialog,
	}.Normalize()
}

func (ca *CustomAgent) applyAdapterSpec(s agentadapter.Spec) {
	ca.Kind = s.Kind
	ca.Label = s.Label
	ca.Binary = s.Binary
	ca.Args = s.Args
	ca.Protocol = s.Protocol
	ca.Capabilities = s.Capabilities
	ca.ResumeArgs = s.Launch.ResumeArgs
	ca.SessionIDFlag = s.Launch.SessionIDFlag
	ca.SessionIDFlags = s.Launch.SessionIDFlags
	ca.ModelFlag = s.Launch.ModelFlag
	ca.EffortFlag = s.Launch.EffortFlag
	ca.Efforts = s.Launch.Efforts
	ca.Transcript = s.Transcript
	ca.Status = s.Status
	ca.Dialog = s.Dialog
}

type AgentsConfig struct {
	Default string `toml:"default"`
	// Allowed are the agent platforms tasks may use. Empty means none: a
	// platform is added explicitly, here or from the settings page
	// (KeyAgentsAllowed). Custom agents are always allowed.
	Allowed []string `toml:"allowed"`
	// OtherModels are the agent platforms (claude, codex) whose model menu
	// also offers another subscription's models, on the key Delta Agent holds
	// for it. Empty means each app offers its own models only.
	OtherModels []string      `toml:"other_models"`
	Custom      []CustomAgent `toml:"custom"`
	// Learnings asks runs with settings kept from an archived named agent to
	// end with a structured block of memories and skills worth keeping. The platform turns those blocks into
	// reviewable proposals; it never accepts them on its own.
	Learnings *bool `toml:"learnings"`
	// Subtasks lets an agent hand part of its task to another run with a
	// delta-agent:subtask block.
	Subtasks *bool `toml:"subtasks"`
	// PlatformCore gives new tasks the Delta Agent core: the replies guide, the
	// reply-block protocols and the API pointer go to the agent as part of its
	// system prompt or instructions (Claude, Codex, OpenCode) or at the head
	// of its brief (custom agents and Antigravity CLI), and the task's context
	// keeps only the task's own text. A task's own platform_core wins. Unset
	// means off.
	PlatformCore bool `toml:"platform_core"`
	// AutocompactTokens is the compaction window every Claude, Codex and
	// OpenCode run gets unless its task names its own: the agent compacts its
	// conversation before its context reaches it. Unset or 0 means
	// DefaultAutocompactTokens; otherwise MinAutocompactTokens to
	// MaxAutocompactTokens.
	AutocompactTokens int64 `toml:"autocompact_tokens"`
	// CodexAppServer drives Codex tasks over the messages of
	// `codex app-server` instead of typing into its terminal app and reading
	// the screen. A pilot: unset means off. A run on a runner too old for
	// it keeps the terminal app.
	CodexAppServer bool `toml:"codex_app_server"`
	// ClaudeStreamJSON drives Claude Code tasks over the stream-json messages
	// of `claude --print` instead of its terminal app.
	ClaudeStreamJSON bool `toml:"claude_stream_json"`
}

// Compaction window bounds. Claude Code takes --autocompact from 100k tokens.
// MaxAutocompactTokens is Delta Agent's context ceiling: no task's agent runs
// with a larger window, so each compacts before its context reaches 300k
// (Claude about 32k below the window, Codex at 90% of it, OpenCode at 85%).
// The default leaves room under the ceiling for the step that carries the
// context past the agent's trigger: 99.9% of steps add under 34k.
const (
	MinAutocompactTokens     = 100_000
	MaxAutocompactTokens     = 300_000
	DefaultAutocompactTokens = 280_000
)

// ValidAutocompact reports whether n is a compaction window Delta Agent passes
// on. 0, which stands for the default, is not one.
func ValidAutocompact(n int64) bool {
	return n >= MinAutocompactTokens && n <= MaxAutocompactTokens
}

// CompactionWindow is the window a task that names none runs with.
func (c AgentsConfig) CompactionWindow() int64 {
	if c.AutocompactTokens <= 0 {
		return DefaultAutocompactTokens
	}
	return min(c.AutocompactTokens, MaxAutocompactTokens)
}

// LearningsEnabled reports whether the capture instruction is delivered.
// An unset value means enabled, so existing config files pick up the feature.
func (c AgentsConfig) LearningsEnabled() bool {
	return c.Learnings == nil || *c.Learnings
}

// SubtasksEnabled reports whether agents may start subtasks. An unset value
// means enabled.
func (c AgentsConfig) SubtasksEnabled() bool {
	return c.Subtasks == nil || *c.Subtasks
}

// ModulesConfig is the global set of optional feature modules. A
// module that is off disappears from the rail and the dialogs, its
// instructions are not sent to agents and it starts no work; a project can
// turn any module on or off for itself.
type ModulesConfig struct {
	// Enabled lists the modules that are on. Nil (no [modules] section, as in
	// every config.toml written before modules existed) means all of them, so
	// an upgrade changes nothing; a new install's file lists every module.
	Enabled *[]string `toml:"enabled"`
}

// Set returns the effective global module set.
func (c ModulesConfig) Set() modules.Set {
	if c.Enabled == nil {
		return modules.All()
	}
	return modules.NewSet(*c.Enabled)
}

// Keys lists the modules that are on, in catalogue order.
func (c ModulesConfig) Keys() []string { return c.Set().Keys() }

type UIConfig struct {
	ConcurrencyWarning int `toml:"concurrency_warning"`
	// Notifications enables native desktop notifications through herdr when a
	// task needs input or fails. [notifications.desktop] routes them.
	Notifications bool `toml:"notifications"`
}

// QueueConfig bounds how many agent runs may be live at once. Both limits are
// hard: manual starts are refused (409) rather than bypassing them.
type QueueConfig struct {
	MaxConcurrent int `toml:"max_concurrent"`
	MaxPerRepo    int `toml:"max_per_repo"`
	// HoldAboveMemoryPressure holds the starts of queued tasks on a machine
	// (this server or each runner, by its own /proc/pressure/memory some
	// avg10) while the share of time some process there waits for memory is
	// above this many percent. 0, the default, never holds. A manual start is
	// not held.
	HoldAboveMemoryPressure int `toml:"hold_above_memory_pressure"`
}

// GitConfig controls the optional per-task git worktree isolation.
type GitConfig struct {
	// Worktrees enables an isolated worktree for each task in a git checkout.
	// It is on by default; a task may still decline one.
	Worktrees bool `toml:"worktrees"`
	// WorktreeRoot is where task worktrees are created. It defaults to
	// <data dir>/worktrees.
	WorktreeRoot string `toml:"worktree_root"`
	// ProjectsRoot is the folder New project › Clone a repository puts a
	// clone in unless another is chosen; it is created on the first clone.
	// Empty is the server user's home folder.
	ProjectsRoot string `toml:"projects_root"`
}

// WebhookEvents are what an outbound webhook may deliver: four task
// transitions, one schedule condition, the pause and spend alerts, and a
// bake-off that is ready to compare.
const (
	WebhookEventNeedsInput = "needs_input"
	// WebhookEventReview is a settled turn: the agent finished and a human
	// is needed to reply, check the work or mark it done.
	WebhookEventReview = "review"
	WebhookEventDone   = "done"
	WebhookEventFailed = "failed"
	// WebhookEventScheduleBlocked is a schedule that skipped
	// schedule_blocked_after occurrences in a row because its previous task
	// is still live. It is sent once per blocking task.
	WebhookEventScheduleBlocked = "schedule_blocked"
	// WebhookEventPause is a pause, a resume or a stop-all, of the whole
	// instance or one project.
	WebhookEventPause = "pause"
	// WebhookEventSpendAlert is a spend limit's early warning, a limit
	// reached, or a task paused or stopped at its task limit. Each is sent
	// once per limit and period.
	WebhookEventSpendAlert = "spend_alert"
	// WebhookEventBakeOffReady is a bake-off whose contenders have all left
	// the active states: a human can compare them. It is sent once per
	// bake-off.
	WebhookEventBakeOffReady = "bake_off_ready"
	// WebhookEventAgentSchedule is a scheduled question of a private Agent
	// thread that was answered, failed or was skipped. It never names the
	// thread or the question, and holds the answer only when its owner
	// chose so.
	WebhookEventAgentSchedule = "agent_schedule"
	// WebhookEventAgentWaiting is a private Agent thread that went on by
	// itself and now waits for its owner: for a change they have to approve,
	// or because it may not go on without a message. It names no thread, task
	// or project.
	WebhookEventAgentWaiting = "agent_waiting"
)

// DefaultScheduleBlockedAfter is how many consecutive skips behind one live
// task raise the schedule_blocked notification.
const DefaultScheduleBlockedAfter = 2

// WebhookFormats are the supported outbound payload shapes. Every format
// but email is an HTTP POST; email is sent over SMTP to the destination's
// smtp:// or smtps:// URL. A push device's deliveries use the internal
// format "webpush", which no destination can name.
const (
	WebhookFormatSlack   = "slack"
	WebhookFormatGeneric = "generic"
	WebhookFormatDiscord = "discord"
	WebhookFormatTeams   = "teams"
	WebhookFormatNtfy    = "ntfy"
	WebhookFormatEmail   = "email"
)

// WebhookFormatNames returns the destination formats in display order.
func WebhookFormatNames() []string {
	return []string{
		WebhookFormatSlack, WebhookFormatGeneric, WebhookFormatDiscord,
		WebhookFormatTeams, WebhookFormatNtfy, WebhookFormatEmail,
	}
}

// WebhookEventNames returns the allowed event set in stable order.
func WebhookEventNames() []string {
	return []string{
		WebhookEventNeedsInput, WebhookEventReview, WebhookEventDone, WebhookEventFailed,
		WebhookEventScheduleBlocked, WebhookEventPause, WebhookEventSpendAlert,
		WebhookEventBakeOffReady,
		WebhookEventAgentSchedule, WebhookEventAgentWaiting,
	}
}

// LegacyWebhookName is the name of the implicit destination built from the
// single [notifications] webhook_url, so configs written before
// [[notifications.webhooks]] existed keep delivering unchanged.
const LegacyWebhookName = "default"

// webhookNamePattern keeps destination names short, lower-case slugs: they
// appear in the delivery log, in query strings and in the settings page.
var webhookNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// NotificationsConfig controls optional outbound task notifications. The
// herdr desktop notification flag stays in [ui] for compatibility.
type NotificationsConfig struct {
	// WebhookURL is the legacy single destination, delivered as the
	// destination named "default". Empty means no legacy destination.
	WebhookURL string `toml:"webhook_url"`
	// WebhookEvents selects which transitions the legacy destination gets.
	WebhookEvents []string `toml:"webhook_events"`
	// WebhookFormat is "slack" (Slack incoming webhook) or "generic" JSON.
	WebhookFormat string `toml:"webhook_format"`
	// Webhooks are named destinations ([[notifications.webhooks]]), each
	// with its own URL, payload format and event list.
	Webhooks []WebhookDestination `toml:"webhooks"`
	// ScheduleBlockedAfter is how many due occurrences in a row a schedule
	// may skip behind the same live task before the schedule_blocked
	// notification goes out (desktop and webhook), once per blocking task.
	// 0 turns the notification off; the skips are still recorded.
	ScheduleBlockedAfter int `toml:"schedule_blocked_after"`
	// PublicURL is the origin links in outbound messages point at, such as
	// the tailnet name a phone opens Delta Agent under. Empty means
	// http://<server.addr>, which only works on this machine.
	PublicURL string `toml:"public_url"`
	// QuietHours hold webhook and push notifications back; what was held
	// goes out as one digest per channel when the quiet time ends.
	QuietHours QuietHours `toml:"quiet_hours"`
	// AgentWaitingEveryReason sends agent_waiting for every reason an Agent
	// thread needs its person, not only when it went on by itself.
	AgentWaitingEveryReason bool `toml:"agent_waiting_every_reason"`
	// Desktop routes the herdr popup and the in-tab browser notification:
	// which projects, and whether quiet hours silence them.
	Desktop DesktopRouting `toml:"desktop"`

	// defaultRouting is the legacy webhook_url destination's projects,
	// digest and quiet-hours choice. config.toml has no keys for them (move
	// the destination to [[notifications.webhooks]] for that); only a
	// settings-page override sets them.
	defaultRouting webhookRouting
}

// webhookRouting is the routing of the legacy "default" destination beyond
// its events.
type webhookRouting struct {
	Projects         []string
	Digest           string
	IgnoreQuietHours bool
}

// WebhookDestination is one outbound endpoint. It is a plain value with no
// behaviour tied to the TOML file, so a DB-backed settings layer can hold the
// same shape. The URL is a secret in practice (a Slack incoming-webhook path
// is the credential): it is never logged, stored with a delivery or returned
// by the API. Deliveries reference the destination by Name.
type WebhookDestination struct {
	Name   string   `toml:"name"`
	URL    string   `toml:"url"`
	Format string   `toml:"format"`
	Events []string `toml:"events"`
	// Projects limits the destination to the events of these project ids.
	// Empty means every project. An instance-wide event (a global pause)
	// reaches every destination that wants the event.
	Projects []string `toml:"projects"`
	// Digest batches the destination's notifications into one message per
	// interval ("15m", "1h", up to "24h"), counted from the first one held.
	// Empty sends each one at once.
	Digest string `toml:"digest"`
	// IgnoreQuietHours sends during quiet hours too.
	IgnoreQuietHours bool `toml:"ignore_quiet_hours"`
	// Legacy marks the destination built from webhook_url.
	Legacy bool `toml:"-"`
}

// WantsProject reports whether the destination gets events of projectID. An
// event of no project (a global pause, an unfiled task) reaches every
// destination; a destination limited to projects skips unfiled tasks' events.
func (d WebhookDestination) WantsProject(projectID string, instanceWide bool) bool {
	return ProjectsInclude(d.Projects, projectID, instanceWide)
}

// ProjectsInclude is the project filter of a destination or a push device:
// an empty list includes everything; an instance-wide event is always
// included; otherwise projectID must be listed.
func ProjectsInclude(projects []string, projectID string, instanceWide bool) bool {
	if len(projects) == 0 || instanceWide {
		return true
	}
	return projectID != "" && slices.Contains(projects, projectID)
}

// DigestInterval is the destination's digest interval; 0 sends at once.
func (d WebhookDestination) DigestInterval() time.Duration {
	return DigestInterval(d.Digest)
}

// Wants reports whether this destination should receive the transition. An
// empty event list means the documented defaults, which keeps a manually
// constructed Config (tests, embedders) consistent with a loaded file.
func (d WebhookDestination) Wants(event string) bool {
	if strings.TrimSpace(d.URL) == "" {
		return false
	}
	event = strings.ToLower(strings.TrimSpace(event))
	events := d.Events
	if len(events) == 0 {
		events = WebhookEventNames()
	}
	for _, want := range events {
		if strings.ToLower(strings.TrimSpace(want)) == event {
			return true
		}
	}
	return false
}

// WebhookEnabled reports whether the legacy webhook_url is configured. It
// backs settings.webhook_enabled; AnyWebhook covers every destination.
func (n NotificationsConfig) WebhookEnabled() bool {
	return strings.TrimSpace(n.WebhookURL) != ""
}

// AnyWebhook reports whether at least one destination is configured.
func (n NotificationsConfig) AnyWebhook() bool {
	return len(n.WebhookDestinations()) > 0
}

// WebhookDestinations returns every configured destination: the legacy
// webhook_url first (named "default"), then [[notifications.webhooks]] in
// file order. Entries without a URL are skipped.
func (n NotificationsConfig) WebhookDestinations() []WebhookDestination {
	out := make([]WebhookDestination, 0, len(n.Webhooks)+1)
	if n.WebhookEnabled() {
		out = append(out, WebhookDestination{
			Name:             LegacyWebhookName,
			URL:              strings.TrimSpace(n.WebhookURL),
			Format:           n.WebhookFormat,
			Events:           append([]string(nil), n.WebhookEvents...),
			Projects:         append([]string(nil), n.defaultRouting.Projects...),
			Digest:           n.defaultRouting.Digest,
			IgnoreQuietHours: n.defaultRouting.IgnoreQuietHours,
			Legacy:           true,
		})
	}
	for _, d := range n.Webhooks {
		if strings.TrimSpace(d.URL) == "" {
			continue
		}
		d.Events = append([]string(nil), d.Events...)
		d.Projects = append([]string(nil), d.Projects...)
		out = append(out, d)
	}
	return out
}

// WebhookDestination returns the destination with the given name.
func (n NotificationsConfig) WebhookDestination(name string) (WebhookDestination, bool) {
	name = strings.TrimSpace(name)
	for _, d := range n.WebhookDestinations() {
		if d.Name == name {
			return d, true
		}
	}
	return WebhookDestination{}, false
}

// WantsWebhookEvent reports whether the legacy webhook_url destination should
// receive the transition.
func (n NotificationsConfig) WantsWebhookEvent(event string) bool {
	if !n.WebhookEnabled() {
		return false
	}
	return WebhookDestination{URL: n.WebhookURL, Events: n.WebhookEvents}.Wants(event)
}

// Defaults returns a fully-populated configuration. Its backend is the one a
// config.toml without [runtime] means; Load gives a new install FreshBackend.
// Its [agents] allowed lists every built-in platform, so a Config built in
// code can start any of them; Load starts from an empty list instead, because
// a platform is used only once config.toml or the settings page adds it.
func Defaults() Config {
	return Config{
		Server:  ServerConfig{Addr: "127.0.0.1:8789"},
		Runtime: RuntimeConfig{Backend: BackendHerdr},
		Herdr: HerdrConfig{
			Session:   current,
			Binary:    "herdr",
			AutoStart: true,
			Protocol:  22,
		},
		Agents: AgentsConfig{
			Default:   "claude",
			Allowed:   []string{"claude", "codex", "opencode"},
			Learnings: boolPtr(true),
			Subtasks:  boolPtr(true),
		},
		UI:    UIConfig{ConcurrencyWarning: 2, Notifications: true},
		Queue: QueueConfig{MaxConcurrent: 4, MaxPerRepo: 2},
		TaskScope: TaskScopeConfig{
			Enabled:        boolPtr(true),
			MemoryHigh:     "4G",
			MemoryMax:      "6G",
			MemorySwapMax:  "1G",
			OOMScoreAdjust: 500,
			Slice:          "deltaagent-tasks.slice",
		},
		Git:  GitConfig{Worktrees: true},
		Logs: LogsConfig{Format: "text"},
		Storage: StorageConfig{
			RetentionDays: 0,
			BackupTime:    DefaultBackupTime,
			DailyBackups:  DefaultDailyBackups,
			WeeklyBackups: DefaultWeeklyBackups,
		},
		Notifications: NotificationsConfig{
			WebhookURL:           "",
			WebhookEvents:        WebhookEventNames(),
			WebhookFormat:        WebhookFormatSlack,
			ScheduleBlockedAfter: DefaultScheduleBlockedAfter,
			QuietHours:           DefaultQuietHours(),
			Desktop:              DefaultDesktopRouting(),
		},
		Pricing: PricingConfig{Refresh: boolPtr(true), URL: DefaultPricingURL},
		Updates: UpdatesConfig{Check: false, URL: updates.DefaultManifestURL()},
		Auth: AuthConfig{Require: RequireAny, OIDC: OIDCConfig{
			Scopes: DefaultOIDCScopes(), GroupsClaim: "groups",
			Accounts: OIDCAccountsLink, DefaultRole: "viewer",
		}},
		Support: SupportConfig{IssueURL: DefaultIssueURL()},
	}
}

// boolPtr returns the address of v for tri-state TOML fields whose default is
// true but which must still be settable to false.
func boolPtr(v bool) *bool { return &v }

// builtinAgentKinds are the kinds with a platform descriptor. A custom agent
// may not reuse one: its label/resume/approval behavior is already defined.
var builtinAgentKinds = map[string]bool{
	"claude":   true,
	"codex":    true,
	"opencode": true,
	"agy":      true,
}

// BuiltinAgentKinds are the agent platforms Delta Agent has a descriptor for, in
// the order the settings page offers them.
func BuiltinAgentKinds() []string {
	return []string{"claude", "codex", "opencode", "agy"}
}

// cleanAgentKinds trims an [agents] allowed list and drops empty and repeated
// kinds. It never returns nil, so an empty list reads as "none configured".
func cleanAgentKinds(kinds []string) []string {
	out := make([]string, 0, len(kinds))
	seen := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		kind = strings.TrimSpace(kind)
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, kind)
	}
	return out
}

// customKindRE mirrors herdr's agent-name rule: a custom kind is also used as
// an agent name prefix.
var customKindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// NormalizeLogFormat validates and canonicalizes [logs] format / --log-format.
func NormalizeLogFormat(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "text":
		return "text", nil
	case "json":
		return "json", nil
	default:
		return "", fmt.Errorf("log format must be \"text\" or \"json\", got %q", s)
	}
}

// Load reads path, applies defaults for missing values, and validates.
// A missing file yields defaults and is not an error; it is created on first
// load so the user has something to edit.
func Load(path string) (Config, error) { return load(path, true) }

// LoadReadOnly is Load without creating a missing file (or its directory).
// The defaults and validation are the same; a missing config.toml is not
// written.
func LoadReadOnly(path string) (Config, error) { return load(path, false) }

func load(path string, create bool) (Config, error) {
	return loadWithAnnotations(path, create, true)
}

func loadWithAnnotations(path string, create bool, annotate bool) (Config, error) {
	def := Defaults()
	// No agent platform is used until the file or the settings page adds
	// one, so a missing [agents] allowed means none, not every built-in.
	def.Agents.Allowed = nil
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return def, err
		}
		path = p
	}
	path = Expand(path)
	if _, err := existing(path); err != nil {
		return def, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		def.Runtime.Backend = FreshBackend()
		def.Server.Auth = AuthOn
		resolved := def
		present, err := resolveStorage(&resolved)
		if err != nil {
			return def, err
		}
		key, err := existing(filepath.Join(resolved.Storage.DataDir, "secrets.key"))
		if err != nil {
			return def, err
		}
		if present || key {
			return def, fmt.Errorf("stored data exists without its configuration. Restore config.toml before starting or %s", selectConfig)
		}
		if create {
			if err := writeDefault(path, def); err != nil {
				return def, err
			}
		}
		return finalize(resolved)
	}
	if err != nil {
		return def, fmt.Errorf("config: read %s: %w", path, err)
	}
	meta, err := toml.Decode(string(raw), &def)
	if err != nil {
		err = fmt.Errorf("config: parse %s: %w", path, err)
		if annotate {
			err = annotateError(raw, path, err)
		}
		return def, err
	}
	session := def.Herdr.Session
	if _, err := resolveStorage(&def); err != nil {
		return def, err
	}
	if meta.IsDefined("herdr", "session") && session != "" {
		def.Herdr.Session = session
	}
	cfg, err := finalize(def)
	if err != nil && annotate {
		err = annotateError(raw, path, err)
	}
	return cfg, err
}

func writeDefault(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(renderDefaultFile(c))
	return errors.Join(err, f.Close())
}

func finalize(c Config) (Config, error) {
	if c.Server.Addr == "" {
		c.Server.Addr = "127.0.0.1:8789"
	}
	// Whitespace-only tokens would enable auth with an unusable secret; treat
	// them as disabled. Real tokens are compared verbatim.
	if strings.TrimSpace(c.Server.Token) == "" {
		c.Server.Token = ""
	}
	c.Server.TokenSHA256 = strings.ToLower(strings.TrimSpace(c.Server.TokenSHA256))
	if c.Server.TokenSHA256 != "" {
		if c.Server.Token != "" {
			return c, errors.New("server: set token or token_sha256, not both")
		}
		if sum, err := hex.DecodeString(c.Server.TokenSHA256); err != nil || len(sum) != sha256.Size {
			return c, errors.New("server: token_sha256 must be 64 hex characters (the SHA-256 of the token)")
		}
	}
	c.Server.Auth = strings.ToLower(strings.TrimSpace(c.Server.Auth))
	switch c.Server.Auth {
	case "", AuthOn:
	case AuthOff:
		c.Server.Token, c.Server.TokenSHA256 = "", ""
	default:
		return c, fmt.Errorf("server: auth %q is neither %q nor %q", c.Server.Auth, AuthOn, AuthOff)
	}
	origins := make([]string, 0, len(c.Server.AllowedOrigins))
	for _, origin := range c.Server.AllowedOrigins {
		if origin = strings.TrimSpace(origin); origin != "" {
			origins = append(origins, origin)
		}
	}
	c.Server.AllowedOrigins = origins
	hosts := make([]string, 0, len(c.Server.AllowedHosts))
	for _, host := range c.Server.AllowedHosts {
		if host = strings.TrimSpace(host); host != "" {
			hosts = append(hosts, host)
		}
	}
	c.Server.AllowedHosts = hosts
	if c.Herdr.Session == "" {
		c.Herdr.Session = current
	}
	if c.Herdr.Binary == "" {
		c.Herdr.Binary = "herdr"
	}
	if c.Herdr.Protocol == 0 {
		c.Herdr.Protocol = 22
	}
	c.Herdr.Remote = strings.TrimSpace(c.Herdr.Remote)
	if c.Herdr.Remote != "" {
		// The target becomes an argv element, not a shell string, but a leading
		// dash would still be parsed as a flag by herdr.
		if strings.HasPrefix(c.Herdr.Remote, "-") || strings.ContainsAny(c.Herdr.Remote, " \t\r\n\x00") {
			return c, fmt.Errorf("config: herdr.remote %q is not a valid target", c.Herdr.Remote)
		}
	}
	if c.Agents.Default == "" {
		c.Agents.Default = "claude"
	}
	c.Agents.Allowed = cleanAgentKinds(c.Agents.Allowed)
	other, err := validateOtherModels(c.Agents.OtherModels)
	if err != nil {
		return c, err
	}
	c.Agents.OtherModels = other
	if n := c.Agents.AutocompactTokens; n != 0 && !ValidAutocompact(n) {
		return c, fmt.Errorf("config: agents.autocompact_tokens %d is out of range: %d to %d (0 or unset: %d); no task's context may reach %d",
			n, MinAutocompactTokens, MaxAutocompactTokens, DefaultAutocompactTokens, MaxAutocompactTokens)
	}
	if err := validateCustomAgents(&c); err != nil {
		return c, err
	}
	if c.Modules.Enabled != nil {
		keys, err := validateModules(*c.Modules.Enabled)
		if err != nil {
			return c, err
		}
		c.Modules.Enabled = &keys
	}
	format, err := NormalizeLogFormat(c.Logs.Format)
	if err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	c.Logs.Format = format
	if err := validateRetentionDays(c.Storage.RetentionDays); err != nil {
		return c, err
	}
	if err := validateTrimToolOutputDays(c.Storage.TrimToolOutputDays); err != nil {
		return c, err
	}
	if c.UI.ConcurrencyWarning <= 0 {
		c.UI.ConcurrencyWarning = 2
	}
	// Zero means "unset" so an existing config without a [queue] section keeps
	// working. A negative limit is a real configuration error.
	if c.Queue.MaxConcurrent != 0 {
		if err := validateQueueLimit("max_concurrent", c.Queue.MaxConcurrent); err != nil {
			return c, err
		}
	}
	if c.Queue.MaxPerRepo != 0 {
		if err := validateQueueLimit("max_per_repo", c.Queue.MaxPerRepo); err != nil {
			return c, err
		}
	}
	if c.Queue.MaxConcurrent == 0 {
		c.Queue.MaxConcurrent = 4
	}
	if c.Queue.MaxPerRepo == 0 {
		c.Queue.MaxPerRepo = 2
	}
	if p := c.Queue.HoldAboveMemoryPressure; p < 0 || p > 100 {
		return c, fmt.Errorf("config: queue.hold_above_memory_pressure must be between 0 and 100 (percent; 0 = never hold)")
	}
	if err := finalizeTaskScope(&c.TaskScope); err != nil {
		return c, err
	}
	c.Storage.DataDir = strings.TrimSpace(c.Storage.DataDir)
	if c.Storage.DataDir == "" {
		d, err := DataDir()
		if err != nil {
			return c, err
		}
		c.Storage.DataDir = d
	}
	c.Storage.DataDir = Expand(c.Storage.DataDir)
	if err := finalizeAgentUser(&c.AgentUser, c.Storage.DataDir); err != nil {
		return c, err
	}
	if err := finalizeContainer(&c.Container, c.AgentUser, c.Storage.DataDir); err != nil {
		return c, err
	}
	if err := finalizeSandbox(&c.Sandbox); err != nil {
		return c, err
	}
	c.Connections.CatalogFile = strings.TrimSpace(c.Connections.CatalogFile)
	if c.Connections.CatalogFile != "" {
		c.Connections.CatalogFile = Expand(c.Connections.CatalogFile)
	}
	if c.Server.DB == "" {
		c.Server.DB = filepath.Join(c.Storage.DataDir, "delta-agent.db")
	}
	c.Server.DB = Expand(c.Server.DB)
	if c.Git.WorktreeRoot == "" {
		c.Git.WorktreeRoot = filepath.Join(c.Storage.DataDir, "worktrees")
	}
	c.Git.WorktreeRoot = Expand(c.Git.WorktreeRoot)
	if c.Git.ProjectsRoot = strings.TrimSpace(c.Git.ProjectsRoot); c.Git.ProjectsRoot != "" {
		c.Git.ProjectsRoot = Expand(c.Git.ProjectsRoot)
	}
	if c.Storage.BackupDir == "" {
		c.Storage.BackupDir = filepath.Join(c.Storage.DataDir, "backups")
	}
	c.Storage.BackupDir = Expand(c.Storage.BackupDir)
	if n := c.Storage.MigrationBackups; n != nil && *n < 0 {
		return c, fmt.Errorf("config: storage.migration_backups must be 0 or more, got %d", *n)
	}
	if n := c.Storage.ManualBackups; n != nil && *n < 0 {
		return c, fmt.Errorf("config: storage.manual_backups must be 0 or more, got %d", *n)
	}
	if backupTime, err := NormalizeBackupTime(c.Storage.BackupTime); err != nil {
		return c, fmt.Errorf("config: storage.backup_time: %w", err)
	} else {
		c.Storage.BackupTime = backupTime
	}
	if c.Storage.DailyBackups < 0 {
		return c, fmt.Errorf("config: storage.daily_backups must be 0 or more, got %d", c.Storage.DailyBackups)
	}
	if c.Storage.WeeklyBackups < 0 {
		return c, fmt.Errorf("config: storage.weekly_backups must be 0 or more, got %d", c.Storage.WeeklyBackups)
	}
	if err := finalizeServerAccess(&c.Server, c.Storage.DataDir); err != nil {
		return c, err
	}
	if err := finalizeRuntime(&c); err != nil {
		return c, err
	}
	if err := finalizeNotifications(&c); err != nil {
		return c, err
	}
	if err := finalizePricing(&c.Pricing, c.Storage.DataDir); err != nil {
		return c, err
	}
	if err := finalizeUpdates(&c.Updates); err != nil {
		return c, err
	}
	if err := finalizeAuth(&c.Auth); err != nil {
		return c, err
	}
	if err := finalizeSupport(&c.Support); err != nil {
		return c, err
	}
	if err := finalizeVoice(&c.Voice); err != nil {
		return c, err
	}
	return c, nil
}

// finalizeVoice checks [voice]. Audio may cross the network in the clear
// only to this machine: plain http is refused for any other host.
func finalizeVoice(v *VoiceConfig) error {
	v.TranscribeURL = strings.TrimSpace(v.TranscribeURL)
	v.Provider = strings.TrimSpace(v.Provider)
	v.Model = strings.TrimSpace(v.Model)
	v.Language = strings.ToLower(strings.TrimSpace(v.Language))
	v.APIKeyFile = strings.TrimSpace(v.APIKeyFile)
	if v.APIKeyFile != "" {
		v.APIKeyFile = Expand(v.APIKeyFile)
	}
	if len([]rune(v.Provider)) > MaxVoiceProvider || strings.ContainsAny(v.Provider, "\r\n") {
		return fmt.Errorf("config: voice.provider must be one line of at most %d characters", MaxVoiceProvider)
	}
	if v.Language != "" && !isLanguageCode(v.Language) {
		return fmt.Errorf("config: voice.language %q must be a two- or three-letter ISO 639 code such as \"en\", or empty", v.Language)
	}
	if v.TranscribeURL == "" {
		return nil
	}
	u, err := url.Parse(v.TranscribeURL)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && IsLoopbackHost(u.Hostname()))) {
		return fmt.Errorf("config: voice.transcribe_url %q must be an https:// URL (http:// only for a loopback host) with no credentials, such as http://127.0.0.1:8178/v1/audio/transcriptions", v.TranscribeURL)
	}
	return nil
}

// isLanguageCode reports whether s is two or three lower-case letters.
func isLanguageCode(s string) bool {
	if len(s) < 2 || len(s) > 3 {
		return false
	}
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// IsLoopbackHost reports whether host (no port) is this machine: localhost
// or a loopback address. A name other than localhost is not resolved.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// finalizePricing fills the catalog URL and cache path and checks the URL.
// finalizeSupport checks [support]: an issue tracker people open in a
// browser.
func finalizeSupport(s *SupportConfig) error {
	s.IssueURL = strings.TrimSpace(s.IssueURL)
	if s.IssueURL == "" {
		return nil
	}
	u, err := url.Parse(s.IssueURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("config: support.issue_url %q must be an http(s) address, such as https://github.com/owner/repo/issues", s.IssueURL)
	}
	return nil
}

func finalizePricing(p *PricingConfig, dataDir string) error {
	p.URL = strings.TrimSpace(p.URL)
	if p.URL == "" {
		p.URL = DefaultPricingURL
	}
	u, err := url.Parse(p.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("config: pricing.url %q must be an http(s) URL", p.URL)
	}
	p.CachePath = strings.TrimSpace(p.CachePath)
	if p.CachePath == "" {
		p.CachePath = filepath.Join(dataDir, "pricing.json")
	}
	p.CachePath = Expand(p.CachePath)
	return nil
}

// finalizeUpdates fills the build's release manifest URL when [updates] url is
// empty and checks a configured URL. Empty stays empty for a build that named
// no releases (a development or source build): the update check is then
// unavailable rather than guessing a destination.
func finalizeUpdates(u *UpdatesConfig) error {
	u.URL = strings.TrimSpace(u.URL)
	if u.URL == "" {
		u.URL = updates.DefaultManifestURL()
	}
	if u.URL == "" {
		return nil
	}
	parsed, err := url.Parse(u.URL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("config: updates.url %q must be an http(s) URL", u.URL)
	}
	return nil
}

// maxHostSocketPath is the longest unix socket path the kernel accepts.
const maxHostSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// finalizeRuntime validates [runtime] and fills the direct host's socket
// path. It runs after the data directory is known.
func finalizeRuntime(c *Config) error {
	r := &c.Runtime
	r.Backend = strings.ToLower(strings.TrimSpace(r.Backend))
	switch r.Backend {
	case "":
		r.Backend = BackendHerdr
	case BackendHerdr, BackendDirect:
	default:
		return fmt.Errorf("config: runtime.backend %q must be %q or %q", r.Backend, BackendHerdr, BackendDirect)
	}
	r.HostSocket = strings.TrimSpace(r.HostSocket)
	if r.HostSocket == "" {
		r.HostSocket = filepath.Join(c.Storage.DataDir, "host.sock")
	}
	r.HostSocket = Expand(r.HostSocket)
	if r.Direct() && len(r.HostSocket) > maxHostSocketPath {
		return fmt.Errorf("config: runtime.host_socket %s is longer than %d bytes; set a shorter path", r.HostSocket, maxHostSocketPath)
	}
	// The bounds are termhost's MinRows, MaxRows, MinCols and MaxCols, which
	// pane.set_size enforces too; config cannot import termhost.
	if r.HostRows < 0 || r.HostCols < 0 || (r.HostRows > 0 && (r.HostRows < 10 || r.HostRows > 500)) ||
		(r.HostCols > 0 && (r.HostCols < 40 || r.HostCols > 1000)) {
		return fmt.Errorf("config: runtime.host_rows must be 10 to 500 and runtime.host_cols 40 to 1000")
	}
	return nil
}

// validateQueueLimit is the rule for a [queue] limit that is set: at least 1.
// The file may leave a limit at 0, which means the default; a runtime
// override always names a value.
func validateQueueLimit(field string, v int) error {
	if v < 1 {
		return fmt.Errorf("config: queue.%s must be >= 1", field)
	}
	return nil
}

// systemdSizeRE is the subset of systemd's size syntax the task scope accepts:
// a whole number of bytes with an optional K/M/G/T/P suffix. The limits are
// passed to systemd verbatim, so a value it cannot parse must be refused here
// rather than make every agent start fail.
var systemdSizeRE = regexp.MustCompile(`^[0-9]+[KMGTP]?$`)

// systemdSliceRE is the unit-name grammar for a slice: letters, digits and
// the unit-name punctuation, ending in .slice.
var systemdSliceRE = regexp.MustCompile(`^[A-Za-z0-9:_.-]+\.slice$`)

// finalizeTaskScope fills the defaults a partial [task_scope] section leaves
// and rejects values systemd-run would refuse at agent start.
func finalizeTaskScope(ts *TaskScopeConfig) error {
	ts.MemoryHigh = strings.TrimSpace(ts.MemoryHigh)
	ts.MemoryMax = strings.TrimSpace(ts.MemoryMax)
	ts.MemorySwapMax = strings.TrimSpace(ts.MemorySwapMax)
	ts.Slice = strings.TrimSpace(ts.Slice)
	ts.SliceMemoryHigh = strings.TrimSpace(ts.SliceMemoryHigh)
	if ts.MemoryHigh == "" {
		ts.MemoryHigh = "4G"
	}
	if ts.MemoryMax == "" {
		ts.MemoryMax = "6G"
	}
	if ts.MemorySwapMax == "" {
		ts.MemorySwapMax = "1G"
	}
	if ts.Slice == "" {
		ts.Slice = "deltaagent-tasks.slice"
	}
	for _, f := range []struct{ name, value string }{
		{"memory_high", ts.MemoryHigh},
		{"memory_max", ts.MemoryMax},
		{"memory_swap_max", ts.MemorySwapMax},
	} {
		if !systemdSizeRE.MatchString(f.value) {
			return fmt.Errorf("config: task_scope.%s %q is not a systemd size (e.g. \"4G\")", f.name, f.value)
		}
	}
	high, highOK := parseSystemdSize(ts.MemoryHigh)
	max, maxOK := parseSystemdSize(ts.MemoryMax)
	if highOK && maxOK && high > max {
		return fmt.Errorf("config: task_scope.memory_high %q is above memory_max %q", ts.MemoryHigh, ts.MemoryMax)
	}
	if !systemdSliceRE.MatchString(ts.Slice) || strings.Contains(ts.Slice, "..") {
		return fmt.Errorf("config: task_scope.slice %q is not a slice unit name (e.g. \"deltaagent-tasks.slice\")", ts.Slice)
	}
	if ts.OOMScoreAdjust < -1000 || ts.OOMScoreAdjust > 1000 {
		return fmt.Errorf("config: task_scope.oom_score_adjust must be between -1000 and 1000")
	}
	if v := ts.SliceMemoryHigh; v != "" && !systemdSizeRE.MatchString(v) && !slicePercentRE.MatchString(v) {
		return fmt.Errorf("config: task_scope.slice_memory_high %q is neither a systemd size (\"16G\") nor a share of memory from 1%% to 100%% (\"50%%\")", v)
	}
	return nil
}

// slicePercentRE is a share of the machine's memory for slice_memory_high:
// a whole percentage from 1 to 100.
var slicePercentRE = regexp.MustCompile(`^([1-9][0-9]?|100)%$`)

// SliceMemoryHighBytes is slice_memory_high in bytes on a machine with
// total bytes of memory: a size as it is, a share of total. ok is false
// when it is empty or names nothing.
func (c TaskScopeConfig) SliceMemoryHighBytes(total uint64) (n uint64, ok bool) {
	v := strings.TrimSpace(c.SliceMemoryHigh)
	if pct, found := strings.CutSuffix(v, "%"); found && slicePercentRE.MatchString(v) {
		p, err := strconv.ParseUint(pct, 10, 64)
		if err != nil || total == 0 {
			return 0, false
		}
		return total/100*p + total%100*p/100, true
	}
	n, ok = parseSystemdSize(v)
	return n, ok && n > 0
}

// finalizeAgentUser validates [agent_user] and fills its home view default.
func finalizeAgentUser(au *AgentUserConfig, dataDir string) error {
	au.Name = strings.TrimSpace(au.Name)
	au.HomeView = strings.TrimSpace(au.HomeView)
	if au.Name == "" {
		return nil
	}
	if !agentUserNameRE.MatchString(au.Name) || au.Name == "root" {
		return fmt.Errorf("config: agent_user.name %q is not a usable account name", au.Name)
	}
	if u, err := user.Current(); err == nil && u.Username == au.Name {
		return fmt.Errorf("config: agent_user.name %q is the server's own user; name a separate account", au.Name)
	}
	if au.HomeView == "" {
		au.HomeView = filepath.Join(dataDir, "agent-home")
	}
	au.HomeView = filepath.Clean(Expand(au.HomeView))
	return nil
}

// SizeBytes converts a validated systemd size ("4G") to bytes.
func SizeBytes(s string) (uint64, bool) { return parseSystemdSize(s) }

// parseSystemdSize converts a validated size to bytes. The bool is false for
// a value the regexp rejects, which finalizeTaskScope has already refused.
func parseSystemdSize(s string) (uint64, bool) {
	if !systemdSizeRE.MatchString(s) {
		return 0, false
	}
	mult := uint64(1)
	switch s[len(s)-1] {
	case 'K':
		mult = 1 << 10
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	case 'T':
		mult = 1 << 40
	case 'P':
		mult = 1 << 50
	}
	digits := s
	if mult != 1 {
		digits = s[:len(s)-1]
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	return n * mult, true
}

// validateRetentionDays is the rule for [storage] retention_days: 0 disables
// retention, a negative value is an error.
func validateRetentionDays(days int) error {
	if days < 0 {
		return errors.New("config: storage.retention_days must be >= 0")
	}
	return nil
}

// validateTrimToolOutputDays is the rule for [storage] trim_tool_output_days:
// 0 keeps all tool output, a negative value is an error.
func validateTrimToolOutputDays(days int) error {
	if days < 0 {
		return errors.New("config: storage.trim_tool_output_days must be >= 0")
	}
	return nil
}

// finalizeNotifications normalizes the webhook settings and validates every
// destination's URL, format and event names. An absent/empty event list keeps
// the documented defaults so an older config file behaves like a fresh
// install. Names must be unique across the legacy "default" destination and
// [[notifications.webhooks]].
func finalizeNotifications(c *Config) error {
	n := &c.Notifications
	if n.ScheduleBlockedAfter < 0 {
		return fmt.Errorf("config: notifications.schedule_blocked_after must be 0 (off) or more, got %d", n.ScheduleBlockedAfter)
	}
	n.WebhookURL = strings.TrimSpace(n.WebhookURL)
	format, err := NormalizeWebhookFormat(n.WebhookFormat)
	if err != nil {
		return fmt.Errorf("config: notifications.webhook_format: %w", err)
	}
	n.WebhookFormat = format
	if n.WebhookURL != "" {
		if err := ValidateDestinationURL(format, n.WebhookURL); err != nil {
			return fmt.Errorf("config: notifications.webhook_url: %w", err)
		}
	}
	if n.defaultRouting, err = normalizeRouting(n.defaultRouting); err != nil {
		return fmt.Errorf("config: notifications.webhooks (%s): %w", LegacyWebhookName, err)
	}
	if n.PublicURL, err = NormalizePublicURL(n.PublicURL); err != nil {
		return fmt.Errorf("config: notifications.public_url: %w", err)
	}
	if n.QuietHours, err = NormalizeQuietHours(n.QuietHours); err != nil {
		return fmt.Errorf("config: notifications.quiet_hours: %w", err)
	}
	if n.Desktop, err = NormalizeDesktopRouting(n.Desktop); err != nil {
		return fmt.Errorf("config: notifications.desktop: %w", err)
	}
	events, err := NormalizeWebhookEvents(n.WebhookEvents)
	if err != nil {
		return fmt.Errorf("config: notifications.webhook_events: %w", err)
	}
	n.WebhookEvents = events

	names := make(map[string]bool, len(n.Webhooks)+1)
	if n.WebhookURL != "" {
		names[LegacyWebhookName] = true
	}
	for i := range n.Webhooks {
		d := &n.Webhooks[i]
		field := fmt.Sprintf("config: notifications.webhooks[%d]", i)
		d.Name = strings.TrimSpace(d.Name)
		if d.Name == "" {
			return fmt.Errorf("%s: name is required", field)
		}
		if !webhookNamePattern.MatchString(d.Name) {
			return fmt.Errorf("%s: name %q must be a lower-case slug (a-z, 0-9, - and _, at most 40)", field, d.Name)
		}
		if names[d.Name] {
			if d.Name == LegacyWebhookName {
				return fmt.Errorf("%s: name %q is taken by notifications.webhook_url", field, d.Name)
			}
			return fmt.Errorf("%s: duplicate name %q", field, d.Name)
		}
		names[d.Name] = true
		d.URL = strings.TrimSpace(d.URL)
		if d.URL == "" {
			return fmt.Errorf("%s (%s): url is required", field, d.Name)
		}
		if d.Format, err = NormalizeWebhookFormat(d.Format); err != nil {
			return fmt.Errorf("%s (%s): format: %w", field, d.Name, err)
		}
		if err := ValidateDestinationURL(d.Format, d.URL); err != nil {
			return fmt.Errorf("%s (%s): url: %w", field, d.Name, err)
		}
		if d.Events, err = NormalizeWebhookEvents(d.Events); err != nil {
			return fmt.Errorf("%s (%s): events: %w", field, d.Name, err)
		}
		r, err := normalizeRouting(webhookRouting{Projects: d.Projects, Digest: d.Digest, IgnoreQuietHours: d.IgnoreQuietHours})
		if err != nil {
			return fmt.Errorf("%s (%s): %w", field, d.Name, err)
		}
		d.Projects, d.Digest = r.Projects, r.Digest
		d.Legacy = false
	}
	return nil
}

// ValidateWebhookURL checks that raw is an absolute http(s) URL with a host.
// Errors never echo the URL: its path and query are usually the secret.
func ValidateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return errors.New("not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("must use http or https (got scheme %q)", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("has no host")
	}
	return nil
}

// NormalizeWebhookFormat lower-cases a payload format; empty means slack.
func NormalizeWebhookFormat(raw string) (string, error) {
	format := strings.ToLower(strings.TrimSpace(raw))
	if format == "" {
		return WebhookFormatSlack, nil
	}
	if slices.Contains(WebhookFormatNames(), format) {
		return format, nil
	}
	return "", fmt.Errorf("%q must be one of %s", raw, strings.Join(WebhookFormatNames(), ", "))
}

// NormalizeWebhookEvents lower-cases, dedupes and checks an event list. An
// empty list means every event.
func NormalizeWebhookEvents(raw []string) ([]string, error) {
	allowed := make(map[string]bool, len(WebhookEventNames()))
	for _, name := range WebhookEventNames() {
		allowed[name] = true
	}
	events := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		event := strings.ToLower(strings.TrimSpace(item))
		if event == "" {
			continue
		}
		if !allowed[event] {
			return nil, fmt.Errorf("unknown event %q (allowed: %s)",
				item, strings.Join(WebhookEventNames(), ", "))
		}
		if seen[event] {
			continue
		}
		seen[event] = true
		events = append(events, event)
	}
	if len(events) == 0 {
		events = WebhookEventNames()
	}
	return events, nil
}

// RedactWebhookURL returns the scheme and host of a webhook URL, with "/…"
// standing in for any path or query. It is the only form of a destination URL
// the API returns and the only one that may appear in logs.
func RedactWebhookURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "…"
	}
	out := u.Scheme + "://" + u.Host
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		out += "/…"
	}
	return out
}

// validateCustomAgents normalizes and checks every [[agents.custom]] entry.
// Custom kinds may not shadow a built-in kind and must be unique.
func validateCustomAgents(c *Config) error {
	seen := make(map[string]bool, len(c.Agents.Custom))
	for i := range c.Agents.Custom {
		ca := &c.Agents.Custom[i]
		ca.Preset = strings.TrimSpace(ca.Preset)
		ca.AdapterFile = strings.TrimSpace(ca.AdapterFile)
		if ca.Preset != "" {
			preset, ok := agentadapter.Preset(ca.Preset)
			if !ok {
				return fmt.Errorf("config: agents.custom[%s]: unknown preset %q", strings.TrimSpace(ca.Kind), ca.Preset)
			}
			merged := agentadapter.MergeSpec(ca.rawAdapterSpec(), preset)
			ca.applyAdapterSpec(merged)
		}
		if ca.AdapterFile != "" {
			loaded, err := loadAdapterFile(Expand(ca.AdapterFile))
			if err != nil {
				return fmt.Errorf("config: agents.custom: %w", err)
			}
			merged := agentadapter.MergeSpec(ca.rawAdapterSpec(), loaded)
			ca.applyAdapterSpec(merged)
		}

		ca.Kind = strings.TrimSpace(ca.Kind)
		ca.Label = strings.TrimSpace(ca.Label)
		ca.Binary = strings.TrimSpace(ca.Binary)
		ca.Transcripts = strings.ToLower(strings.TrimSpace(ca.Transcripts))
		spec := ca.AdapterSpec()
		hasNative := spec.HasNativeTranscript()
		if ca.Transcripts == "" {
			if hasNative {
				ca.Transcripts = "native"
			} else {
				ca.Transcripts = "terminal"
			}
		}
		if ca.Label == "" {
			ca.Label = ca.Kind
		}
		if !customKindRE.MatchString(ca.Kind) {
			return fmt.Errorf("config: agents.custom: kind %q must match [a-z][a-z0-9_-]{0,31}", ca.Kind)
		}
		if builtinAgentKinds[ca.Kind] {
			return fmt.Errorf("config: agents.custom: kind %q is a built-in agent", ca.Kind)
		}
		if seen[ca.Kind] {
			return fmt.Errorf("config: agents.custom: duplicate kind %q", ca.Kind)
		}
		seen[ca.Kind] = true
		if ca.Binary == "" {
			return fmt.Errorf("config: agents.custom[%s]: binary is required", ca.Kind)
		}
		if err := spec.Validate(); err != nil {
			return fmt.Errorf("config: %w", err)
		}
		if ca.Transcripts != "terminal" && ca.Transcripts != "native" {
			return fmt.Errorf("config: agents.custom[%s]: transcripts must be %q or %q, got %q", ca.Kind, "terminal", "native", ca.Transcripts)
		}
		if spec.IsACP() && ca.Transcripts != "native" {
			return fmt.Errorf("config: agents.custom[%s]: transcripts must be \"native\" or unset with protocol = \"acp\": there is no terminal to read", ca.Kind)
		}
		if ca.Transcripts != "terminal" && !hasNative {
			return fmt.Errorf("config: agents.custom[%s]: transcripts must be \"terminal\" (no native parser for custom kinds)", ca.Kind)
		}
		// Args are passed verbatim to agent.start; capabilities are display
		// metadata and drop blanks.
		ca.Args = append([]string(nil), ca.Args...)
		ca.Capabilities = trimStrings(ca.Capabilities)
	}
	return nil
}

// rawAdapterSpec builds an un-normalized Spec so MergeSpec preserves unset
// fields (e.g. empty Protocol) when overlaying a preset or adapter_file.
func (ca CustomAgent) rawAdapterSpec() agentadapter.Spec {
	return agentadapter.Spec{
		Kind:         ca.Kind,
		Label:        ca.Label,
		Binary:       ca.Binary,
		Args:         ca.Args,
		Protocol:     ca.Protocol,
		Capabilities: ca.Capabilities,
		Launch: agentadapter.LaunchSpec{
			ResumeArgs:     ca.ResumeArgs,
			SessionIDFlag:  ca.SessionIDFlag,
			SessionIDFlags: ca.SessionIDFlags,
			ModelFlag:      ca.ModelFlag,
			EffortFlag:     ca.EffortFlag,
			Efforts:        ca.Efforts,
		},
		Transcript: ca.Transcript,
		Status:     ca.Status,
		Dialog:     ca.Dialog,
	}
}

func loadAdapterFile(path string) (agentadapter.Spec, error) {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return agentadapter.LoadJSONFile(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return agentadapter.Spec{}, fmt.Errorf("adapter_file %s: %w", path, err)
	}
	var spec agentadapter.Spec
	if err := toml.Unmarshal(data, &spec); err != nil {
		return agentadapter.Spec{}, fmt.Errorf("adapter_file %s: %w", path, err)
	}
	spec = spec.Normalize()
	if err := spec.Validate(); err != nil {
		return agentadapter.Spec{}, err
	}
	return spec, nil
}

func trimStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Expand resolves a leading ~ and makes the path absolute.
func Expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// AllowedAgent reports whether kind is permitted by configuration. Custom
// agents are always allowed: defining one is the opt-in.
func (c Config) AllowedAgent(kind string) bool {
	if _, ok := c.CustomAgent(kind); ok {
		return true
	}
	for _, a := range c.Agents.Allowed {
		if a == kind {
			return true
		}
	}
	return false
}

// OffersOtherModels reports whether kind may run and its model menu also
// offers another subscription's models.
func (c Config) OffersOtherModels(kind string) bool {
	return c.AllowedAgent(kind) && slices.Contains(c.Agents.OtherModels, kind)
}

// DefaultAgentKind is the kind a task gets when nothing names one: [agents]
// default when that kind is configured, otherwise the first configured kind.
// With no agent configured it is [agents] default, which task creation then
// refuses as not enabled.
func (c Config) DefaultAgentKind() string {
	if c.AllowedAgent(c.Agents.Default) {
		return c.Agents.Default
	}
	if kinds := c.AgentKinds(); len(kinds) > 0 {
		return kinds[0]
	}
	return c.Agents.Default
}

// CustomAgent returns the configured custom descriptor for kind.
func (c Config) CustomAgent(kind string) (CustomAgent, bool) {
	for _, ca := range c.Agents.Custom {
		if ca.Kind == kind {
			return ca, true
		}
	}
	return CustomAgent{}, false
}

// AgentKinds is the merged, de-duplicated agent list exposed by settings and
// Agents(): configured built-ins first, then custom kinds.
func (c Config) AgentKinds() []string {
	out := make([]string, 0, len(c.Agents.Allowed)+len(c.Agents.Custom))
	seen := make(map[string]bool, len(out))
	for _, kind := range c.Agents.Allowed {
		kind = strings.TrimSpace(kind)
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, kind)
	}
	for _, ca := range c.Agents.Custom {
		if ca.Kind == "" || seen[ca.Kind] {
			continue
		}
		seen[ca.Kind] = true
		out = append(out, ca.Kind)
	}
	return out
}

// EnsureDirs creates the data directory and the directory holding the DB.
func (c Config) EnsureDirs() error {
	dbDir := filepath.Dir(c.Server.DB)
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		return err
	}
	d := c.Storage.DataDir
	if d == "" {
		var err error
		if d, err = DataDir(); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	if err := SecureStateDir(d); err != nil {
		return err
	}
	// A database kept outside the data dir is tightened on its own; its
	// folder may be shared with anything, so it is not touched.
	for _, f := range []string{c.Server.DB, c.Server.DB + "-wal", c.Server.DB + "-shm"} {
		if err := tighten(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// SecureStateDir makes the state directory dir readable only by the server's
// user: the database, the secrets key, the log and every other entry directly
// in it. It never recurses, so the worktrees inside keep their own modes. A
// directory keeps a group execute bit: on a directory with an ACL that is the
// mask, which carries a separate agent user's traverse-only grant to its
// worktrees (the group itself has no entry). Files lose every group and other
// bit. An entry the server does not own is left alone.
func SecureStateDir(dir string) error {
	if err := tighten(dir); err != nil {
		return err
	}
	root, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !sameDevice(root, info) {
			continue
		}
		if err := tighten(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// tighten removes the group and other bits SecureStateDir does not allow.
func tighten(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !ownedByMe(info) {
		return nil
	}
	perm := info.Mode().Perm()
	var want os.FileMode
	switch {
	case info.IsDir():
		want = perm &^ 0o067
	case info.Mode().IsRegular():
		want = perm &^ 0o077
	default:
		return nil
	}
	if want == perm {
		return nil
	}
	return os.Chmod(path, want)
}
