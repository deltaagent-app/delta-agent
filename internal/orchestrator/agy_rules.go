package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// keepAgyRules adds the person's own Antigravity permission rules to the ones
// a mode passes in --settings. The CLI (1.6.6) takes each list there (ask,
// deny) in place of the same list in settings.json, so without this a mode
// that adds one rule would switch off every rule of that kind the person
// wrote. Lists the mode does not set stay the CLI's to read.
//
// A settings file that is there but cannot be read fails the start: the run
// would otherwise go without rules nobody knows are missing. h is nil for a
// runner of an older build, which cannot read it.
func (o *Orchestrator) keepAgyRules(ctx context.Context, h *host, run model.Run, args []string) ([]string, error) {
	if run.AgentKind != transcript.AgentAgy {
		return args, nil
	}
	at := -1
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--settings" {
			at = i + 1
		}
	}
	if at < 0 {
		return args, nil
	}
	var mode struct {
		Permissions map[string][]string `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(args[at]), &mode); err != nil {
		return nil, fmt.Errorf("the mode's Antigravity settings: %w", err)
	}
	if len(mode.Permissions) == 0 {
		return args, nil
	}
	if h == nil {
		o.log.Warn("the runner is too old to read Antigravity's own permission rules; the mode's replace them",
			"task", run.TaskID, "runner", run.RunnerID)
		return args, nil
	}
	home, err := o.agentHomeOn(ctx, h)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	raw, err := h.readFile(ctx, path, claudeSettingsMax)
	if errors.Is(err, fs.ErrNotExist) {
		return args, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Antigravity's own permission rules: %w", err)
	}
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return args, nil
	}
	var own struct {
		Permissions map[string]json.RawMessage `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &own); err != nil {
		return nil, fmt.Errorf("read Antigravity's own permission rules in %s: %w", path, err)
	}
	changed := false
	for list, rules := range mode.Permissions {
		if len(own.Permissions[list]) == 0 {
			continue
		}
		var mine []string
		if err := json.Unmarshal(own.Permissions[list], &mine); err != nil {
			return nil, fmt.Errorf("read Antigravity's own %s rules in %s: %w", list, path, err)
		}
		for _, r := range mine {
			if !contains(rules, r) {
				rules, changed = append(rules, r), true
			}
		}
		mode.Permissions[list] = rules
	}
	if !changed {
		return args, nil
	}
	var all map[string]any
	if err := json.Unmarshal([]byte(args[at]), &all); err != nil {
		return nil, err
	}
	all["permissions"] = mode.Permissions
	merged, err := json.Marshal(all)
	if err != nil {
		return nil, err
	}
	out := append([]string(nil), args...)
	out[at] = string(merged)
	return out, nil
}
