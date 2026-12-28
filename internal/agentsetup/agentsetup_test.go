package agentsetup

import (
	"strings"
	"testing"
)

const validBlock = "Summary prose.\n\n```delta-agent:agents\n" +
	`{"summary":"A Go control plane.","agents":[` +
	`{"name":"Schema keeper","role":"Owns migrations","emoji":"🧱","accent":"Green","why":"Nine migrations.","instructions":"You own internal/store/migrations and keep them additive.","skills":["Delta Agent task protocol","Delta Agent task protocol","x"]},` +
	`{"name":"UI steward","role":"React UI","emoji":"wand","accent":"pink","instructions":"You own web/src and keep the Signal box design language."}` +
	"]}\n```\n"

func TestExtractParsesAndStrips(t *testing.T) {
	if !Contains(validBlock) || !Complete(validBlock) {
		t.Fatal("block not detected")
	}
	visible, proposal, ok := Extract(validBlock)
	if !ok {
		t.Fatal("ok = false")
	}
	if visible != "Summary prose." {
		t.Fatalf("visible = %q", visible)
	}
	if proposal.Summary != "A Go control plane." || len(proposal.Agents) != 2 {
		t.Fatalf("proposal = %+v", proposal)
	}
	first := proposal.Agents[0]
	if first.Key != "schema-keeper" || first.Accent != "green" || first.Emoji != "🧱" {
		t.Fatalf("first = %+v", first)
	}
	if len(first.Skills) != 1 || first.Skills[0] != "Delta Agent task protocol" {
		t.Fatalf("skills = %v, want deduped and short names dropped", first.Skills)
	}
	second := proposal.Agents[1]
	if second.Emoji != "" || second.Accent != "" {
		t.Fatalf("ASCII emoji and unknown accent should drop: %+v", second)
	}
	if second.Skills == nil {
		t.Fatal("skills should be an empty list, not nil")
	}
}

func TestExtractDropsPlaceholdersAndDuplicates(t *testing.T) {
	text := "```delta-agent:agents\n" +
		`{"summary":"…","agents":[{"name":"…","role":"…","instructions":"…"},` +
		`{"name":"Release captain","instructions":"You cut releases and write the changelog."},` +
		`{"name":"release  CAPTAIN","instructions":"A duplicate by slug that must be dropped."}]}` +
		"\n```"
	_, proposal, ok := Extract(text)
	if !ok || len(proposal.Agents) != 1 || proposal.Agents[0].Name != "Release captain" {
		t.Fatalf("proposal = %+v ok=%v", proposal, ok)
	}
}

func TestExtractLastValidBlockWins(t *testing.T) {
	block := func(name string) string {
		return "```delta-agent:agents\n" +
			`{"agents":[{"name":"` + name + `","instructions":"Standing brief long enough to count."}]}` +
			"\n```"
	}
	text := block("First draft") + "\nrevised:\n" + block("Second draft") + "\n```delta-agent:agents\nnot json\n```"
	visible, proposal, ok := Extract(text)
	if !ok || proposal.Agents[0].Name != "Second draft" {
		t.Fatalf("proposal = %+v", proposal)
	}
	if visible != "revised:" {
		t.Fatalf("visible = %q", visible)
	}
}

func TestExtractMalformedAndIncomplete(t *testing.T) {
	if _, _, ok := Extract("```delta-agent:agents\n{oops}\n```"); ok {
		t.Fatal("malformed block parsed")
	}
	partial := "Working…\n```delta-agent:agents\n{\"agents\":["
	if Complete(partial) {
		t.Fatal("partial block reported complete")
	}
	if _, _, ok := Extract("```delta-agent:agents\n{\"agents\":[]}\n```"); ok {
		t.Fatal("empty roster should not be ok")
	}
}

func TestExtractCapsRoster(t *testing.T) {
	var agents []string
	for i := 0; i < MaxAgents+3; i++ {
		agents = append(agents, `{"name":"Agent `+string(rune('A'+i))+`","instructions":"Standing brief long enough to count."}`)
	}
	text := "```delta-agent:agents\n{\"agents\":[" + strings.Join(agents, ",") + "]}\n```"
	_, proposal, ok := Extract(text)
	if !ok || len(proposal.Agents) != MaxAgents {
		t.Fatalf("agents = %d, want %d", len(proposal.Agents), MaxAgents)
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Schema keeper":      "schema-keeper",
		"  UI / UX  steward": "ui-ux-steward",
		"Café 🦉 Ops":         "café-ops",
		"!!!":                "",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
