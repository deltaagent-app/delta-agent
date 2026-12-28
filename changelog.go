// Package deltaagent holds the module-root assets that ship in the binary.
// The release notes are rendered from the same CHANGELOG.md the release files
// carry, so `delta-agent update` and the What's new panel need no network
// request beyond the release manifest.
package deltaagent

import (
	_ "embed"

	"deltaagent.app/delta-agent/internal/updates"
)

//go:embed CHANGELOG.md
var changelog string

// ReleaseNotes returns the CHANGELOG.md section for version, or "" when that
// version has none.
func ReleaseNotes(version string) string {
	return updates.ChangelogSection(changelog, version)
}
