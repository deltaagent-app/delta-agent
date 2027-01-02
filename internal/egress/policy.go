// Package egress is the gateway of a task container: an HTTP server that
// Delta Agent runs on a Unix socket mounted into the container, which a relay
// on the container's loopback reaches. It serves Delta Agent's API to the agent
// (the caller supplies that handler) and, on the allowlist network, is the
// container's only way out: an HTTP proxy that connects only to the hosts a
// Policy allows, and never to this machine's own addresses.
//
// The package knows nothing of containers or tasks; it is stdlib-only so the
// configuration can validate allowlist entries with it.
package egress

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Rule is one allowed destination: a host name, a wildcard for its
// subdomains, or an IP address, and a port.
type Rule struct {
	// Host is a lower-case host name without a trailing dot, or an IP
	// address in its canonical form.
	Host string
	// Wildcard matches every subdomain of Host (written "*.Host"), not Host
	// itself.
	Wildcard bool
	// Port is the one port allowed; 0 allows 80 and 443.
	Port int
}

// String is the rule as it is written in the configuration.
func (r Rule) String() string {
	host := r.Host
	if r.Wildcard {
		host = "*." + host
	}
	if r.Port == 0 {
		return host
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host + ":" + strconv.Itoa(r.Port)
}

// ParseRule reads one allowlist entry: "example.com", "*.example.com",
// "example.com:8443", "192.0.2.10" or "[2001:db8::1]:443". A host without a
// port allows 80 and 443.
func ParseRule(entry string) (Rule, error) {
	s := strings.ToLower(strings.TrimSpace(entry))
	if s == "" {
		return Rule{}, errors.New("empty entry")
	}
	if strings.Contains(s, "/") {
		return Rule{}, fmt.Errorf("%q: write a host name such as github.com, not a URL or path", entry)
	}
	if s == "*" || s == "*.*" {
		return Rule{}, fmt.Errorf("%q: an allowlist of every host is network = \"full\"", entry)
	}
	host, port := s, 0
	switch {
	case strings.HasPrefix(s, "["):
		end := strings.Index(s, "]")
		if end < 0 {
			return Rule{}, fmt.Errorf("%q: unclosed [", entry)
		}
		host = s[1:end]
		rest := s[end+1:]
		if rest != "" {
			p, ok := strings.CutPrefix(rest, ":")
			if !ok {
				return Rule{}, fmt.Errorf("%q: unexpected %q after the address", entry, rest)
			}
			n, err := parsePort(p)
			if err != nil {
				return Rule{}, fmt.Errorf("%q: %w", entry, err)
			}
			port = n
		}
	case strings.Count(s, ":") == 1:
		h, p, _ := strings.Cut(s, ":")
		n, err := parsePort(p)
		if err != nil {
			return Rule{}, fmt.Errorf("%q: %w", entry, err)
		}
		host, port = h, n
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return Rule{}, fmt.Errorf("%q: an address with a zone cannot be allowed", entry)
		}
		return Rule{Host: addr.Unmap().String(), Port: port}, nil
	}
	if strings.Contains(host, ":") {
		return Rule{}, fmt.Errorf("%q: not a host name or IP address", entry)
	}
	r := Rule{Port: port}
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		r.Wildcard = true
		host = rest
		if !strings.Contains(host, ".") {
			return Rule{}, fmt.Errorf("%q: a wildcard needs a domain with a dot, such as *.example.com", entry)
		}
	}
	host = strings.TrimSuffix(host, ".")
	if !validHostname(host) {
		return Rule{}, fmt.Errorf("%q: not a host name", entry)
	}
	r.Host = host
	return r, nil
}

// ParseRules reads every entry, failing on the first bad one.
func ParseRules(entries []string) ([]Rule, error) {
	out := make([]Rule, 0, len(entries))
	for _, e := range entries {
		r, err := ParseRule(e)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("port %q is not a number from 1 to 65535", s)
	}
	return n, nil
}

// validHostname reports a DNS name of letters, digits and hyphens in labels
// of at most 63 characters, at most 253 in all.
func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// Policy is the set of destinations a container may reach. The zero value
// allows nothing.
type Policy struct {
	rules []Rule
	// any allows every host on every port (NewOpenPolicy).
	any bool
	// sandbox sorts the addresses a name leads to (NewSandboxPolicy), and
	// listed are the rules a person wrote, which open more of them.
	sandbox bool
	listed  []Rule
	// opened are the hosts a person let through while the run was going
	// (Open), guarded by mu; true opens private addresses too.
	mu     sync.RWMutex
	opened map[hostPort]bool
	// Refusal is the reason a refused destination is answered with; empty
	// names the server's allowlist.
	Refusal string
}

