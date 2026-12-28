package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
)

// agentsProject is a project whose folder holds body as its AGENTS.md; a
// nil body leaves the file out.
func agentsProject(t *testing.T, id string, body []byte) model.Project {
	t.Helper()
	dir := t.TempDir()
	if body != nil {
		if err := os.WriteFile(filepath.Join(dir, agentsFileName), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return model.Project{ID: id, Name: "project " + id, Path: dir}
}

func TestAgentInstructionChecks(t *testing.T) {
	small := agentsProject(t, "small", []byte("# AGENTS.md\n\nShort.\n"))
	edge := agentsProject(t, "edge", []byte(strings.Repeat("x", agentsFileWarnBytes-1)+"\n"))
	big := agentsProject(t, "big", []byte(strings.Repeat(strings.Repeat("y", 79)+"\n", 250)))
	long := agentsProject(t, "long", []byte(strings.Repeat("- a\n", agentsFileWarnLines+1)))
	cut := agentsProject(t, "cut", []byte(strings.Repeat("z", codexDocMaxBytes+1)))
	none := agentsProject(t, "none", nil)
	away := model.Project{ID: "away", Name: "on a runner", Path: filepath.Join(t.TempDir(), "missing")}
	twin := small
	twin.ID = "twin"

	checks := agentInstructionChecks([]model.Project{small, edge, big, long, cut, none, away, twin})
	byID := map[string]health.Check{}
	for _, c := range checks {
		if c.Group != health.GroupAgents {
			t.Errorf("%s is in group %s", c.ID, c.Group)
		}
		byID[c.ID] = c
	}
	if len(checks) != 4 {
		t.Fatalf("got %d checks, want the summary and 3 warnings: %+v", len(checks), checks)
	}
	ok := byID["agents.instructions"]
	if ok.Status != health.OK || ok.Summary != "2 projects' AGENTS.md files are within 16 KiB and 300 lines" {
		t.Fatalf("summary = %s %q", ok.Status, ok.Summary)
	}
	for _, p := range []model.Project{big, long, cut} {
		c, found := byID["agents.instructions."+p.ID]
		if !found || c.Status != health.Warn || c.Fix == nil ||
			!strings.Contains(c.Fix.Command, filepath.Join(p.Path, agentsFileName)) {
			t.Fatalf("%s: %+v", p.ID, c)
		}
	}
	if got := byID["agents.instructions.big"].Summary; got != "project big: AGENTS.md is 19.5 KiB and 250 lines, above 16 KiB or 300 lines" {
		t.Errorf("big summary = %q", got)
	}
	if got := byID["agents.instructions.long"].Summary; !strings.Contains(got, "301 lines") {
		t.Errorf("long summary = %q", got)
	}
	if !strings.Contains(byID["agents.instructions.cut"].Explain, "first 32 KiB") ||
		strings.Contains(byID["agents.instructions.big"].Explain, "Codex") {
		t.Errorf("explanations: cut %q, big %q", byID["agents.instructions.cut"].Explain, byID["agents.instructions.big"].Explain)
	}
}

func TestAgentInstructionChecksNothingToSay(t *testing.T) {
	if got := agentInstructionChecks([]model.Project{agentsProject(t, "none", nil), {ID: "nowhere"}}); len(got) != 0 {
		t.Fatalf("got %+v, want no checks", got)
	}
}

func TestMeasureFile(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		body  string
		lines int
	}{{"", 0}, {"one", 1}, {"one\n", 1}, {"one\ntwo", 2}, {"one\n\nthree\n", 3}} {
		path := filepath.Join(dir, "f")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		size, lines, err := measureFile(path)
		if err != nil || size != int64(len(tc.body)) || lines != tc.lines {
			t.Errorf("%q: size %d lines %d err %v, want %d lines", tc.body, size, lines, err, tc.lines)
		}
	}
	if _, _, err := measureFile(dir); err == nil {
		t.Error("a folder was measured")
	}
}

func TestKibText(t *testing.T) {
	for n, want := range map[int64]string{16 << 10: "16 KiB", 9626: "9.4 KiB", 150 << 10: "150 KiB", 20000: "19.5 KiB"} {
		if got := kibText(n); got != want {
			t.Errorf("kibText(%d) = %q, want %q", n, got, want)
		}
	}
}
