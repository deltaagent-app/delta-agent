package termhost

import (
	"encoding/json"
	"strconv"
	"sync"
	"testing"
)

// TestSnapshotDuringRename lists workspaces while another call renames one.
// The label is written under h.mu, so the race detector flags a snapshot that
// reads it after letting go of the lock.
func TestSnapshotDuringRename(t *testing.T) {
	p, _ := verdictPane("claude")
	h := p.host
	p.workspaceID, p.tabID = "w1", "w1:t1"
	h.workspaces = []*workspace{{id: "w1", label: "1", number: 1, pane: p}}

	const rounds = 200
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range rounds {
			params := json.RawMessage(`{"workspace_id":"w1","label":"l` + strconv.Itoa(i) + `"}`)
			if _, err := h.workspaceRename(params); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range rounds {
		snap := h.snapshot()
		if len(snap.Workspaces) != 1 || snap.Workspaces[0].Label == "" {
			t.Fatalf("snapshot workspaces = %+v", snap.Workspaces)
		}
		if _, err := h.dispatch(t.Context(), "workspace.list", nil); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if got := h.snapshot().Workspaces[0].Label; got != "l"+strconv.Itoa(rounds-1) {
		t.Errorf("label after the renames = %q", got)
	}
}