// NewOpenPolicy allows every host on every port. The gateway still refuses
// the addresses it never connects to: this machine's own, link-local and
// multicast ones.
func NewOpenPolicy() *Policy { return &Policy{any: true} }

// NewPolicy allows every rule given, duplicates dropped.
func NewPolicy(rules ...Rule) *Policy {
	p := &Policy{}
	for _, r := range rules {
		if !slices.Contains(p.rules, r) {
			p.rules = append(p.rules, r)
		}
	}
	return p
}

// Rules are the policy's rules in the order given.
func (p *Policy) Rules() []Rule {
	if p == nil {
		return nil
	}
	return slices.Clone(p.rules)
}

// Allows reports whether host (a name or an IP address, any case, an IPv6
// address with or without brackets) may be reached on port.
func (p *Policy) Allows(host string, port int) bool {
	if p == nil {
		return false
	}
	host = normalizeHost(host)
	if host == "" {
		return false
	}
	if p.any {
		return port > 0 && port <= 65535
	}
	if slices.ContainsFunc(p.rules, func(r Rule) bool { return r.matches(host, port) }) {
		return true
	}
	open, _ := p.openedLater(host, port)
	return open
}

// normalizeHost lower-cases host, drops brackets and a trailing dot, and
// writes an IP address in canonical form.
func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return ""
		}
		return addr.Unmap().String()
	}
	return host
}

// agentHosts are the hosts each built-in agent needs on the allowlist
// network: its model API, and the sign-in and token refresh endpoints it
// calls while it runs. Hosts a project needs (git remotes, package
// registries) come from the configuration.
var agentHosts = map[string][]string{
	"claude": {
		"api.anthropic.com",
		"console.anthropic.com",
		"platform.claude.com",
		"claude.ai",
		// OpenCode Go's models, on the key Delta Agent holds.
		"opencode.ai",
	},
	"codex": {
		"api.openai.com",
		"chatgpt.com",
		"auth.openai.com",
		// OpenCode Go's models, on the key Delta Agent holds.
		"opencode.ai",
	},
	"opencode": {
		"opencode.ai",
		"*.opencode.ai",
		"models.dev",
		"api.anthropic.com",
		"console.anthropic.com",
		// Claude Agent runs the container's Claude Code, which signs in and
		// refreshes there as the claude kind does.
		"platform.claude.com",
		"claude.ai",
		"api.openai.com",
		"chatgpt.com",
		"auth.openai.com",
		"openrouter.ai",
		// Mistral's API, for a key Delta Agent holds or the runtime's own.
		"api.mistral.ai",
		// Google's Gemini API, for a key Delta Agent holds or the runtime's own.
		"generativelanguage.googleapis.com",
	},
	"agy": {
		// Google sign-in and token refresh.
		"accounts.google.com",
		"oauth2.googleapis.com",
		"auth.cloud.google",
		"sts.googleapis.com",
		// Antigravity's API and model endpoints, as its networking docs list.
		"antigravity.google",
		"businessaicode.googleapis.com",
		"businessaicode.us.rep.googleapis.com",
		"businessaicode.eu.rep.googleapis.com",
		"businessaicode.mtls.googleapis.com",
		"aiplatform.googleapis.com",
		"*.aiplatform.googleapis.com",
		"aiplatform.us.rep.googleapis.com",
		"aiplatform.eu.rep.googleapis.com",
		"aiplatform.mtls.googleapis.com",
		"discoveryengine.googleapis.com",
		"us-discoveryengine.googleapis.com",
		"eu-discoveryengine.googleapis.com",
		"discoveryengine.mtls.googleapis.com",
		"us-discoveryengine.mtls.googleapis.com",
		"cloudcode-pa.googleapis.com",
		"daily-cloudcode-pa.googleapis.com",
		"aicode.googleapis.com",
		"cloudresourcemanager.googleapis.com",
		"www.googleapis.com",
		"generativelanguage.googleapis.com",
		// Its auto-updater and downloads.
		"antigravity-cli-auto-updater-974169037036.us-central1.run.app",
		"storage.googleapis.com",
	},
}

// AgentHosts are the hosts agent kind reaches on the allowlist network
// without being listed; none for a kind Delta Agent does not know.
func AgentHosts(kind string) []string {
	return slices.Clone(agentHosts[kind])
}

// AgentRules are AgentHosts as rules.
func AgentRules(kind string) []Rule {
	var out []Rule
	for _, h := range agentHosts[kind] {
		r, err := ParseRule(h)
		if err != nil {
			panic("egress: bad built-in host " + h + ": " + err.Error())
		}
		out = append(out, r)
	}
	return out
}
