// Package modules is the catalogue of Delta Agent's optional feature modules.
// A module groups features a person may not use: switched off, it
// disappears from the rail and the dialogs, its instructions are not sent to
// agents, it gives agents nothing (connections) and it starts no work
// (subtasks, schedules, triggers). Nothing is deleted, and the HTTP API
// still answers.
//
// The core never switches off: the dashboard, tasks, approvals, the
// conversation and terminal, the queue, worktrees and settings.
//
// The global set is config.toml's [modules] enabled (a live setting); a
// project can turn any module on or off for itself. The package is stdlib
// only, so config and the orchestrator both import it.
package modules

import (
	"slices"
	"strings"
)

// Module keys. They are stored in config.toml, settings overrides and project
// rows, so a key never changes once shipped.
const (
	Issues = "issues"
	// Fleet is the Subtasks module. The key outlived the Fleet page and the
	// named agents it was named for: stored choices keep deciding whether tasks
	// are told how to hand work to a subtask and subtask blocks start work.
	Fleet       = "fleet"
	Library     = "library"
	Artifacts   = "artifacts"
	BakeOffs    = "bake_offs"
	Automations = "automations"
	Connections = "connections"
	GitReview   = "git_review"
	Insights    = "insights"
)

// Module describes one switchable module for the settings page and the
// first-run setup.
type Module struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Description says what the module shows, in a sentence. The web panel
	// shows its own copy of Label, Description and Agents from its message
	// catalogue (modules.label.*, modules.description.*, modules.agents.* in
	// web/src/i18n/messages/en.json), so they translate: keep the two in step.
	Description string `json:"description"`
	// Agents says what switching it off changes for agents; empty when it
	// changes nothing they are taught or given.
	Agents string `json:"agents,omitempty"`
	// Starter marks the modules a new install starts with.
	Starter bool `json:"starter,omitempty"`
}

var catalog = []Module{
	{
		Key:         Issues,
		Label:       "Issues",
		Description: "A backlog of work items that outlive their tasks: triage, the board, and sync with GitHub, GitLab, Linear or Jira Cloud.",
		Agents:      "Agents are told the issue a task works on and how to file follow-up work as a delta-agent:issue block.",
	},
	{
		Key:         Fleet,
		Label:       "Subtasks",
		Description: "Parts of a task that its agent hands to runs of their own, followed under Subtasks on the task page.",
		Agents:      "Agents are told how to hand work to a subtask; subtask blocks start work.",
	},
	{
		Key:         Library,
		Label:       "Library",
		Description: "Skills, memories, rubrics, checks and learnings that shape what agents know before they start.",
		Agents:      "Pinned memories, the skills and memories a brief picks and the settings a schedule or trigger keeps are composed into the context.",
	},
	{
		Key:         Artifacts,
		Label:       "Artifacts",
		Description: "Deliverables agents publish as pages, documents, slide decks, boards or images, and briefs that reference them.",
		Agents:      "Every task is taught how to publish an artifact, and the type guides are written to its folder.",
	},
	{
		Key:         BakeOffs,
		Label:       "Bake-offs",
		Description: "Send one brief to two or three agent configurations and keep the best result.",
	},
	{
		Key:         Automations,
		Label:       "Automations",
		Description: "Schedules and inbound triggers that start tasks without you. While off, they do not fire.",
	},
	{
		Key:         Connections,
		Label:       "Connections & secrets",
		Description: "MCP servers and APIs connected to agents, and the project's shared secrets.",
		Agents:      "Connections are loaded into each run and listed in its context, with the names of the project's secrets.",
	},
	{
		Key:         GitReview,
		Label:       "Git review",
		Description: "The Branches and Pull requests pages, and opening a pull or merge request from a task.",
		Starter:     true,
	},
	{
		Key:         Insights,
		Label:       "Insights",
		Description: "Cost, throughput and agent comparisons over time.",
	},
}

// Catalog returns every module in display order. The slice is a copy.
func Catalog() []Module {
	return slices.Clone(catalog)
}

// Keys returns every module key in display order.
func Keys() []string {
	out := make([]string, len(catalog))
	for i, m := range catalog {
		out[i] = m.Key
	}
	return out
}

// Known reports whether key names a module.
func Known(key string) bool {
	for _, m := range catalog {
		if m.Key == key {
			return true
		}
	}
	return false
}

// Starter returns the modules a new install starts with, in display order.
func Starter() []string {
	var out []string
	for _, m := range catalog {
		if m.Starter {
			out = append(out, m.Key)
		}
	}
	return out
}

// Normalize trims, deduplicates and orders keys by the catalogue. The first
// unknown key is returned with ok false.
func Normalize(keys []string) (out []string, unknown string, ok bool) {
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if !Known(key) {
			return nil, key, false
		}
		seen[key] = true
	}
	out = []string{}
	for _, m := range catalog {
		if seen[m.Key] {
			out = append(out, m.Key)
		}
	}
	return out, "", true
}

// Set is an effective module set. The zero value has every module off.
type Set struct {
	on map[string]bool
}

// All is the set with every module on.
func All() Set { return NewSet(Keys()) }

// NewSet returns the set of keys; unknown keys are ignored.
func NewSet(keys []string) Set {
	s := Set{on: make(map[string]bool, len(keys))}
	for _, key := range keys {
		if Known(key) {
			s.on[key] = true
		}
	}
	return s
}

// On reports whether module key is on.
func (s Set) On(key string) bool { return s.on[key] }

// Keys lists the modules that are on, in display order.
func (s Set) Keys() []string {
	out := []string{}
	for _, m := range catalog {
		if s.on[m.Key] {
			out = append(out, m.Key)
		}
	}
	return out
}

// With applies a project's overrides: true turns a module on, false off.
// Unknown keys are ignored.
func (s Set) With(overrides map[string]bool) Set {
	out := Set{on: make(map[string]bool, len(catalog))}
	for key, on := range s.on {
		out.on[key] = on
	}
	for key, on := range overrides {
		if Known(key) {
			out.on[key] = on
		}
	}
	return out
}
