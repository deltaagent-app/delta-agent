package learnings

import (
	"strings"
	"testing"
)

func TestExtractStripsBlockAndParsesProposals(t *testing.T) {
	text := `Done. The retry now uses the shared clock.

` + "```delta-agent:learnings" + `
{"memories":[{"content":"Tests use a shared fake clock","category":"organization","importance":4,"when_to_use":"writing time-sensitive tests","tags":["tests","clock"]}],"skills":[{"name":"Stabilise a flaky test","description":"Reproduce, isolate, fix","when_to_use":"a test fails intermittently","instructions":"Run it ten times, then isolate shared state.","tags":["testing"]}]}
` + "```"

	clean, proposals := Extract(text)
	if strings.Contains(clean, "delta-agent:learnings") {
		t.Fatalf("control block was not stripped: %q", clean)
	}
	if !strings.HasPrefix(clean, "Done. The retry now uses the shared clock.") {
		t.Fatalf("visible text = %q", clean)
	}
	if len(proposals) != 2 {
		t.Fatalf("proposals = %+v", proposals)
	}
	memory := proposals[0]
	if memory.Kind != "memory" || memory.Content != "Tests use a shared fake clock" ||
		memory.Category != "organization" || memory.Importance != 4 ||
		memory.WhenToUse != "writing time-sensitive tests" || len(memory.Tags) != 2 {
		t.Fatalf("memory proposal = %+v", memory)
	}
	skill := proposals[1]
	if skill.Kind != "skill" || skill.Title != "Stabilise a flaky test" ||
		skill.Summary != "Reproduce, isolate, fix" ||
		skill.Content != "Run it ten times, then isolate shared state." ||
		skill.WhenToUse != "a test fails intermittently" {
		t.Fatalf("skill proposal = %+v", skill)
	}
}

func TestExtractHandlesCRLFAndTrailingText(t *testing.T) {
	text := "before\r\n```delta-agent:learnings\r\n" +
		`{"memories":[{"content":"keep me"}]}` + "\r\n```\r\nafter"
	clean, proposals := Extract(text)
	if strings.Contains(clean, "keep me") {
		t.Fatalf("json leaked into visible text: %q", clean)
	}
	if clean != "before\n\nafter" {
		t.Fatalf("clean = %q", clean)
	}
	if len(proposals) != 1 || proposals[0].Content != "keep me" {
		t.Fatalf("proposals = %+v", proposals)
	}
	if proposals[0].Category != "project" || proposals[0].Importance != 3 {
		t.Fatalf("defaults not applied: %+v", proposals[0])
	}
}

func TestExtractIgnoresMalformedBlock(t *testing.T) {
	text := "answer\n```delta-agent:learnings\nnot json\n```"
	clean, proposals := Extract(text)
	if len(proposals) != 0 {
		t.Fatalf("malformed block produced proposals: %+v", proposals)
	}
	if strings.Contains(clean, "not json") {
		t.Fatalf("malformed block was not stripped: %q", clean)
	}
}

func TestExtractCapsListsAndDropsEmptyEntries(t *testing.T) {
	var memories []string
	for i := 0; i < 20; i++ {
		memories = append(memories, `{"content":"fact `+string(rune('a'+i))+`"}`)
	}
	memories = append(memories, `{"content":"   "}`)
	text := "```delta-agent:learnings\n{\"memories\":[" + strings.Join(memories, ",") + "]}\n```"
	_, proposals := Extract(text)
	if len(proposals) != maxMemories {
		t.Fatalf("memories = %d, want %d", len(proposals), maxMemories)
	}
	for _, p := range proposals {
		if strings.TrimSpace(p.Content) == "" || p.Kind != "memory" {
			t.Fatalf("bad proposal = %+v", p)
		}
	}
}

func TestCompleteRequiresClosingFence(t *testing.T) {
	partial := "answer\n```delta-agent:learnings\n{\"memories\":[{\"content\":\"x\"}]}"
	if Complete(partial) {
		t.Fatal("partial block reported complete")
	}
	if !Complete("```delta-agent:learnings\n{}\n```") {
		t.Fatal("complete block reported incomplete")
	}
	if Complete("no block here") {
		t.Fatal("plain text reported complete")
	}
}

func TestPlaceholderExampleIsIgnored(t *testing.T) {
	text := "```delta-agent:learnings\n" +
		`{"memories":[{"content":"…","category":"organization","importance":4,"when_to_use":"…"}],"skills":[{"name":"…","description":"…","when_to_use":"…","instructions":"…","tags":["…"]}]}` +
		"\n```"
	if proposals := Parse(text); len(proposals) != 0 {
		t.Fatalf("placeholder example produced proposals: %+v", proposals)
	}
}

func TestExtractHandlesExampleThenRealBlock(t *testing.T) {
	text := "The prompt echoed this example:\n\n" +
		"```delta-agent:learnings\n" +
		`{"memories":[{"content":"…","category":"organization","importance":4,"when_to_use":"…"}]}` +
		"\n```\n\n" +
		"One thing worth keeping:\n\n" +
		"```delta-agent:learnings\n" +
		`{"memories":[{"content":"Use pnpm in this repository"}]}` +
		"\n```\n"
	clean, proposals := Extract(text)
	if strings.Contains(clean, "delta-agent:learnings") {
		t.Fatalf("blocks were not stripped: %q", clean)
	}
	if !strings.Contains(clean, "The prompt echoed this example") ||
		!strings.Contains(clean, "One thing worth keeping") {
		t.Fatalf("visible text lost: %q", clean)
	}
	if len(proposals) != 1 || proposals[0].Content != "Use pnpm in this repository" {
		t.Fatalf("proposals = %+v", proposals)
	}
}

func TestExtractRequiresSkillNameAndInstructions(t *testing.T) {
	text := "```delta-agent:learnings\n" +
		`{"skills":[{"name":"","instructions":"x"},{"name":"No steps","instructions":""},{"name":"Good","instructions":"do it"}]}` +
		"\n```"
	_, proposals := Extract(text)
	if len(proposals) != 1 || proposals[0].Title != "Good" {
		t.Fatalf("proposals = %+v", proposals)
	}
}

func TestSkillGroupIsNormalized(t *testing.T) {
	long := strings.Repeat("g", 80)
	text := "```delta-agent:learnings\n" +
		`{"memories":[{"content":"Memories carry no group","group":"Ops"}],` +
		`"skills":[` +
		`{"name":"Cut a release","instructions":"Tag, build, publish.","group":"  Release   work "},` +
		`{"name":"Rotate a key","instructions":"Rotate, then revoke the old one.","group":"…"},` +
		`{"name":"Long group","instructions":"Steps go here.","group":"` + long + `"},` +
		`{"name":"No group","instructions":"Steps go here."}]}` +
		"\n```"
	proposals := Parse(text)
	if len(proposals) != 5 {
		t.Fatalf("proposals = %d, want 5", len(proposals))
	}
	want := []string{"", "Release work", "", strings.Repeat("g", maxGroup), ""}
	for i, p := range proposals {
		if p.Group != want[i] {
			t.Fatalf("proposal %d (%s) group = %q, want %q", i, p.Title, p.Group, want[i])
		}
	}
}
