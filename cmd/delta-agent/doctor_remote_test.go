package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

// certPEM is a self-signed certificate for host that expires at notAfter,
// preceded by its key as autocert's cache stores it.
func certPEM(t *testing.T, host string, notAfter time.Time) []byte {
	t.Helper()
	return certPEMLife(t, host, notAfter.Add(-90*24*time.Hour), notAfter)
}

func certPEMLife(t *testing.T, host string, notBefore, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: notBefore, NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	out := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
}

func TestRemoteAccessCheck(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	acmeDir := filepath.Join(dir, "acme")
	if err := os.MkdirAll(acmeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acmeDir, "good.example.com"), certPEM(t, "good.example.com", now.Add(60*24*time.Hour)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acmeDir, "late.example.com+rsa"), certPEM(t, "late.example.com", now.Add(3*24*time.Hour)), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := write("valid.pem", certPEM(t, "p.example.com", now.Add(60*24*time.Hour)))
	expired := write("expired.pem", certPEM(t, "p.example.com", now.Add(-time.Hour)))
	other := write("other.pem", certPEM(t, "other.example.com", now.Add(60*24*time.Hour)))
	garbage := write("garbage.pem", []byte("nope"))
	// Let's Encrypt's six-day certificates: three days left is mid-life.
	short := write("short.pem", certPEMLife(t, "p.example.com", now.Add(-3*24*time.Hour), now.Add(3*24*time.Hour)))
	shortLate := write("short-late.pem", certPEMLife(t, "p.example.com", now.Add(-5*24*time.Hour-12*time.Hour), now.Add(12*time.Hour)))

	acme := func(host string) config.ServerConfig {
		return config.ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://" + host, TLS: config.TLSACME, ACMEDir: acmeDir}
	}
	files := func(cert string) config.ServerConfig {
		return config.ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://p.example.com", TLS: config.TLSFiles, TLSCert: cert}
	}
	cases := []struct {
		name   string
		srv    config.ServerConfig
		status health.Status
		want   string
	}{
		{"local", config.ServerConfig{Addr: "127.0.0.1:8789"}, health.OK, "this machine only"},
		{"plain LAN", config.ServerConfig{Addr: "0.0.0.0:8789", TokenSHA256: "x"}, health.Warn, "plain HTTP"},
		{"plain public url", config.ServerConfig{Addr: "0.0.0.0:8789", PublicURL: "http://box.lan:8789"}, health.Warn, "public_url is plain HTTP"},
		{"behind a proxy", config.ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://p.example.ts.net"}, health.OK, "through a proxy"},
		{"acme pending", acme("new.example.com"), health.Info, "no certificate for new.example.com yet"},
		{"acme valid", acme("good.example.com"), health.OK, "valid until 2027-02-10"},
		{"acme expiring", acme("late.example.com"), health.Warn, "expires 2026-12-15"},
		{"files valid", files(valid), health.OK, "HTTPS at https://p.example.com"},
		{"files expired", files(expired), health.Fail, "expires"},
		{"files short-lived mid-life", files(short), health.OK, "valid until 2026-12-15"},
		{"files short-lived late", files(shortLate), health.Warn, "expires 2026-12-13"},
		{"files other host", files(other), health.Warn, "does not name p.example.com"},
		{"files unreadable", files(garbage), health.Fail, "cannot be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := remoteAccessCheck(config.Config{Server: tc.srv}, now)
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.want) {
				t.Fatalf("remoteAccessCheck = %s %q", c.Status, c.Summary)
			}
			if (c.Status == health.Warn || c.Status == health.Fail) && c.Fix == nil {
				t.Fatalf("%s without a fix", c.Status)
			}
		})
	}
}

