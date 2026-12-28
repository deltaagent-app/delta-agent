// Package i18ntest keeps the panel's catalogue in step with the messages
// the server defines. Only tests import it.
package i18ntest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
)

// UpdateEnv makes Check write the catalogue instead of failing: `make
// messages` sets it.
const UpdateEnv = "DELTA_AGENT_UPDATE_MESSAGES"

// Check compares every message the test binary defines with the server.*
// entries of the catalogue at path (web/src/i18n/messages/en.json). Run it
// from a package that links every package defining messages: cmd/delta-agent.
// With DELTA_AGENT_UPDATE_MESSAGES=1 it rewrites the catalogue's server.*
// entries instead.
func Check(t *testing.T, path string) {
	t.Helper()
	messages := i18n.All()
	if len(messages) == 0 {
		t.Fatal("no server message is defined in this test binary")
	}
	update := os.Getenv(UpdateEnv) == "1"
	var unlock func()
	if update {
		var err error
		if unlock, err = lock(path); err != nil {
			t.Fatal(err)
		}
		defer unlock()
	}
	entries, err := i18n.ReadCatalogue(path)
	if err != nil {
		t.Fatal(err)
	}
	diffs, updated := i18n.CatalogueDiff(entries, messages)
	if len(diffs) == 0 {
		return
	}
	if update {
		data, err := i18n.EncodeCatalogue(updated)
		if err != nil {
			t.Fatal(err)
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d server messages to %s (%d changes)", len(messages), path, len(diffs))
		return
	}
	const shown = 20
	more := ""
	if len(diffs) > shown {
		more = fmt.Sprintf("\n… and %d more", len(diffs)-shown)
		diffs = diffs[:shown]
	}
	t.Errorf("the catalogue's server.* entries differ from the server's messages; run `make messages`:\n%s%s",
		strings.Join(diffs, "\n"), more)
}

// lock takes path.lock, so two updates (or an update and a person's edit
// through the same lock) never write the catalogue at once.
func lock(path string) (func(), error) {
	name := filepath.Clean(path) + ".lock"
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(name) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is held; remove it if no update runs", name)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
