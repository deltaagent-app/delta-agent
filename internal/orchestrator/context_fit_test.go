package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
)

func section(name string, size, drop int) contextSection {
	body := "## " + name + "\n"
	return contextSection{name: name, text: body + strings.Repeat("x", max(0, size-len(body))), drop: drop}
}

func TestFitTaskContextUnderTheCapIsUntouched(t *testing.T) {
	sections := []contextSection{section("Agent role", 100, 0), section("Subtasks", 100, dropSubtasks)}
	got := fitTaskContext(sections)
	if got != sections[0].text+"\n\n"+sections[1].text {
		t.Fatalf("context = %q", got)
	}
	if _, ok := parseContextTrim(got); ok {
		t.Fatal("an untrimmed context reads as trimmed")
	}
}

func TestFitTaskContextLeavesPlatformTextOutFirst(t *testing.T) {
	own := []contextSection{
		section("Agent role", 3000, 0),
		section(skillsSectionName, 4000, 0),
		section("Memories", 6300, 0),
		section("Learning capture", 600, 0),
	}
	platform := []contextSection{
		section("Subtasks", 2500, dropSubtasks),
		section("Work tracking", 900, dropWorkTracking),
		section("Connections", 400, dropReach),
		section("Secrets", 400, dropReach),
		section("Delta Agent API", 400, dropPlatformAPI),
		section("Delta Agent artifacts", 400, dropArtifacts),
	}
	got := fitTaskContext(append(append([]contextSection(nil), own...), platform...))
	if len(got) > maxTaskContextBytes {
		t.Fatalf("context is %d bytes", len(got))
	}
	for _, s := range own {
		if !strings.Contains(got, s.text) {
			t.Fatalf("own section %q was trimmed", s.name)
		}
	}
	// 13.9 KB of own text leaves room for 2.1 KB of Delta Agent's: the subtask section
	// goes first, then the artifacts pointer; the rest stays.
	trim, ok := parseContextTrim(got)
	if !ok || strings.Join(trim.leftOut, ", ") != "Subtasks, Delta Agent artifacts" || trim.skillsCut || trim.endCut {
		t.Fatalf("trim = %+v, %v; tail %q", trim, ok, got[len(got)-120:])
	}
	for _, kept := range []string{"## Work tracking", "## Connections", "## Secrets", "## Delta Agent API"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("%s left out before it had to be", kept)
		}
	}
	if !strings.HasSuffix(got, "\n\n[context trimmed to fit 16 KiB: left out Subtasks, Delta Agent artifacts]") {
		t.Fatalf("marker: %q", got[len(got)-120:])
	}
}

func TestFitTaskContextCutsSkillsBeforeMemories(t *testing.T) {
	memories := section("Memories", 6000, 0)
	learning := section("Learning capture", 600, 0)
	got := fitTaskContext([]contextSection{
		section("Agent role", 2000, 0),
		section(skillsSectionName, 12000, 0),
		memories,
		learning,
		section("Delta Agent API", 400, dropPlatformAPI),
	})
	if len(got) > maxTaskContextBytes {
		t.Fatalf("context is %d bytes", len(got))
	}
	if !strings.Contains(got, memories.text) || !strings.Contains(got, learning.text) {
		t.Fatal("memories or learning capture were cut while skills could be")
	}
	if !strings.Contains(got, skillsCutNote+"\n\n## Memories") {
		t.Fatal("the cut skills do not end with the cut note")
	}
	trim, ok := parseContextTrim(got)
	if !ok || strings.Join(trim.leftOut, ", ") != "Delta Agent API" || !trim.skillsCut || trim.endCut {
		t.Fatalf("trim = %+v", trim)
	}
	if want := "[context trimmed to fit 16 KiB: left out Delta Agent API; cut Skills short]"; !strings.HasSuffix(got, want) {
		t.Fatalf("marker: %q", got[len(got)-100:])
	}
}

func TestFitTaskContextCutsTheEndLast(t *testing.T) {
	got := fitTaskContext([]contextSection{
		section("Agent role", 2000, 0),
		{name: skillsSectionName, text: "## Skills", drop: 0},
		{name: "Memories", text: "## Memories\n" + strings.Repeat("é", 10000), drop: 0},
		section("Subtasks", 2000, dropSubtasks),
	})
	if len(got) > maxTaskContextBytes || !utf8.ValidString(got) {
		t.Fatalf("context is %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
	}
	trim, ok := parseContextTrim(got)
	// A skills section with nothing to cut goes whole.
	if !ok || strings.Join(trim.leftOut, ", ") != "Subtasks, Skills" || trim.skillsCut || !trim.endCut {
		t.Fatalf("trim = %+v", trim)
	}
	if !strings.HasPrefix(got, "## Agent role") {
		t.Fatal("the start was cut")
	}
}

func TestParseContextTrim(t *testing.T) {
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"## Agent role\nYou are Ops.", "", false},
		{"## Agent role\n\n[context truncated]", "cut the end", true},
		{"x\n\n[context trimmed to fit 16 KiB: left out Subtasks, Delta Agent API]", "left out Subtasks, Delta Agent API", true},
		{"x\n\n[context trimmed to fit 16 KiB: cut Skills short; cut the end]", "cut Skills short; cut the end", true},
		// A marker quoted in the middle of a skill is not one.
		{"x\n\n[context trimmed to fit 16 KiB: cut the end]\nmore text]", "", false},
	} {
		trim, ok := parseContextTrim(tc.text)
		if ok != tc.ok || (ok && trim.detail() != tc.want) {
			t.Errorf("parseContextTrim(%q) = %q, %v; want %q, %v", tc.text, trim.detail(), ok, tc.want, tc.ok)
		}
	}
}

