package egress

import (
	"strings"
	"testing"
)

func TestParseRule(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Rule
		str  string
	}{
		{"github.com", Rule{Host: "github.com"}, "github.com"},
		{" GitHub.COM. ", Rule{Host: "github.com"}, "github.com"},
		{"*.npmjs.org", Rule{Host: "npmjs.org", Wildcard: true}, "*.npmjs.org"},
		{"git.example.com:8443", Rule{Host: "git.example.com", Port: 8443}, "git.example.com:8443"},
		{"192.0.2.10", Rule{Host: "192.0.2.10"}, "192.0.2.10"},
		{"192.0.2.10:22", Rule{Host: "192.0.2.10", Port: 22}, "192.0.2.10:22"},
		{"2001:db8::1", Rule{Host: "2001:db8::1"}, "2001:db8::1"},
		{"[2001:DB8::1]:443", Rule{Host: "2001:db8::1", Port: 443}, "[2001:db8::1]:443"},
		{"::ffff:192.0.2.1", Rule{Host: "192.0.2.1"}, "192.0.2.1"},
	} {
		got, err := ParseRule(tc.in)
		if err != nil {
			t.Errorf("ParseRule(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want || got.String() != tc.str {
			t.Errorf("ParseRule(%q) = %+v (%s), want %+v (%s)", tc.in, got, got, tc.want, tc.str)
		}
	}
	for _, bad := range []string{
		"", "*", "*.com", "https://github.com", "github.com/org", "exa mple.com", "-bad.com",
		"host:0", "host:70000", "host:x", "[::1", "[::1]x", "fe80::1%eth0", "a..b", "*.*",
	} {
		if r, err := ParseRule(bad); err == nil {
			t.Errorf("ParseRule(%q) = %+v, want an error", bad, r)
		}
	}
	if _, err := ParseRule("https://github.com"); err == nil || !strings.Contains(err.Error(), "not a URL") {
		t.Errorf("a URL's error = %v, want it to say to write a host name", err)
	}
}

func TestPolicyAllows(t *testing.T) {
	rules, err := ParseRules([]string{"github.com", "*.githubusercontent.com", "git.example.com:8443", "192.0.2.10", "[2001:db8::1]:22"})
	if err != nil {
		t.Fatal(err)
	}
	p := NewPolicy(rules...)
	for _, tc := range []struct {
		host string
		port int
		want bool
	}{
		{"github.com", 443, true},
		{"GitHub.com.", 80, true},
		{"github.com", 22, false},
		{"api.github.com", 443, false},
		{"evilgithub.com", 443, false},
		{"raw.githubusercontent.com", 443, true},
		{"a.b.githubusercontent.com", 443, true},
		{"githubusercontent.com", 443, false},
		{"xgithubusercontent.com", 443, false},
		{"git.example.com", 8443, true},
		{"git.example.com", 443, false},
		{"192.0.2.10", 443, true},
		{"::ffff:192.0.2.10", 443, true},
		{"192.0.2.11", 443, false},
		{"[2001:db8::1]", 22, true},
		{"2001:db8::1", 443, false},
		{"", 443, false},
	} {
		if got := p.Allows(tc.host, tc.port); got != tc.want {
			t.Errorf("Allows(%q, %d) = %v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
	var none *Policy
	if none.Allows("github.com", 443) || (&Policy{}).Allows("github.com", 443) {
		t.Error("an empty policy allows a host")
	}
}

func TestAgentRules(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		rules := AgentRules(kind)
		if len(rules) == 0 {
			t.Errorf("%s has no built-in hosts", kind)
		}
		if len(rules) != len(AgentHosts(kind)) {
			t.Errorf("%s: %d rules for %d hosts", kind, len(rules), len(AgentHosts(kind)))
		}
	}
	if !NewPolicy(AgentRules("claude")...).Allows("api.anthropic.com", 443) {
		t.Error("claude's policy refuses its model API")
	}
	if NewPolicy(AgentRules("claude")...).Allows("api.openai.com", 443) {
		t.Error("claude's policy allows another agent's API")
	}
	if AgentRules("aider") != nil || AgentHosts("aider") != nil {
		t.Error("an unknown kind has built-in hosts")
	}
}

// An open policy allows every host; only a host and a port are needed.
func TestOpenPolicy(t *testing.T) {
	p := NewOpenPolicy()
	if !p.Allows("example.net", 8443) || p.Allows("", 443) || p.Allows("example.net", 0) {
		t.Error("the open policy is not open to hosts alone")
	}
}
