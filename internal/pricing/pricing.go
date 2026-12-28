// Package pricing turns token counts into a USD cost from the list prices
// models.dev publishes, the catalog OpenCode itself prices from.
//
// Claude Code reports a cost of its own. Codex and Antigravity CLI report
// tokens only, and OpenCode reports zero for models it reaches through a
// subscription (OpenCode Go, a ChatGPT or Claude login). Pricing their tokens
// at list price gives every agent the same measure: what the work would cost
// through the API.
package pricing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Rates are USD per million tokens.
type Rates struct {
	Input      float64
	Output     float64
	Reasoning  float64
	CacheRead  float64
	CacheWrite float64
}

// Tier replaces the base rates for a call whose prompt holds more than Above
// tokens (long-context pricing).
type Tier struct {
	Above int64
	Rates
}

// Price is one model's list price. Tiers are ascending by Above.
type Price struct {
	Rates
	Tiers []Tier
}

// Tokens is token accounting in disjoint counters: Input excludes cached
// input and Output excludes reasoning, as OpenCode records them. Codex's
// overlapping counters must be split before they are priced.
type Tokens struct {
	Input      int64
	Output     int64
	Reasoning  int64
	CacheRead  int64
	CacheWrite int64
}

// Add returns the counter-wise sum of t and u.
func (t Tokens) Add(u Tokens) Tokens {
	return Tokens{
		Input:      t.Input + u.Input,
		Output:     t.Output + u.Output,
		Reasoning:  t.Reasoning + u.Reasoning,
		CacheRead:  t.CacheRead + u.CacheRead,
		CacheWrite: t.CacheWrite + u.CacheWrite,
	}
}

// Rest returns what t holds beyond u, counter by counter and never below zero.
func (t Tokens) Rest(u Tokens) Tokens {
	return Tokens{
		Input:      max(t.Input-u.Input, 0),
		Output:     max(t.Output-u.Output, 0),
		Reasoning:  max(t.Reasoning-u.Reasoning, 0),
		CacheRead:  max(t.CacheRead-u.CacheRead, 0),
		CacheWrite: max(t.CacheWrite-u.CacheWrite, 0),
	}
}

// Prompt is the call's prompt size: all input, cached or not.
func (t Tokens) Prompt() int64 { return t.Input + t.CacheRead + t.CacheWrite }

// RatesFor returns the rates of a call whose prompt holds prompt tokens.
func (p Price) RatesFor(prompt int64) Rates {
	r := p.Rates
	for _, tier := range p.Tiers {
		if prompt > tier.Above {
			r = tier.Rates
		}
	}
	return r
}

// Cost prices t as the usage of calls whose prompt held prompt tokens. Pass
// zero for an aggregate whose calls are unknown: it takes the base rates.
func (p Price) Cost(t Tokens, prompt int64) float64 {
	r := p.RatesFor(prompt)
	return (float64(t.Input)*r.Input +
		float64(t.Output)*r.Output +
		float64(t.Reasoning)*r.Reasoning +
		float64(t.CacheRead)*r.CacheRead +
		float64(t.CacheWrite)*r.CacheWrite) / 1e6
}

// Table holds the list prices of every priced model, by provider and model id
// as models.dev names them.
type Table struct {
	models map[string]map[string]devCost
}

// Len counts the priced models.
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	n := 0
	for _, models := range t.models {
		n += len(models)
	}
	return n
}

// Lookup returns the price of model at provider. Both are matched without
// regard to case. A model id written as "<provider>/<model>" is also looked
// up under that provider.
func (t *Table) Lookup(provider, model string) (Price, bool) {
	if t == nil {
		return Price{}, false
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return Price{}, false
	}
	if c, ok := t.models[provider][model]; ok {
		return c.price(), true
	}
	if p, m, ok := strings.Cut(model, "/"); ok && p != "" && m != "" {
		if c, ok := t.models[p][m]; ok {
			return c.price(), true
		}
	}
	return Price{}, false
}

// Over returns a table holding base's prices with t's in their place where
// both price a model. Neither table changes.
func (t *Table) Over(base *Table) *Table {
	out := &Table{models: map[string]map[string]devCost{}}
	for _, src := range []*Table{base, t} {
		if src == nil {
			continue
		}
		for provider, models := range src.models {
			dst := out.models[provider]
			if dst == nil {
				dst = make(map[string]devCost, len(models))
				out.models[provider] = dst
			}
			for id, c := range models {
				dst[id] = c
			}
		}
	}
	return out
}

// errNoPrices reports a catalog that priced nothing: an error page or a
// document of another shape, never a usable table.
var errNoPrices = errors.New("pricing: catalog prices no model")

