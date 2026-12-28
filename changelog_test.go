package deltaagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/updates"
)

func TestReleaseNotes(t *testing.T) {
	if got := ReleaseNotes("0.0.0-does-not-exist"); got != "" {
		t.Errorf("unknown version notes = %q", got)
	}
	// The embedded changelog must parse the same way scripts/release.sh does.
	// The newest section is "Unreleased" between releases and a version in the
	// commit that is released.
	_, newest, ok := strings.Cut(changelog, "\n## ")
	if !ok {
		t.Fatal("CHANGELOG.md has no section")
	}
	version := strings.Fields(newest)[0]
	notes := ReleaseNotes(version)
	if notes == "" {
		t.Errorf("section %q is empty", version)
	}
	if strings.HasPrefix(notes, "## ") || strings.HasPrefix(notes, "# ") {
		t.Errorf("section keeps its heading: %q", notes[:min(len(notes), 80)])
	}
	if got := updates.ChangelogSection("## 1.0.0\n\n- x\n", "1.0.0"); got != "- x" {
		t.Errorf("section = %q", got)
	}
}

// The image builds from the files its Dockerfile names, so a module root file
// missing there breaks the image and nothing else.
func TestDockerfileCopiesModuleRoot(t *testing.T) {
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	copied := map[string]bool{}
	for _, line := range strings.Split(string(dockerfile), "\n") {
		if fields := strings.Fields(line); len(fields) > 2 && fields[0] == "COPY" {
			for _, src := range fields[1 : len(fields)-1] {
				copied[src] = true
			}
		}
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(sources, "CHANGELOG.md") {
		if !strings.HasSuffix(name, "_test.go") && !copied[name] {
			t.Errorf("the Dockerfile does not copy %s, which the server imports", name)
		}
	}
}

// A published port reaches a container's network address, never its loopback.
func TestComposeProxyListensBeyondLoopback(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("deploy", "compose.proxy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "DELTA_AGENT_ADDR: 0.0.0.0:8789") {
		t.Error("compose.proxy.yaml does not listen on the port it publishes")
	}
}
