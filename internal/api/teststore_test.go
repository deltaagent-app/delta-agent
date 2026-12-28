package api

import (
	"testing"

	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/store/storetest"
)

// newTestStore opens a migrated store at <t.TempDir()>/test.db and closes it
// when the test ends. It is a byte copy of one template migrated per test
// binary, so tests do not replay every migration (seconds under -race) or
// clone with VACUUM INTO (over a second per test under -race).
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Open(t)
}
