// Package agentproposal reads the agents a model proposes for a project in
// Agent mode, out of the text it answered with:
//
//	{"summary":"…","agents":[{"name":"…","purpose":"…","instructions":"…",
//	  "autonomy":"ask","model":{"family":"opus","effort":"high"},"reason":"…"}]}
//
// Reading is forgiving: the object may stand in a code block or between
// prose, an agent with a field of the wrong type is dropped without the
// others, and unknown fields are ignored. That is also why a proposal cannot
// link a project, share an agent or name an account: there is no field for
// it here. The last object that holds an agent wins.
//
// The package never writes anything. What it returns is a suggestion that a
// person approves.
package agentproposal

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxAgents bounds one proposal: more is a list of roles, not a choice.
	MaxAgents = 6

	maxSummary      = 600
	maxName         = 60
	maxPurpose      = 240
	maxReason       = 400
	maxInstructions = 6000
	// minInstructions drops an entry copied from the example, whose fields
	// are dots.
	minInstructions = 20
	// maxObjects bounds the objects tried in one text.
	maxObjects = 200
)

// Agent is one proposed agent.
type Agent struct {
	Name, Purpose, Instructions, Reason string
	// Ask is true when it puts every change to the person first. Anything
	// else that was proposed, Autopilot too, is Manage.
	Ask bool
	// Family is a line of models without its brand prefix ("opus"), empty
	// for no preference. An exact version is read as its family.
	Family string
	// Effort is as proposed, in lower case; the caller knows the levels.
	Effort string
}

// Proposal is what one answer proposes.
type Proposal struct {
	Summary string
	Agents  []Agent
}

// Parse returns the last proposal in text; ok is false when none holds an
// agent that can be used.
func Parse(text string) (p Proposal, ok bool) {
	for range maxObjects {
		start := strings.IndexByte(text, '{')
		if start < 0 {
			break
		}
		text = text[start:]
		// A decoder stops at the end of the object, so a code block inside
		// the instructions does not cut it short.
		dec := json.NewDecoder(strings.NewReader(text))
		var raw struct {
			Summary loose             `json:"summary"`
			Agents  []json.RawMessage `json:"agents"`
		}
		if dec.Decode(&raw) != nil {
			text = text[1:]
			continue
		}
		text = text[dec.InputOffset():]
		if agents := readAgents(raw.Agents); len(agents) > 0 {
			p, ok = Proposal{Summary: clip(oneLine(string(raw.Summary)), maxSummary), Agents: agents}, true
		}
	}
	return p, ok
}

func readAgents(list []json.RawMessage) []Agent {
	var out []Agent
	seen := map[string]bool{}
	for _, raw := range list {
		if len(out) == MaxAgents {
			break
		}
		var in struct {
			Name         string          `json:"name"`
			Purpose      loose           `json:"purpose"`
			Role         loose           `json:"role"`
			Instructions string          `json:"instructions"`
			Reason       loose           `json:"reason"`
			Why          loose           `json:"why"`
			Autonomy     loose           `json:"autonomy"`
			Model        json.RawMessage `json:"model"`
			Effort       loose           `json:"effort"`
		}
		if json.Unmarshal(raw, &in) != nil {
			continue
		}
		a := Agent{
			Name:         clip(oneLine(in.Name), maxName),
			Purpose:      clip(oneLine(string(first(in.Purpose, in.Role))), maxPurpose),
			Instructions: clip(strings.TrimSpace(in.Instructions), maxInstructions),
			Reason:       clip(oneLine(string(first(in.Reason, in.Why))), maxReason),
			Ask:          strings.EqualFold(strings.TrimSpace(string(in.Autonomy)), "ask"),
		}
		a.Family, a.Effort = readModel(in.Model, string(in.Effort))
		if utf8.RuneCountInString(a.Name) < 2 || utf8.RuneCountInString(a.Instructions) < minInstructions || seen[Key(a.Name)] {
			continue
		}
		seen[Key(a.Name)] = true
		out = append(out, a)
	}
	return out
}

// loose is a string that reads as empty when the model wrote something else
// there, for the fields an agent can do without.
type loose string

func (t *loose) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		*t = loose(s)
	}
	return nil
}

var familyRE = regexp.MustCompile(`^(?:claude-|gpt-(?:[0-9.]+-)?)?([a-z]+)(?:-[0-9a-z.\[\]-]*|,newest)?$`)

// readModel takes a family and an effort from {"family","effort"} or from
// the model's name alone.
func readModel(raw json.RawMessage, effort string) (family, level string) {
	var name loose
	var in struct {
		Family loose `json:"family"`
		Name   loose `json:"name"`
		Effort loose `json:"effort"`
	}
	if json.Unmarshal(raw, &in) == nil {
		name = first(in.Family, in.Name)
		effort = string(first(in.Effort, loose(effort)))
	} else {
		_ = json.Unmarshal(raw, &name)
	}
	m := familyRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(string(name))))
	if m == nil {
		return "", ""
	}
	return m[1], strings.ToLower(strings.TrimSpace(effort))
}

// Key is the form of a name in which two agents are the same one.
func Key(name string) string { return strings.ToLower(oneLine(name)) }

func first(list ...loose) loose {
	for _, s := range list {
		if strings.TrimSpace(string(s)) != "" {
			return s
		}
	}
	return ""
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most n runes.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}
