package subtasks

import (
	"strings"
	"testing"
)

func block(header, brief string) string {
	return Fence + "\n" + header + "\n---\n" + brief + "\n" + Closing
}

func TestExtractParsesBlockAndKeepsVisibleText(t *testing.T) {
	brief := "Add the export endpoint.\n\n```go\nfunc Export() {}\n```\nReport the route."
	text := "I split the work.\n\n" +
		block("agent: Backend engineer\nkey: Export Endpoint\ntitle: Add the export endpoint\nafter: schema\nissue: ABC-43\nworktree: yes\nmodel:  opus[1m] \nEffort: High", brief) +
		"\n\nThat is all for now."

	if !Contains(text) || !Complete(text) {
		t.Fatalf("Contains/Complete = %v/%v", Contains(text), Complete(text))
	}
	visible, res := Extract(text)
	if strings.Contains(visible, "delta-agent:subtask") {
		t.Fatalf("fence not stripped: %q", visible)
	}
	if !strings.Contains(visible, "I split the work.") || !strings.Contains(visible, "That is all for now.") {
		t.Fatalf("visible text lost: %q", visible)
	}
	if res.Dropped != 0 || len(res.Proposals) != 1 {
		t.Fatalf("result = %+v", res)
	}
	p := res.Proposals[0]
	if p.Agent != "Backend engineer" || p.Key != "export-endpoint" || p.Title != "Add the export endpoint" ||
		p.After != "schema" || p.Issue != "ABC-43" || p.Worktree == nil || !*p.Worktree || p.Model != "opus[1m]" || p.Effort != "High" {
		t.Fatalf("proposal = %+v", p)
	}
	if !strings.Contains(p.Brief, "```go") || !strings.HasSuffix(p.Brief, "Report the route.") {
		t.Fatalf("brief = %q", p.Brief)
	}
}

func TestExtractDerivesStableKey(t *testing.T) {
	text := block("agent: reviewer", "Review the diff on the task branch.")
	_, first := Extract(text)
	_, second := Extract(text)
	if len(first.Proposals) != 1 || first.Proposals[0].Key == "" {
		t.Fatalf("result = %+v", first)
	}
	if first.Proposals[0].Key != second.Proposals[0].Key {
		t.Fatalf("derived key is not stable: %q vs %q", first.Proposals[0].Key, second.Proposals[0].Key)
	}
	if first.Proposals[0].Worktree != nil || first.Proposals[0].Model != "" || first.Proposals[0].Effort != "" {
		t.Fatalf("worktree, model and effort should be unset: %+v", first.Proposals[0])
	}
}

func TestExtractDropsInvalidBlocks(t *testing.T) {
	cases := map[string]string{
		"no agent":     block("key: a", "A brief that is long enough."),
		"placeholder":  block("agent: reviewer", "…"),
		"no separator": Fence + "\nagent: reviewer\nReview the diff please.\n" + Closing,
	}
	for name, text := range cases {
		visible, res := Extract("Before.\n" + text + "\nAfter.")
		if len(res.Proposals) != 0 || res.Dropped != 1 {
			t.Fatalf("%s: result = %+v", name, res)
		}
		if strings.Contains(visible, "delta-agent:subtask") || !strings.Contains(visible, "After.") {
			t.Fatalf("%s: visible = %q", name, visible)
		}
	}
}

func TestExtractReturnsEveryBlockOfAReply(t *testing.T) {
	const blocks = 20
	var b strings.Builder
	for i := 0; i < blocks; i++ {
		b.WriteString(block("agent: reviewer\nkey: k"+string(rune('a'+i)), "Review part of the change set."))
		b.WriteString("\n\n")
	}
	b.WriteString("Tail line.")
	visible, res := Extract(b.String())
	if len(res.Proposals) != blocks || res.Dropped != 0 {
		t.Fatalf("result = %d proposals, %d dropped", len(res.Proposals), res.Dropped)
	}
	if visible != "Tail line." {
		t.Fatalf("visible = %q", visible)
	}
}

func TestIncompleteBlockStaysVisible(t *testing.T) {
	text := "Working.\n" + Fence + "\nagent: reviewer\n---\nStill writing the brief"
	if Complete(text) {
		t.Fatal("half-written block reported complete")
	}
	visible, res := Extract(text)
	if len(res.Proposals) != 0 || res.Dropped != 0 || !strings.Contains(visible, "Still writing") {
		t.Fatalf("visible = %q, result = %+v", visible, res)
	}
}

func TestClosingFenceMustBeWholeLine(t *testing.T) {
	brief := "Quote this opener:\n````delta-agent:artifact\nand stop."
	text := Fence + "\nagent: designer\n---\n" + brief + "\n" + Closing
	_, res := Extract(text)
	if len(res.Proposals) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if res.Proposals[0].Brief != brief {
		t.Fatalf("brief = %q", res.Proposals[0].Brief)
	}
}

func TestAfterSelfIsCleared(t *testing.T) {
	_, res := Extract(block("agent: reviewer\nkey: one\nafter: one", "Review part of the change set."))
	if len(res.Proposals) != 1 || res.Proposals[0].After != "" {
		t.Fatalf("result = %+v", res)
	}
}
