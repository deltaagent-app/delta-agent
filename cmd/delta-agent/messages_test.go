package main

import (
	"testing"

	"deltaagent.app/delta-agent/internal/i18n/i18ntest"
)

// TestServerMessages keeps the server.* entries of the panel's catalogue in
// step with the messages the server defines. This binary links every
// package that defines one. `make messages` rewrites the entries.
func TestServerMessages(t *testing.T) {
	i18ntest.Check(t, "../../web/src/i18n/messages/en.json")
}
