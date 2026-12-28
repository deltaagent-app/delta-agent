package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerAuth(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	cases := []struct {
		name, body  string
		auth        string
		configured  bool
		needs       bool // an install that has run before
		needsIfNew  bool
		wantErrText string
	}{
		{name: "unset", body: "[server]\n", needsIfNew: true},
		{name: "on", body: "[server]\nauth = \"on\"\n", auth: AuthOn, needs: true, needsIfNew: true},
		{name: "on in capitals", body: "[server]\nauth = \" ON \"\n", auth: AuthOn, needs: true, needsIfNew: true},
		{name: "on with a hash", body: "[server]\nauth = \"on\"\ntoken_sha256 = \"" + hash + "\"\n", auth: AuthOn, configured: true},
		{name: "unset with a token", body: "[server]\ntoken = \"t\"\n", configured: true},
		{name: "off", body: "[server]\nauth = \"off\"\n", auth: AuthOff},
		{name: "off drops the token", body: "[server]\nauth = \"off\"\ntoken_sha256 = \"" + hash + "\"\n", auth: AuthOff},
		{name: "off drops a plain token", body: "[server]\nauth = \"off\"\ntoken = \"t\"\n", auth: AuthOff},
		{name: "anything else", body: "[server]\nauth = \"maybe\"\n", wantErrText: "auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadConfigBody(t, tc.body)
			if tc.wantErrText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrText) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := cfg.Server
			if s.Auth != tc.auth || s.AuthConfigured() != tc.configured || s.NeedsToken(false) != tc.needs || s.NeedsToken(true) != tc.needsIfNew {
				t.Fatalf("auth %q, configured %v, needs %v, needs when new %v", s.Auth, s.AuthConfigured(), s.NeedsToken(false), s.NeedsToken(true))
			}
		})
	}
}

func TestAuthOffStaysOnLoopback(t *testing.T) {
	for _, s := range []ServerConfig{
		{Auth: AuthOff, Addr: "0.0.0.0:8789"},
		{Auth: AuthOff, Addr: "127.0.0.1:8789", PublicURL: "https://p.example.com"},
	} {
		err := s.CheckExposure()
		if !errors.Is(err, ErrExposedWithoutAuth) || !strings.Contains(err.Error(), "delta-agent token new") {
			t.Errorf("%+v: err = %v", s, err)
		}
	}
	if err := (ServerConfig{Auth: AuthOff, Addr: "127.0.0.1:8789"}).CheckExposure(); err != nil {
		t.Errorf("off on loopback: %v", err)
	}
}

// A new config.toml asks for a sign-in and holds no token yet.
func TestNewConfigFileTurnsSignInOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for range 2 { // as written, then as read back
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Server.Auth != AuthOn || cfg.Server.AuthConfigured() || !cfg.Server.NeedsToken(false) {
			t.Fatalf("server = %+v", cfg.Server)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "auth = \"on\"") {
		t.Fatalf("config.toml: %v\n%s", err, raw)
	}
}