// TestKeptSettingsKeepMemoriesOverTheCap is the case the change is for: a run
// whose kept role, skills and memories fill most of the budget keeps them
// all, and its learning capture, while Delta Agent's text gives way.
func TestKeptSettingsKeepMemoriesOverTheCap(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	builtin := func(key string) string {
		skill, err := o.st.GetSkillByBuiltinKey(ctx, project.ID, key)
		if err != nil {
			t.Fatalf("builtin %s: %v", key, err)
		}
		return skill.ID
	}
	// The API guide (about 16 KB), the task protocol and the knowledge
	// protocol, as several real agents have them attached.
	skills := []string{builtin(automationSkillKey), builtin(taskProtocolSkillKey), builtin("delta-agent-knowledge-protocol")}
	agent := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Signal keeper", Role: "Owns the task engine",
		Instructions: strings.Repeat("Keep the lifecycle honest. ", 20), AgentKind: "claude",
	}, skills...)
	var memories []string
	for i := range 14 {
		content := fmt.Sprintf("Memory %02d: %s.", i, strings.Repeat("the queue admits under o.mu; ", 25))
		memories = append(memories, content)
		agentMemory(t, o, agent, model.Memory{Content: content})
	}

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "tighten the queue", ProjectID: project.ID, kept: keptOf(t, o, agent.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	text := task.Context
	if len(text) > maxTaskContextBytes {
		t.Fatalf("context is %d bytes", len(text))
	}
	for _, m := range memories {
		if !strings.Contains(text, m) {
			at := strings.Index(text, "## Memories")
			t.Fatalf("memory lost: %.20s…\n%s", m, text[max(0, at):min(len(text), at+1200)])
		}
	}
	if !strings.Contains(text, "## Learning capture") {
		t.Fatal("learning capture lost")
	}
	// The API guide and the task protocol are pointers; the knowledge
	// protocol, which has no guide file, stays whole.
	if !strings.Contains(text, "### Delta Agent API and automation\n") ||
		!strings.Contains(text, "\nGuide: "+artifactspkg.GuidePath(automationSkillKey)+" (read it first)") ||
		strings.Contains(text, "## Human gates") {
		t.Fatalf("automation skill is not a pointer:\n%s", text)
	}
	if !strings.Contains(text, "\nGuide: "+artifactspkg.GuidePath(taskProtocolSkillKey)+" (read it first)") ||
		strings.Contains(text, "## Finish a turn") {
		t.Fatalf("task protocol is not a pointer:\n%s", text)
	}
	if !strings.Contains(text, "## Library boundary") {
		t.Fatal("the knowledge protocol, which has no guide file, lost its body")
	}
	trim, ok := parseContextTrim(text)
	if !ok || len(trim.leftOut) == 0 || trim.leftOut[0] != "Subtasks" || trim.skillsCut || trim.endCut {
		t.Fatalf("trim = %+v, %v; tail %q", trim, ok, text[len(text)-200:])
	}

	// The creation is on the timeline, and a fresh run says so in the
	// conversation; a resumed one, which does not deliver the context, not.
	events, err := o.st.ListEvents(ctx, task.ID, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var event *model.TimelineEvent
	for i := range events {
		if events[i].Type == eventContextTrimmed {
			event = &events[i]
		}
	}
	if event == nil || event.Payload["detail"] != trim.detail() {
		t.Fatalf("trim event = %+v", event)
	}
	now := time.Now().UTC()
	for _, run := range []model.Run{
		{ID: "run_resumed", TaskID: task.ID, Attempt: 1, Resumed: true},
		{ID: "run_fresh", TaskID: task.ID, Attempt: 2},
	} {
		run.HerdrSession, run.AgentKind, run.Status, run.StartedAt, run.LastActivityAt = "test", "claude", model.RunRunning, now, now
		if err := o.st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		o.noteContextTrim(ctx, task.Task, run)
	}
	lines := statusLines(t, o, task.ID)
	want := "Delta Agent trimmed this task's context to fit 16 KiB: " + trim.detail() + "."
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("status lines = %q, want [%q]", lines, want)
	}
}

func TestBuiltinGuidesArePointersOnlyWhileTheirFileIsWritten(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	doc, err := o.st.GetSkillByBuiltinKey(ctx, project.ID, "artifact-doc")
	if err != nil {
		t.Fatalf("artifact-doc: %v", err)
	}
	compose := func() string {
		t.Helper()
		_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{ProjectID: project.ID, SkillIDs: []string{doc.ID}}, project.Path, "claude")
		if err != nil {
			t.Fatalf("resolveTaskContext: %v", err)
		}
		return text
	}
	// Only the guide's body names its type for publishing.
	body := "with type: doc."
	if !strings.Contains(doc.Instructions, body) {
		t.Fatalf("artifact-doc instructions lack %q", body)
	}
	on := compose()
	if !strings.Contains(on, "### Artifact: document\n") ||
		!strings.Contains(on, "\nGuide: "+artifactspkg.GuidePath("artifact-doc")+" (read it first)") ||
		strings.Contains(on, body) {
		t.Fatalf("artifacts on: the picked guide is not a pointer:\n%s", on)
	}
	// With the Artifacts module off no run writes the guide, so the pick
	// carries its whole body.
	setModules(t, o, project.ID, map[string]bool{modules.Artifacts: false})
	off := compose()
	if !strings.Contains(off, body) || strings.Contains(off, "Guide: "+artifactspkg.GuidePath("artifact-doc")) {
		t.Fatalf("artifacts off: the picked guide is not inline:\n%s", off)
	}
}
