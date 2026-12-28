package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
)

// tokenTestConfig points config and data at temporary folders.
func tokenTestConfig(t *testing.T, content string) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(secretbox.SetTestKDFIterations(1))
	path := filepath.Join(t.TempDir(), "config.toml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

var printedToken = regexp.MustCompile(`(?m)^  ([0-9a-f]{64})$`)

func tokenFrom(t *testing.T, out string) string {
	t.Helper()
	m := printedToken.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no token printed:\n%s", out)
	}
	return m[1]
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestTokenNewStoresOnlyTheHash(t *testing.T) {
	path := tokenTestConfig(t, "")
	var out bytes.Buffer
	if err := newToken(path, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	token := tokenFrom(t, out.String())
	if !strings.Contains(out.String(), "http://127.0.0.1:8789/#token="+token) {
		t.Errorf("no sign-in link:\n%s", out.String())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.TokenSHA256 != sha(token) || cfg.Server.Token != "" {
		t.Fatalf("server config %+v", cfg.Server)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), token) {
		t.Fatal("config.toml holds the token itself")
	}
	// --if-missing leaves a configured token alone.
	out.Reset()
	if err := newToken(path, true, nil, &out); err != nil {
		t.Fatal(err)
	}
	if again, _ := config.Load(path); again.Server.TokenSHA256 != sha(token) || printedToken.MatchString(out.String()) {
		t.Fatalf("--if-missing replaced the token:\n%s", out.String())
	}
}

func TestTokenNewLinksToPublicURLAndReplacesPlainToken(t *testing.T) {
	path := tokenTestConfig(t, "[server]\naddr = \"0.0.0.0:8789\"\ntoken = \"old-plain\"\npublic_url = \"https://p.example.com\"\n")
	var out bytes.Buffer
	if err := newToken(path, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	token := tokenFrom(t, out.String())
	if !strings.Contains(out.String(), "https://p.example.com/#token="+token) {
		t.Errorf("sign-in link does not use public_url:\n%s", out.String())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Token != "" || cfg.Server.TokenSHA256 != sha(token) {
		t.Fatalf("server config %+v", cfg.Server)
	}
}

func TestTokenNewRelocksTheSecretsKey(t *testing.T) {
	path := tokenTestConfig(t, "[server]\ntoken_sha256 = \""+sha("current")+"\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.Load(keyPath, "current")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("value")
	if err != nil {
		t.Fatal(err)
	}

	// Without the current token the key would be lost: refused, nothing
	// written.
	var out bytes.Buffer
	if err := newToken(path, false, nil, &out); err == nil || !strings.Contains(err.Error(), "--current-token-stdin") {
		t.Fatalf("err = %v", err)
	}
	if err := newToken(path, false, strings.NewReader("wrong\n"), &out); err == nil {
		t.Fatal("a wrong current token was accepted")
	}
	if again, _ := config.Load(path); again.Server.TokenSHA256 != sha("current") {
		t.Fatal("config changed after a refusal")
	}

	out.Reset()
	if err := newToken(path, false, strings.NewReader("current\n"), &out); err != nil {
		t.Fatal(err)
	}
	token := tokenFrom(t, out.String())
	reopened, err := secretbox.Load(keyPath, token)
	if err != nil {
		t.Fatalf("the new token does not open the key: %v", err)
	}
	if plain, err := reopened.Open(sealed); err != nil || plain != "value" {
		t.Fatalf("sealed value after relock: %q %v", plain, err)
	}
}

func TestConfigCommand(t *testing.T) {
	path := tokenTestConfig(t, "")
	var out bytes.Buffer
	if err := configCommand(path, "set", []string{"server.addr=0.0.0.0:8789", "server.public_url=https://p.example.com"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "will not start like this") {
		t.Errorf("no warning about the missing token:\n%s", out.String())
	}
	if err := configCommand(path, "set", []string{"server.addr"}, &out); err == nil {
		t.Fatal("a setting without = was accepted")
	}
	if err := configCommand(path, "unset", []string{"server.public_url"}, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "0.0.0.0:8789" || cfg.Server.PublicURL != "" {
		t.Fatalf("server config %+v", cfg.Server)
	}
	// A secret's value is not echoed back.
	out.Reset()
	if err := configCommand(path, "set", []string{"server.token_sha256=" + sha("x")}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), sha("x")) {
		t.Fatalf("value echoed: %s", out.String())
	}
}

// A plain key is locked with the new token at once, so a server still
// running on the old one cannot lock it with that.
func TestTokenNewLocksAPlainKey(t *testing.T) {
	path := tokenTestConfig(t, "[server]\ntoken_sha256 = \""+sha("current")+"\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.LoadOrCreate(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("value")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := newToken(path, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	token := tokenFrom(t, out.String())
	if state, _ := secretbox.Inspect(keyPath); state != secretbox.KeyLocked {
		t.Fatalf("key state = %s, want locked", state)
	}
	if _, err := secretbox.Load(keyPath, "current"); err == nil {
		t.Fatal("the old token opens the key")
	}
	reopened, err := secretbox.Load(keyPath, token)
	if err != nil {
		t.Fatalf("the new token does not open the key: %v", err)
	}
	if plain, err := reopened.Open(sealed); err != nil || plain != "value" {
		t.Fatalf("sealed value: %q %v", plain, err)
	}
}

// A key locked with admins' passwords or passkeys alone has no token to rewrap: the
// command sets token_sha256 and leaves the key as it is.
func TestTokenNewKeepsAPasswordsOnlyKey(t *testing.T) {
	path := tokenTestConfig(t, "")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretbox.LockWithSlot(keyPath, box, secretbox.Slot{ID: "usr_ada", Kind: secretbox.SlotPassword}, "ada-password"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(keyPath)
	var out bytes.Buffer
	if err := newToken(path, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "admins' passwords or passkeys alone") {
		t.Fatalf("output = %s", out.String())
	}
	if after, _ := os.ReadFile(keyPath); !bytes.Equal(before, after) {
		t.Fatal("the key file changed")
	}
	if again, _ := config.Load(path); again.Server.TokenSHA256 != sha(tokenFrom(t, out.String())) {
		t.Fatal("token_sha256 not set")
	}
}

func TestRelockRefusesAPasswordsOnlyKey(t *testing.T) {
	path := tokenTestConfig(t, "")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretbox.LockWithSlot(keyPath, box, secretbox.Slot{ID: "usr_ada", Kind: secretbox.SlotPassword}, "ada-password"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(keyPath)
	var out bytes.Buffer
	err = relockSecrets(cfg, strings.NewReader("old\nnew\n"), &out, "")
	if err == nil || !strings.Contains(err.Error(), "admins' passwords or passkeys alone") {
		t.Fatalf("err = %v", err)
	}
	if after, _ := os.ReadFile(keyPath); !bytes.Equal(before, after) {
		t.Fatal("the key file changed")
	}
}
