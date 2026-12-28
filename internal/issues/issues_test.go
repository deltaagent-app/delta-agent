package issues

import (
	"strings"
	"testing"
)

func TestExtractParsesAndStripsBlocks(t *testing.T) {
	reply := "Done with the fix.\n\n" +
		"````delta-agent:issue\n" +
		"title:  Retry test is   flaky under -race\n" +
		"priority: high\n" +
		"labels: tests, Flaky, tests\n" +
		"parent: abc-42\n" +
		"---\n" +
		"It fails one run in five.\n\n```sh\ngo test -race ./...\n```\n" +
		"````\n\n" +
		"````delta-agent:issue\n" +
		"title: Document the queue order\n" +
		"````\n" +
		"Thanks."
	if !Contains(reply) || !Complete(reply) {
		t.Fatalf("Contains/Complete = %v/%v", Contains(reply), Complete(reply))
	}
	visible, res := Extract(reply)
	if visible != "Done with the fix.\n\nThanks." {
		t.Fatalf("visible = %q", visible)
	}
	if res.Dropped != 0 || len(res.Proposals) != 2 {
		t.Fatalf("result = %+v", res)
	}
	first := res.Proposals[0]
	if first.Title != "Retry test is flaky under -race" || first.Priority != 2 || first.Parent != "ABC-42" {
		t.Fatalf("first = %+v", first)
	}
	if strings.Join(first.Labels, "|") != "tests|Flaky" {
		t.Fatalf("labels = %q", first.Labels)
	}
	if !strings.Contains(first.Description, "```sh\ngo test -race ./...\n```") {
		t.Fatalf("description lost its code fence: %q", first.Description)
	}
	second := res.Proposals[1]
	if second.Title != "Document the queue order" || second.Description != "" || second.Priority != 0 {
		t.Fatalf("second = %+v", second)
	}
	if first.Fingerprint() == second.Fingerprint() || first.Fingerprint() != res.Proposals[0].Fingerprint() {
		t.Fatal("fingerprints must identify the proposal")
	}
}

func TestExtractDropsInvalidAndExtraBlocks(t *testing.T) {
	var b strings.Builder
	b.WriteString("````delta-agent:issue\ntitle: …\n````\n")                      // the copied example
	b.WriteString("````delta-agent:issue\npriority: high\n---\nno title\n````\n") // no title
	b.WriteString("````delta-agent:issue\ntitle: " + strings.Repeat("x", 201) + "\n````\n")
	for i := 0; i < MaxPerMessage+1; i++ {
		b.WriteString("````delta-agent:issue\ntitle: Issue number " + string(rune('A'+i)) + "\n````\n")
	}
	visible, res := Extract(b.String())
	if visible != "" {
		t.Fatalf("visible = %q", visible)
	}
	if len(res.Proposals) != MaxPerMessage || res.Dropped != 4 {
		t.Fatalf("proposals = %d dropped = %d", len(res.Proposals), res.Dropped)
	}
}

func TestExtractLeavesOtherFencesAndHalfBlocks(t *testing.T) {
	other := "````delta-agent:issues\ntitle: not ours\n````"
	if visible, res := Extract(other); visible != other || len(res.Proposals) != 0 || res.Dropped != 0 {
		t.Fatalf("other fence: %q %+v", visible, res)
	}
	half := "Working on it\n````delta-agent:issue\ntitle: Still typing"
	if Complete(half) {
		t.Fatal("an unterminated block is not complete")
	}
	if visible, res := Extract(half); visible != half || len(res.Proposals) != 0 {
		t.Fatalf("half block: %q %+v", visible, res)
	}
}

func TestParsePriorityAndLabels(t *testing.T) {
	for raw, want := range map[string]int{
		"urgent": 1, "High": 2, "medium": 3, "normal": 3, "low": 4, "none": 0,
		"2": 2, "7": 0, "": 0, "p1": 1,
	} {
		if got := ParsePriority(raw); got != want {
			t.Errorf("ParsePriority(%q) = %d, want %d", raw, got, want)
		}
	}
	labels := ParseLabels(" a , b,, A ," + strings.Repeat("y", MaxLabelRunes+1) + ",c,d,e,f,g,h,i,j,k,l,m")
	if len(labels) != MaxLabels || labels[0] != "a" || labels[1] != "b" || labels[2] != "c" {
		t.Fatalf("labels = %q", labels)
	}
}
