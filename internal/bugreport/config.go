package bugreport

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"

	"deltaagent.app/delta-agent/internal/config"
)

// Redacted stands in for a value the bundle leaves out.
const Redacted = "[redacted]"

// Config is the effective configuration as TOML, every value a stranger must
// not see replaced: secrets by name, addresses and identities by name (a list
// keeps its length, so "two allowed hosts" survives), and every other string
// through Text. Values that are Delta Agent's own public defaults stay.
func (r *Redactor) Config(cfg config.Config) (string, error) {
	var raw bytes.Buffer
	if err := toml.NewEncoder(&raw).Encode(cfg); err != nil {
		return "", fmt.Errorf("encode configuration: %w", err)
	}
	return r.ConfigTOML(raw.String())
}

// ConfigTOML redacts configuration TOML as Config does. It reads a file that
// does not load as Delta Agent's configuration too, so a bundle made because
// config.toml is broken still shows what it holds.
func (r *Redactor) ConfigTOML(text string) (string, error) {
	tree := map[string]any{}
	if _, err := toml.Decode(text, &tree); err != nil {
		return "", fmt.Errorf("read configuration: %w", err)
	}
	clean, _ := r.configValue("", tree).(map[string]any)
	var out bytes.Buffer
	enc := toml.NewEncoder(&out)
	enc.Indent = ""
	if err := enc.Encode(clean); err != nil {
		return "", fmt.Errorf("encode configuration: %w", err)
	}
	return out.String(), nil
}

// secretKey names a key whose value is a credential, whatever it looks like.
func secretKey(key string) bool {
	for _, word := range []string{"token", "secret", "password", "passwd", "credential", "api_key", "apikey", "cookie"} {
		if strings.Contains(key, word) {
			return true
		}
	}
	return false
}

// identityKeys name a person, an organisation or a machine elsewhere: the
// public address, the hosts and origins Delta Agent accepts, the identity
// provider, herdr's remote host, the hosts a container may reach.
var identityKeys = map[string]bool{
	"public_url": true, "url": true, "webhook_url": true, "remote": true,
	"allowed_hosts": true, "allowed_origins": true, "allow": true,
	"issuer": true, "client_id": true, "allowed_domains": true, "allowed_groups": true,
	"acme_email": true, "acme_ca": true, "email": true, "username": true, "user": true,
	"host": true, "hosts": true,
}

// publicDefaults are values Delta Agent ships with: keeping them says the
// setting was left alone.
var publicDefaults = map[string]bool{config.DefaultPricingURL: true, config.PublicIssueURL: true}

func (r *Redactor) configValue(key string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			out[k] = r.configValue(strings.ToLower(k), child)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(t))
		for i, child := range t {
			out[i], _ = r.configValue(key, child).(map[string]any)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = r.configValue(key, child)
		}
		return out
	case string:
		switch {
		case t == "" || publicDefaults[t]:
			return t
		case secretKey(key):
			return Redacted
		case identityKeys[key]:
			if scheme, _, ok := strings.Cut(t, "://"); ok && !strings.ContainsAny(scheme, "/@ ") {
				return RedactedURL(scheme)
			}
			return Redacted
		}
		return r.Text(t)
	}
	return v
}