// Parse reads a models.dev catalog (api.json, or the compact form Marshal
// writes). It is forgiving: a provider or model of an unexpected shape is
// skipped, and so is a model without an input or output price.
func Parse(data []byte) (*Table, error) {
	var providers map[string]json.RawMessage
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, fmt.Errorf("pricing: parse catalog: %w", err)
	}
	t := &Table{models: map[string]map[string]devCost{}}
	for providerID, raw := range providers {
		var provider struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(raw, &provider) != nil {
			continue
		}
		providerID = strings.ToLower(strings.TrimSpace(providerID))
		for modelID, rawModel := range provider.Models {
			var m struct {
				Cost *devCost `json:"cost"`
			}
			if json.Unmarshal(rawModel, &m) != nil || m.Cost == nil || !m.Cost.priced() {
				continue
			}
			models := t.models[providerID]
			if models == nil {
				models = map[string]devCost{}
				t.models[providerID] = models
			}
			models[strings.ToLower(strings.TrimSpace(modelID))] = *m.Cost
		}
	}
	if t.Len() == 0 {
		return nil, errNoPrices
	}
	return t, nil
}

// Marshal writes t in models.dev's shape with nothing but the prices, which
// Parse reads back to the same table. Providers and models are sorted and
// each model has a line of its own, so a regenerated snapshot diffs by model.
func (t *Table) Marshal() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	if t != nil {
		providers := make([]string, 0, len(t.models))
		for id := range t.models {
			providers = append(providers, id)
		}
		sort.Strings(providers)
		for i, provider := range providers {
			if i > 0 {
				b.WriteString(",")
			}
			key, err := json.Marshal(provider)
			if err != nil {
				return nil, err
			}
			b.WriteString("\n")
			b.Write(key)
			b.WriteString(":{\"models\":{")
			models := t.models[provider]
			ids := make([]string, 0, len(models))
			for id := range models {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for j, id := range ids {
				if j > 0 {
					b.WriteString(",")
				}
				key, err := json.Marshal(id)
				if err != nil {
					return nil, err
				}
				cost, err := json.Marshal(models[id])
				if err != nil {
					return nil, err
				}
				b.WriteString("\n")
				b.Write(key)
				b.WriteString(":{\"cost\":")
				b.Write(cost)
				b.WriteString("}")
			}
			b.WriteString("}}")
		}
	}
	b.WriteString("\n}")
	return b.Bytes(), nil
}

// devRates are one set of models.dev cost fields. Absent fields stay nil so
// the defaults apply when a price is built, not when it is stored.
type devRates struct {
	Input      *float64 `json:"input,omitempty"`
	Output     *float64 `json:"output,omitempty"`
	Reasoning  *float64 `json:"reasoning,omitempty"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
}

// devTier is a models.dev tier: rates for calls past a context size.
type devTier struct {
	devRates
	Tier struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
}

// devCost is a model's models.dev cost object. context_over_200k is the
// older spelling of a single tier at 200,000 tokens.
type devCost struct {
	devRates
	Tiers    []devTier `json:"tiers,omitempty"`
	Over200K *devRates `json:"context_over_200k,omitempty"`
}

func (c devCost) priced() bool { return c.Input != nil || c.Output != nil }

// price builds the model's Price. A missing reasoning rate is the output
// rate; a missing cache rate is the input rate, so cached input without a
// listed discount is charged as plain input.
func (c devCost) price() Price {
	p := Price{Rates: c.rates(Rates{})}
	for _, tier := range c.Tiers {
		if tier.Tier.Type != "context" || tier.Tier.Size <= 0 {
			continue
		}
		p.Tiers = append(p.Tiers, Tier{Above: tier.Tier.Size, Rates: tier.rates(p.Rates)})
	}
	if len(p.Tiers) == 0 && c.Over200K != nil {
		p.Tiers = []Tier{{Above: 200_000, Rates: c.Over200K.rates(p.Rates)}}
	}
	sort.SliceStable(p.Tiers, func(i, j int) bool { return p.Tiers[i].Above < p.Tiers[j].Above })
	return p
}

// rates resolves r, taking base's input and output where r has none.
func (r devRates) rates(base Rates) Rates {
	in := value(r.Input, base.Input)
	out := value(r.Output, base.Output)
	return Rates{
		Input:      in,
		Output:     out,
		Reasoning:  value(r.Reasoning, out),
		CacheRead:  value(r.CacheRead, in),
		CacheWrite: value(r.CacheWrite, in),
	}
}

func value(v *float64, fallback float64) float64 {
	if v == nil || *v < 0 {
		return fallback
	}
	return *v
}
