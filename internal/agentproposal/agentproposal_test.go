package agentproposal

import (
	"fmt"
	"strings"
	"testing"
)

const long = "Review every change for mistakes before it ships."

func agent(name string, more string) string {
	return fmt.Sprintf(`{"name":%q,"instructions":%q%s}`, name, long, more)
}

func proposal(agents ...string) string {
	return `{"summary":"Two people","agents":[` + strings.Join(agents, ",") + `]}`
}

func names(p Proposal) string {
	out := []string{}
	for _, a := range p.Agents {
		out = append(out, a.Name)
	}
	return strings.Join(out, ",")
}

func TestParseFindsTheProposal(t *testing.T) {
	good := proposal(agent("Reviewer", ""), agent("Writer", ""))
	for what, c := range map[string]struct{ text, want string }{
		"alone":            {good, "Reviewer,Writer"},
		"in a code block":  {"Here it is.\n```json\n" + good + "\n```\nTell me what to change.", "Reviewer,Writer"},
		"the last one":     {proposal(agent("Old", "")) + "\nor rather\n" + good, "Reviewer,Writer"},
		"before a broken":  {good + "\n```json\n{\"agents\":[{\"name\":\n```", "Reviewer,Writer"},
		"after a stray {":  {"Use {braces} like so {: " + good, "Reviewer,Writer"},
		"an empty after":   {good + `{"agents":[]}`, "Reviewer,Writer"},
		"one entry broken": {proposal(`{"name":7}`, `"text"`, agent("Writer", "")), "Writer"},
		"twice the name":   {proposal(agent("Writer", ""), agent(" writer ", "")), "Writer"},
		"code inside":      {proposal(`{"name":"Coder","instructions":"Answer with ` + "```go\\nfunc main() {}\\n```" + ` blocks."}`), "Coder"},
		"loose fields":     {proposal(agent("Writer", `,"purpose":3,"reason":["x"],"autonomy":null,"model":7,"effort":{}`)), "Writer"},
	} {
		p, ok := Parse(c.text)
		if !ok || names(p) != c.want {
			t.Errorf("%s: %v %q, want %q", what, ok, names(p), c.want)
		}
	}
}

func TestParseRefusesWhatHoldsNoAgent(t *testing.T) {
	for _, text := range []string{
		"", "I cannot help with that.", "{", `{"agents":[]}`, `{"agents":"none"}`, `{"agents":{"name":"x"}}`, `[1,2]`,
		proposal(`{"name":"…","purpose":"…","instructions":"…","reason":"…"}`),
		proposal(`{"name":"","instructions":"` + long + `"}`),
		`{"agents":[` + agent("Cut", ""),
		strings.Repeat("{", 5000),
	} {
		if p, ok := Parse(text); ok || len(p.Agents) > 0 {
			t.Errorf("%.40q gave %+v", text, p)
		}
	}
}

func TestParseKeepsToItsFields(t *testing.T) {
	p, ok := Parse(proposal(
		agent("Reviewer", `,"role":"Reads  every\nchange","why":"You said it is live","autonomy":"ASK","model":{"family":"Claude-Opus","effort":"High","account":"work"}`),
		agent("Releaser", `,"autonomy":"autopilot","model":"claude-sonnet-4-5","effort":"low","shared":true,"project_ids":["prj_other"]`),
		agent("Helper", `,"autonomy":"everything","model":{"family":"opus,newest;x"},"effort":"high"`),
	))
	want := []Agent{
		{Name: "Reviewer", Purpose: "Reads every change", Reason: "You said it is live", Ask: true, Family: "opus", Effort: "high"},
		{Name: "Releaser", Family: "sonnet", Effort: "low"},
		{Name: "Helper"},
	}
	if !ok || p.Summary != "Two people" || len(p.Agents) != len(want) {
		t.Fatalf("%v %+v", ok, p)
	}
	for i := range want {
		want[i].Instructions = long
		if p.Agents[i] != want[i] {
			t.Errorf("agent %d: %+v, want %+v", i, p.Agents[i], want[i])
		}
	}
}

func TestParseBoundsWhatItKeeps(t *testing.T) {
	var many []string
	for i := range MaxAgents + 3 {
		many = append(many, agent(fmt.Sprintf("Agent %d", i), ""))
	}
	many[0] = fmt.Sprintf(`{"name":%q,"purpose":%q,"instructions":%q,"reason":%q}`,
		strings.Repeat("é", 200), strings.Repeat("é", 2000), strings.Repeat("é", 20000), strings.Repeat("é", 2000))
	p, ok := Parse(proposal(many...))
	if !ok || len(p.Agents) != MaxAgents {
		t.Fatalf("%v, %d agents", ok, len(p.Agents))
	}
	for what, c := range map[string][2]int{
		"name": {len(p.Agents[0].Name), maxName}, "purpose": {len(p.Agents[0].Purpose), maxPurpose},
		"instructions": {len(p.Agents[0].Instructions), maxInstructions}, "reason": {len(p.Agents[0].Reason), maxReason},
	} {
		if c[0] != 2*c[1] {
			t.Errorf("%s holds %d bytes, want %d", what, c[0], 2*c[1])
		}
	}
}
