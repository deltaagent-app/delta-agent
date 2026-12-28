//go:build unix

package container

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

// checkNotes verifies that notes carry one message each and that every
// message words its note exactly as the English says.
func checkNotes(t *testing.T, where string, notes []string, msgs []*i18n.Msg) {
	t.Helper()
	if len(notes) == 0 {
		t.Fatalf("%s: no notes", where)
	}
	if len(notes) != len(msgs) {
		t.Errorf("%s: %d notes, %d messages", where, len(notes), len(msgs))
		return
	}
	for i, note := range notes {
		if msgs[i] == nil {
			t.Errorf("%s: note %q has no message", where, note)
			continue
		}
		if got := i18n.Render(msgs[i]); got != note {
			t.Errorf("%s: note %d message words %q, the English is %q", where, i, got, note)
		}
	}
}

// Every devcontainer note is defined as a message where the definition is
// read.
func TestDevcontainerNotesCarryMessages(t *testing.T) {
	d, err := parseIn(t, map[string]string{
		".devcontainer/devcontainer.json": `{
			"image": "debian:bookworm",
			"build": {"options": ["--ssh=default"]},
			"features": {"ghcr.io/devcontainers/features/go:1": false},
			"containerEnv": {"GOOD": "1", "SKIPPED": "${localEnv:HOME}"},
			"remoteUser": "vscode",
			"containerUser": "root",
			"postCreateCommand": "echo hi",
			"runArgs": ["--privileged"]
		}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Notes) != 6 {
		t.Errorf("devcontainer notes = %q", d.Notes)
	}
	checkNotes(t, "devcontainer", d.Notes, d.NotesMsg)

	d, err = parseIn(t, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile",
			"args": {"GO_VERSION": "1.23", "USER_UID": "${localEnv:UID}"}}}`,
		".devcontainer/Dockerfile": "FROM debian:bookworm\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Notes) != 1 || d.Notes[0] != "build arguments that use variables are left out: USER_UID" {
		t.Fatalf("build notes = %q", d.Notes)
	}
	checkNotes(t, "build arguments", d.Notes, d.NotesMsg)

	d, err = parseIn(t, map[string]string{
		".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "app"}`,
		".devcontainer/Dockerfile":        "FROM debian:bookworm\n",
		".devcontainer/compose.yml": `services:
  app:
    build:
      context: ..
      dockerfile: .devcontainer/Dockerfile
      args:
        - NEED_ENV
        - OK=1
      ssh: default
    environment:
      - SECRET
      - DONE=1
    ports: ["8080:8080"]
  db:
    image: redis
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Notes) != 5 {
		t.Errorf("compose notes = %q", d.Notes)
	}
	checkNotes(t, "compose", d.Notes, d.NotesMsg)
}

// Every reason a devcontainer is not used is a message of its own, nested in
// the note that says the devcontainer is not used.
func TestDevcontainerUnsupportedIsWorded(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no source": {
			".devcontainer/devcontainer.json": `{"build": {"options": ["--ssh=default"]}}`,
		},
		"compose extends": {
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "app"}`,
			".devcontainer/compose.yml": `services:
  app:
    extends: base
  base:
    image: debian:bookworm
`,
		},
		"compose inline": {
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "app"}`,
			".devcontainer/compose.yml": `services:
  app:
    build:
      dockerfile_inline: "FROM debian:bookworm"
`,
		},
		"compose remote context": {
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yml", "service": "app"}`,
			".devcontainer/compose.yml": `services:
  app:
    build: https://example.com/repo.git
`,
		},
	} {
		d, err := parseIn(t, files)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d.Unsupported == "" || d.UnsupportedMsg == nil || i18n.Render(d.UnsupportedMsg) != d.Unsupported {
			t.Errorf("%s: unsupported %q, message %v", name, d.Unsupported, d.UnsupportedMsg)
		}
	}
	// Several definitions are refused by FindDevcontainer, with a worded reason.
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/a/devcontainer.json": `{"image": "debian:bookworm"}`,
		".devcontainer/b/devcontainer.json": `{"image": "debian:bookworm"}`,
	})
	plan, err := ResolveImage(context.Background(), ImageRequest{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	checkNotes(t, "many definitions", plan.Notes, plan.NotesMsg)
	if len(plan.Notes) != 1 || plan.Notes[0] != "the devcontainer is not used: the repository has 2 definitions "+
		"(.devcontainer/a/devcontainer.json, .devcontainer/b/devcontainer.json); Delta Agent cannot tell which to use, "+
		"so name an image in the project's settings" {
		t.Errorf("many definitions note = %q", plan.Notes)
	}
}

// The features image's record keeps each note's message through the label's
// JSON round trip.
func TestFeatureNotesCarryMessages(t *testing.T) {
	_, rec := featureDockerfile("debian:bookworm", []*featureNode{{
		f: Feature{Ref: "ghcr.io/devcontainers/features/go:1"},
		meta: featureMeta{
			ID: "go", Version: "1.23", Asks: []string{"privileged", "mounts"},
			Lifecycle: []string{"postStartCommand"}, ContainerEnv: map[string]string{"BAD": "a\nb"},
		},
	}})
	if len(rec.Notes) != 3 {
		t.Fatalf("feature notes = %q", rec.Notes)
	}
	checkNotes(t, "feature", rec.Notes, rec.NotesMsg)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var back FeatureRecord
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(back.Notes, rec.Notes) {
		t.Errorf("notes after JSON = %q, want %q", back.Notes, rec.Notes)
	}
	checkNotes(t, "feature after JSON", back.Notes, back.NotesMsg)
}
