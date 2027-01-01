package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
)

// openCodeCredentialTimeout bounds one look at OpenCode's stored
// credentials.
const openCodeCredentialTimeout = 3 * time.Second

// OpenCodeCredentialStored reports whether OpenCode in homeDir (the
// process's own home, honouring XDG_DATA_HOME, when empty) stores a
// credential of its own for integration, such as "mistral". OpenCode 2.x
// keeps them in the credential table of its database, imported once from
// the legacy auth.json; a home whose OpenCode never started has only that
// file. It reads whether a row exists, never a credential's value. ok is
// false when it cannot tell: an unreadable database, or a table this
// OpenCode does not have.
//
// OpenCode uses a stored credential for a provider before the provider's
// environment variable or an apiKey in its config, even one marked inactive
// (verified against OpenCode 2.3.0), so a key Delta Agent hands a run through
// the environment does not apply while one is stored.
func OpenCodeCredentialStored(ctx context.Context, homeDir, integration string) (stored, ok bool) {
	integration = strings.TrimSpace(integration)
	if integration == "" {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, openCodeCredentialTimeout)
	defer cancel()
	path, err := DetectOpenCodeDB(homeDir, "", "")
	if err != nil {
		return legacyOpenCodeAuth(homeDir, integration)
	}
	db, err := openOpenCodeDB(ctx, path)
	if err != nil {
		return false, false
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM credential WHERE integration_id = ?`, integration).Scan(&n); err != nil {
		return false, false
	}
	return n > 0, true
}

// legacyOpenCodeAuth reads whether the auth.json of an OpenCode that has no
// database yet names integration. Only the keys are looked at.
func legacyOpenCodeAuth(homeDir, integration string) (stored, ok bool) {
	home, err := resolveHome(homeDir)
	if err != nil {
		return false, false
	}
	var candidates []string
	if strings.TrimSpace(homeDir) == "" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			candidates = append(candidates, filepath.Join(xdg, "opencode", "auth.json"))
		}
	}
	candidates = append(candidates, filepath.Join(home, ".local", "share", "opencode", "auth.json"))
	for _, path := range candidates {
		raw, err := homefs.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, false
		}
		_, found := doc[integration]
		return found, true
	}
	return false, true
}
