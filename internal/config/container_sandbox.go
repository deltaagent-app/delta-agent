package config

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/egress"
)

// The options of [container] that only a project's sandbox uses.

// ValidCPUs reports whether s is a number of CPUs above zero ("2", "1.5").
func ValidCPUs(s string) bool {
	return containerCPUsRE.MatchString(s) && strings.Trim(s, "0.") != ""
}

// finalizeContainerSandbox validates the sandbox's maximums and model addresses.
func finalizeContainerSandbox(c *ContainerConfig) error {
	c.MaxCPUs, c.MaxMemory = strings.TrimSpace(c.MaxCPUs), strings.TrimSpace(c.MaxMemory)
	if c.MaxCPUs != "" && !ValidCPUs(c.MaxCPUs) {
		return fmt.Errorf("config: container.max_cpus %q is not a positive number of CPUs", c.MaxCPUs)
	}
	if c.MaxMemory != "" {
		if n, ok := SizeBytes(c.MaxMemory); !ok || n == 0 {
			return fmt.Errorf("config: container.max_memory %q is not a size such as 8G", c.MaxMemory)
		}
	}
	var out []string
	for _, entry := range c.ModelAddresses {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		agent, rule, err := parseModelAddress(entry)
		if err != nil {
			return fmt.Errorf("config: container.model_addresses: %w", err)
		}
		if s := agent + "=" + rule.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	c.ModelAddresses = out
	return nil
}

// parseModelAddress reads "<agent>=<address>", the address a URL as the
// agent's own setting takes it or a host with its port.
func parseModelAddress(entry string) (agent string, rule egress.Rule, err error) {
	agent, address, ok := strings.Cut(entry, "=")
	agent, address = strings.TrimSpace(agent), strings.TrimSpace(address)
	if !ok || agent == "" || address == "" {
		return "", rule, fmt.Errorf("%q: write the agent and its address, such as claude=https://models.example.com", entry)
	}
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
			// Not the entry: a URL can hold a password.
			return "", rule, fmt.Errorf("the address of %q is not an http or https URL", agent)
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		address = host + ":" + port
	}
	if rule, err = egress.ParseRule(address); err != nil {
		return "", rule, err
	}
	if rule.Wildcard {
		return "", rule, fmt.Errorf("%q: name one host, not a wildcard", entry)
	}
	return agent, rule, nil
}

// ModelHosts are the addresses of [container] model_addresses for an agent,
// as the gateway's rules are written.
func (c ContainerConfig) ModelHosts(agent string) []string {
	var out []string
	for _, entry := range c.ModelAddresses {
		if a, host, ok := strings.Cut(entry, "="); ok && a == agent {
			out = append(out, host)
		}
	}
	return out
}

// MinSize is the smaller of two sizes as they are written, where "" is no
// limit.
func MinSize(a, b string) string {
	x, okA := SizeBytes(a)
	y, okB := SizeBytes(b)
	if !okB || okA && x <= y {
		return a
	}
	return b
}

// MinCPUs is MinSize for numbers of CPUs.
func MinCPUs(a, b string) string {
	x, errA := strconv.ParseFloat(a, 64)
	y, errB := strconv.ParseFloat(b, 64)
	if errB != nil || errA == nil && x <= y {
		return a
	}
	return b
}
