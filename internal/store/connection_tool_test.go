package store

import (
	"context"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestConnectionTools(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	see := func(tools ...model.ConnectionTool) {
		t.Helper()
		if err := s.SeeConnectionTools(ctx, "p", "c", tools); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]model.ConnectionTool {
		t.Helper()
		rows, err := s.ConnectionTools(ctx, "p", "c")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]model.ConnectionTool{}
		for _, r := range rows {
			out[r.Tool] = r
		}
		return out
	}
	see(model.ConnectionTool{Tool: "a", Seen: "1", Description: "d", SaysReads: true}, model.ConnectionTool{Tool: "b", Seen: "1"})
	if got := read()["a"]; got.Setting != model.ToolUnset || got.Reads || !got.SaysReads || got.Description != "d" || got.SeenAt == nil {
		t.Errorf("a new tool = %+v", got)
	}
	if err := s.DecideConnectionTools(ctx, "p", "c", "", []model.ConnectionTool{{Tool: "a", Setting: model.ToolAllow, Reads: true, Decided: "1"}}); err != nil {
		t.Fatal(err)
	}
	// The server changes a and drops b: the decision stays with the old form.
	see(model.ConnectionTool{Tool: "a", Seen: "2"})
	got := read()
	if a := got["a"]; a.Setting != model.ToolAllow || a.Decided != "1" || a.Seen != "2" || a.DecidedAt == nil {
		t.Errorf("a changed tool = %+v", a)
	}
	if _, there := got["b"]; there {
		t.Error("a tool that is gone and undecided stays")
	}
	see()
	if a, there := read()["a"]; !there || a.Seen != "" {
		t.Errorf("a decided tool that is gone = %+v, %v", a, there)
	}
	if other, err := s.ConnectionTools(ctx, "q", "c"); err != nil || len(other) != 0 {
		t.Errorf("another project sees %+v, %v", other, err)
	}
}
