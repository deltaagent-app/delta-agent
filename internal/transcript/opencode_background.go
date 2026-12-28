package transcript

import (
	"encoding/json"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// OpenCode (v2 storage) runs a shell tool call with background: true as a
// background shell. The assistant row's tool state then carries the shell id
// in metadata.shellID with metadata.status "running", and OpenCode appends a
// synthetic row with metadata.source "shell" and the same shellID when the
// shell ends.
type opencodeBackground struct {
	backgroundTracker
}

type opencodeBackgroundRow struct {
	Metadata struct {
		Source  string `json:"source"`
		ShellID string `json:"shellID"`
	} `json:"metadata"`
	Content []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		State *struct {
			Input struct {
				Command     string `json:"command"`
				Description string `json:"description"`
				Background  bool   `json:"background"`
			} `json:"input"`
			Metadata struct {
				ShellID string `json:"shellID"`
				Status  string `json:"status"`
			} `json:"metadata"`
		} `json:"state"`
	} `json:"content"`
}

// observe feeds one consumed session_message row to the tracker.
func (b *opencodeBackground) observe(typ, data string, at time.Time) {
	if typ != "assistant" && typ != "synthetic" {
		return
	}
	if !strings.Contains(data, "shellID") {
		return
	}
	var row opencodeBackgroundRow
	if err := json.Unmarshal([]byte(data), &row); err != nil {
		return
	}
	if typ == "synthetic" {
		if row.Metadata.Source == "shell" {
			b.end(row.Metadata.ShellID)
		}
		return
	}
	for _, c := range row.Content {
		if c.Type != "tool" || c.State == nil || c.State.Metadata.ShellID == "" {
			continue
		}
		if !c.State.Input.Background && c.State.Metadata.Status != "running" {
			continue
		}
		if c.State.Metadata.Status != "" && c.State.Metadata.Status != "running" {
			continue
		}
		b.start(model.BackgroundJob{
			ID:          c.State.Metadata.ShellID,
			Kind:        model.BackgroundShell,
			Command:     strings.TrimSpace(c.State.Input.Command),
			Description: strings.TrimSpace(c.State.Input.Description),
			StartedAt:   at,
		}, time.Time{})
	}
}
