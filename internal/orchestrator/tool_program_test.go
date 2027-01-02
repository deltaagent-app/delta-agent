package orchestrator

import (
	"slices"
	"testing"
)

// A connection's variables reach its program, and none of them what starts it.
func TestToolProgramEnv(t *testing.T) {
	for _, name := range []string{"PATH", "home", "LD_PRELOAD", "DOCKER_HOST", "CONTAINERS_CONF", "XDG_RUNTIME_DIR", "BASH_ENV"} {
		if !toolProgramEnvRefused(name) {
			t.Errorf("%s is not refused", name)
		}
	}
	for _, name := range []string{"GITHUB_PERSONAL_ACCESS_TOKEN", "API_KEY", "MY_PATH"} {
		if toolProgramEnvRefused(name) {
			t.Errorf("%s is refused", name)
		}
	}
	got := withValues([]string{"A=old", "B=b"}, map[string]string{"A": "new"})
	slices.Sort(got)
	if !slices.Equal(got, []string{"A=new", "B=b"}) {
		t.Errorf("withValues = %v", got)
	}
}
