package limits

import (
	"os"
	"testing"
)

// TestMain empties PATH so that no test starts an installed agy, codex or
// claude. agy fills the home it is given with files and leaves an updater
// running, which can still write there while the test removes its temp folder.
// A test that needs a command puts a stand-in on PATH or replaces the
// collector's command.
func TestMain(m *testing.M) {
	if err := os.Setenv("PATH", ""); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
