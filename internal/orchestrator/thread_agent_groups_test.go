package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/store"
)

// A group's name and agents are checked and cleaned, and each change tells
// the owner's tabs, with no thread in the event.
func TestThreadAgentGroupInput(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	agent, _ := w.linkedAgent(t)
	evs, cancel := w.o.bus.Subscribe()
	defer cancel()
	changed := func() {
		t.Helper()
		select {
		case ev := <-evs:
			if ev.Type != events.ThreadUpdated || ev.ThreadOwner != chatOwner || ev.ThreadID != "" {
				t.Fatalf("event %+v", ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
	}

	g, err := w.o.CreateThreadAgentGroup(ctx, chatOwner, ThreadAgentGroupInput{Name: "  Week \n work ", AgentIDs: []string{agent.ID, agent.ID}})
	if err != nil || g.Name != "Week work" || len(g.AgentIDs) != 1 {
		t.Fatalf("created %+v, %v", g, err)
	}
	changed()
	ref := func(v string) *string { return &v }
	many := make([]string, maxGroupAgents+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1)
	}
	before := -1
	for name, in := range map[string]ThreadAgentGroupPatch{
		"nothing":          {},
		"no name":          {Name: ref(" \t")},
		"a long name":      {Name: ref(strings.Repeat("é", maxAgentGroupName+1))},
		"too many agents":  {AgentIDs: &many},
		"before the first": {Position: &before},
	} {
		if _, err := w.o.UpdateThreadAgentGroup(ctx, chatOwner, g.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := w.o.CreateThreadAgentGroup(ctx, chatOwner, ThreadAgentGroupInput{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a group without a name: %v", err)
	}
	var taken *DuplicateNameError
	if _, err := w.o.CreateThreadAgentGroup(ctx, chatOwner, ThreadAgentGroupInput{Name: "week work"}); !errors.As(err, &taken) {
		t.Errorf("a taken name: %v", err)
	}
	if g, err = w.o.UpdateThreadAgentGroup(ctx, chatOwner, g.ID, ThreadAgentGroupPatch{Name: ref(strings.Repeat("é", maxAgentGroupName))}); err != nil || len(g.AgentIDs) != 1 {
		t.Fatalf("renamed %+v, %v", g, err)
	}
	changed()
	if err := w.o.DeleteThreadAgentGroup(ctx, chatOwner, g.ID); err != nil {
		t.Fatal(err)
	}
	changed()
	if err := w.o.DeleteThreadAgentGroup(ctx, chatOwner, g.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleting it again: %v", err)
	}
	for i := range MaxThreadAgentGroups {
		if _, err := w.o.CreateThreadAgentGroup(ctx, chatOwner, ThreadAgentGroupInput{Name: strings.Repeat("g", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	var full *ConflictError
	if _, err := w.o.CreateThreadAgentGroup(ctx, chatOwner, ThreadAgentGroupInput{Name: "one more"}); !errors.As(err, &full) {
		t.Errorf("over the limit: %v", err)
	}
}