// The Tailscale operator check reads tailscale debug prefs from whatever
// tailscale is on PATH: here a script that prints canned prefs.
func TestTailscaleOperatorCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	me, err := user.Current()
	if err != nil {
		t.Skipf("no current user: %v", err)
	}
	// script is a tailscale that answers only debug prefs, with body.
	script := func(body string) string {
		return "#!/bin/sh\n[ \"$1 $2\" = \"debug prefs\" ] || exit 2\n" + body
	}
	prefs := func(op string) string {
		return "printf '%s\\n' '{\"ControlURL\": \"https://controlplane.tailscale.com\", \"OperatorUser\": \"" + op + "\", \"WantRunning\": true}'\n"
	}
	cases := []struct {
		name, script, agentUser string
		want                    string // empty: no check
		agents                  bool   // the explanation says agents run as the operator
		container               bool
	}{
		{name: "no tailscale"},
		{name: "tailscaled down", script: script("echo \"failed to connect to local tailscaled; it doesn't appear to be running\" >&2\nexit 1\n")},
		{name: "no operator", script: script("printf '%s\\n' '{\"WantRunning\": true}'\n")},
		{name: "unreadable prefs", script: script("echo nope\n")},
		{name: "another account", script: script(prefs("someone-else-entirely"))},
		{name: "another account beside an agent user", script: script(prefs("someone-else-entirely")), agentUser: "platform-agent"},
		{name: "Delta Agent's user", script: script(prefs(me.Username)), want: "Delta Agent's user " + me.Username + " is Tailscale's operator", agents: true},
		{name: "Delta Agent's user beside an agent user", script: script(prefs(me.Username)), agentUser: "platform-agent",
			want: "Delta Agent's user " + me.Username},
		{name: "Delta Agent's user beside containers", script: script(prefs(me.Username)), container: true,
			want: "Delta Agent's user " + me.Username},
		{name: "the agent user", script: script(prefs("platform-agent")), agentUser: "platform-agent",
			want: "the agent user platform-agent is Tailscale's operator", agents: true},
		{name: "a warning before the prefs", script: script("echo 'Warning: client version differs'\n" + prefs(me.Username)),
			want: "Delta Agent's user " + me.Username, agents: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(tc.script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)
			cfg := config.Config{AgentUser: config.AgentUserConfig{Name: tc.agentUser}, Container: config.ContainerConfig{Enabled: tc.container}}
			c, ok := tailscaleOperatorCheck(context.Background(), cfg)
			if tc.want == "" {
				if ok {
					t.Fatalf("tailscaleOperatorCheck = %+v, want none", c)
				}
				return
			}
			if !ok || c.Status != health.Warn || !strings.Contains(c.Summary, tc.want) {
				t.Fatalf("tailscaleOperatorCheck = %v %+v, want a warning %q", ok, c, tc.want)
			}
			if got := strings.Contains(c.Explain, "agents run as "); got != tc.agents {
				t.Fatalf("explain = %q, want agents named: %v", c.Explain, tc.agents)
			}
			if c.Group != health.GroupSecurity || c.TitleMsg == nil || c.SummaryMsg == nil || c.ExplainMsg == nil {
				t.Fatalf("check not worded for the panel: %+v", c)
			}
			if c.Fix == nil || c.Fix.Command != "sudo tailscale set --operator=" || !strings.Contains(c.Fix.Text, "tailscale serve with sudo") {
				t.Fatalf("fix = %+v", c.Fix)
			}
		})
	}
}

// Inside Delta Agent's own image there is no systemd: the check says the
// container's limits apply instead of asking for a user session.
func TestTaskScopeCheckInPlatformImage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("task scopes are Linux only")
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	cfg := config.Defaults()
	prev := inPlatformImage
	t.Cleanup(func() { inPlatformImage = prev })

	inPlatformImage = func() bool { return false }
	if c := taskScopeCheck(cfg); c.Status != health.Warn || !strings.Contains(c.Summary, "without memory limits") {
		t.Fatalf("on a host without systemd = %s %q", c.Status, c.Summary)
	}
	inPlatformImage = func() bool { return true }
	c := taskScopeCheck(cfg)
	if c.Status != health.Info || !strings.Contains(c.Summary, "container image") || c.Fix == nil || !strings.Contains(c.Fix.Text, "--memory") {
		t.Fatalf("in the image = %s %q %+v", c.Status, c.Summary, c.Fix)
	}
}
