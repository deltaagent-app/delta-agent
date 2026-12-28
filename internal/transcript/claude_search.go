package transcript

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

// claudeSearchTool is the only tool a search step may have or use. The
// provider runs it: the CLI fetches nothing from this machine for it.
const claudeSearchTool = "WebSearch"

// maxSearchHits bounds the results kept of one step.
const maxSearchHits = 60

// SearchHit is one page a web search found.
type SearchHit struct{ Title, URL string }

// ClaudeSearch is what a search step did, complete or not.
type ClaudeSearch struct {
	Queries []string
	Hits    []SearchHit
	// Reply is the step's final text; "" when it did not finish.
	Reply string
	Usage *model.Usage
}

// ReadClaudeSearch reads a --print stream whose only tool is WebSearch. As
// in ReadClaudeTurn the advertised surface is checked before anything else
// counts, and any other tool use ends the read. More than maxQueries
// searches do too. On an error the queries and hits read so far still
// return: a step that ran out of time is not worth nothing, and it cost
// something, which its calls so far say at prices.
func ReadClaudeSearch(r io.Reader, prices *pricing.Catalog, maxQueries int, onQuery func(string)) (out ClaudeSearch, err error) {
	calls := claudeStreamCalls{prices: prices}
	defer func() { out.Usage = calls.usage() }()
	var name string
	seen := map[string]bool{}
	s := bufio.NewScanner(io.LimitReader(r, 8<<20))
	s.Buffer(nil, 2<<20)
	for s.Scan() {
		var f struct {
			Type, Subtype, Model, Result string
			Tools                        []string
			Servers                      []json.RawMessage `json:"mcp_servers"`
			Error                        bool              `json:"is_error"`
			Cost                         float64           `json:"total_cost_usd"`
			Usage                        *claudeMessageUsage
			Event                        json.RawMessage
			Message                      struct{ Content json.RawMessage }
			ToolResult                   json.RawMessage `json:"tool_use_result"`
		}
		if json.Unmarshal(s.Bytes(), &f) != nil {
			return out, ErrClaudeStream
		}
		if f.Type == "system" && f.Subtype == "init" {
			if name != "" || f.Model == "" || len(f.Tools) != 1 || f.Tools[0] != claudeSearchTool || f.Servers == nil || len(f.Servers) > 0 {
				return out, ErrClaudeStream
			}
			name = f.Model
			continue
		}
		if f.Type == "stream_event" && name != "" {
			calls.event(f.Event)
		}
		if f.Type != "assistant" && f.Type != "user" && f.Type != "result" {
			continue
		}
		if name == "" {
			return out, ErrClaudeStream
		}
		switch f.Type {
		case "assistant":
			var blocks []struct {
				Type, Name string
				Input      struct{ Query string }
			}
			_ = json.Unmarshal(f.Message.Content, &blocks)
			for _, b := range blocks {
				if !strings.Contains(b.Type, "tool") {
					continue
				}
				if b.Type != "tool_use" || b.Name != claudeSearchTool || len(out.Queries) == maxQueries {
					return out, ErrClaudeStream
				}
				if q := strings.TrimSpace(b.Input.Query); q != "" {
					out.Queries = append(out.Queries, q)
					onQuery(q)
				}
			}
			calls.assistant(s.Bytes())
		case "user":
			for _, h := range searchHits(f.ToolResult, f.Message.Content) {
				if !seen[h.URL] && len(out.Hits) < maxSearchHits {
					seen[h.URL] = true
					out.Hits = append(out.Hits, h)
				}
			}
		case "result":
			if f.Usage != nil {
				calls.final = claudeResultUsage(name, f.Usage, f.Cost)
			}
			if f.Error || f.Subtype != "success" || strings.TrimSpace(f.Result) == "" {
				return out, ErrClaudeStream
			}
			out.Reply = f.Result
			return out, nil
		}
	}
	if s.Err() == nil && name == "" {
		return out, ErrClaudeNoInit
	}
	return out, ErrClaudeStream
}

// searchHits reads the pages one search returned: from the structured
// result, or without one from the "Links: [...]" line of the text the model
// reads.
func searchHits(structured, content json.RawMessage) []SearchHit {
	var hits []SearchHit
	add := func(list []SearchHit) {
		for _, h := range list {
			if strings.HasPrefix(h.URL, "http://") || strings.HasPrefix(h.URL, "https://") {
				hits = append(hits, h)
			}
		}
	}
	var res struct{ Results []json.RawMessage }
	if json.Unmarshal(structured, &res) == nil {
		for _, raw := range res.Results {
			// The other elements are the search's own words.
			var part struct{ Content []SearchHit }
			if json.Unmarshal(raw, &part) == nil {
				add(part.Content)
			}
		}
	}
	if len(hits) > 0 {
		return hits
	}
	var blocks []struct{ Content string }
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	for _, b := range blocks {
		for line := range strings.Lines(b.Content) {
			if list, ok := strings.CutPrefix(line, "Links: "); ok {
				var found []SearchHit
				if json.Unmarshal([]byte(list), &found) == nil {
					add(found)
				}
			}
		}
	}
	return hits
}

// claudeResultUsage is the usage a stream's final record reports.
func claudeResultUsage(name string, u *claudeMessageUsage, cost float64) *model.Usage {
	usage := &model.Usage{Model: name, Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens, CostUSD: cost}
	if d := u.OutputTokensDetails; d != nil {
		usage.Reasoning = d.ThinkingTokens
	}
	return usage
}
