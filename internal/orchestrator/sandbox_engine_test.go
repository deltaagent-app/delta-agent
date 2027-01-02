package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Where the profile is in place only loading it is left: later Ubuntu versions
// have no copy of it in apparmor-profiles.
func TestAppArmorProfileCommand(t *testing.T) {
	old := apparmorProfile
	t.Cleanup(func() { apparmorProfile = old })
	apparmorProfile = filepath.Join(t.TempDir(), "bwrap-userns-restrict")
	if got := apparmorProfileCommand(); !strings.Contains(got, "apt-get install apparmor-profiles && ") {
		t.Errorf("without the profile: %s", got)
	}
	if err := os.WriteFile(apparmorProfile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := apparmorProfileCommand(), "sudo apparmor_parser -r "+apparmorProfile; got != want {
		t.Errorf("with the profile: %s, want %s", got, want)
	}
}
