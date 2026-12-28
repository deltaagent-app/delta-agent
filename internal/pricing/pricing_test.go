package pricing

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// catalogDoc is a models.dev document in miniature: a provider with an
// unexpected shape, a model without a cost, tiers and the older
// context_over_200k spelling.
const catalogDoc = `{
  "broken": "not a provider",
  "opencode-go": {"id": "opencode-go", "name": "OpenCode Go", "models": {
    "glm-5.3": {"id": "glm-5.3", "cost": {"input": 1.4, "output": 4.4, "cache_read": 0.26}},
    "kimi-k3.1-pro": {"cost": {"input": 2, "output": 10, "cache_read": 0.2, "cache_write": 2}},
    "free-model": {"cost": {"input": 0, "output": 0, "cache_read": 0}},
    "no-cost": {"id": "no-cost"},
    "odd-cost": {"cost": "free"}
  }},
  "openai": {"models": {
    "GPT-Tiered": {"cost": {"input": 2, "output": 10, "cache_read": 0.1, "cache_write": 2.5,
      "tiers": [{"input": 4, "output": 15, "cache_read": 0.2, "cache_write": 5, "tier": {"type": "context", "size": 272000}}],
      "context_over_200k": {"input": 99, "output": 99}}},
    "gpt-old-tier": {"cost": {"input": 3, "output": 15, "context_over_200k": {"input": 6, "output": 22.5}}},
    "o-plain": {"cost": {"input": 20, "output": 80}},
    "o-reasoning": {"cost": {"input": 1, "output": 4, "reasoning": 8}}
  }}
}`

func mustParse(t *testing.T, doc string) *Table {
	t.Helper()
	table, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return table
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestParseKeepsPricedModelsOnly(t *testing.T) {
	table := mustParse(t, catalogDoc)
	if got := table.Len(); got != 7 {
		t.Fatalf("Len = %d, want 7 (no-cost and odd-cost skipped)", got)
	}
	if _, ok := table.Lookup("opencode-go", "no-cost"); ok {
		t.Fatal("a model without a cost was priced")
	}
	if p, ok := table.Lookup("opencode-go", "free-model"); !ok || p.Cost(Tokens{Input: 1e6, Output: 1e6}, 0) != 0 {
		t.Fatalf("free model = %+v, %v; want priced at zero", p, ok)
	}
	if _, err := Parse([]byte(`{"x": {"models": {}}}`)); err == nil {
		t.Fatal("a catalog without prices parsed")
	}
	if _, err := Parse([]byte(`<html>`)); err == nil {
		t.Fatal("an HTML page parsed")
	}
}

// The costs OpenCode reported for these calls, recomputed from the same
// list prices: reasoning is charged at the output rate beside output.
func TestCostMatchesOpenCodesOwnFigures(t *testing.T) {
	table := mustParse(t, catalogDoc)
	glm, _ := table.Lookup("opencode-go", "glm-5.3")
	if got := glm.Cost(Tokens{Input: 27216, Output: 30075, CacheRead: 14591}, 0); !near(got, 0.17422606) {
		t.Fatalf("glm-5.3 cost = %v, want 0.17422606", got)
	}
	kimi, _ := table.Lookup("OpenCode-Go", "KIMI-K3.1-PRO")
	if got := kimi.Cost(Tokens{Input: 79, Output: 151, Reasoning: 59, CacheRead: 103680, CacheWrite: 1792}, 0); !near(got, 0.026578) {
		t.Fatalf("kimi-k3.1-pro cost = %v, want 0.026578", got)
	}
}

func TestPriceDefaultsAndTiers(t *testing.T) {
	table := mustParse(t, catalogDoc)

	// No cache or reasoning rate: cached input is plain input, reasoning is output.
	plain, _ := table.Lookup("openai", "o-plain")
	want := Rates{Input: 20, Output: 80, Reasoning: 80, CacheRead: 20, CacheWrite: 20}
	if plain.Rates != want || len(plain.Tiers) != 0 {
		t.Fatalf("o-plain = %+v, want %+v without tiers", plain, want)
	}
	reasoning, _ := table.Lookup("openai", "o-reasoning")
	if got := reasoning.Cost(Tokens{Output: 1e6, Reasoning: 1e6}, 0); !near(got, 12) {
		t.Fatalf("separate reasoning rate: cost = %v, want 12", got)
	}

	// tiers wins over context_over_200k, and applies past its size.
	tiered, ok := table.Lookup("openai", "gpt-tiered")
	if !ok || len(tiered.Tiers) != 1 || tiered.Tiers[0].Above != 272000 {
		t.Fatalf("gpt-tiered = %+v, %v", tiered, ok)
	}
	call := Tokens{Input: 1000, CacheRead: 1e6, Output: 100}
	if got := tiered.Cost(call, 200_000); !near(got, (1000*2+1e6*0.1+100*10)/1e6) {
		t.Fatalf("short prompt cost = %v", got)
	}
	if got := tiered.Cost(call, 300_000); !near(got, (1000*4+1e6*0.2+100*15)/1e6) {
		t.Fatalf("long prompt cost = %v", got)
	}

	// context_over_200k alone is a tier at 200,000 tokens whose cache rate
	// defaults to the tier's input.
	old, _ := table.Lookup("openai", "gpt-old-tier")
	if len(old.Tiers) != 1 || old.Tiers[0].Above != 200_000 || old.Tiers[0].CacheRead != 6 {
		t.Fatalf("gpt-old-tier = %+v", old)
	}
}

func TestLookupProviderPrefixedModel(t *testing.T) {
	table := mustParse(t, catalogDoc)
	if _, ok := table.Lookup("openrouter", "openai/o-plain"); !ok {
		t.Fatal("a provider-prefixed model id was not looked up under its provider")
	}
	if _, ok := table.Lookup("openai", ""); ok {
		t.Fatal("an empty model id was priced")
	}
	var none *Table
	if _, ok := none.Lookup("openai", "o-plain"); ok {
		t.Fatal("a nil table priced a model")
	}
}

func TestMarshalRoundTrips(t *testing.T) {
	table := mustParse(t, catalogDoc)
	data, err := table.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	again := mustParse(t, string(data))
	if again.Len() != table.Len() {
		t.Fatalf("round trip Len = %d, want %d", again.Len(), table.Len())
	}
	for _, m := range []struct{ provider, model string }{
		{"openai", "gpt-tiered"}, {"openai", "gpt-old-tier"}, {"opencode-go", "kimi-k3.1-pro"}, {"opencode-go", "free-model"},
	} {
		a, _ := table.Lookup(m.provider, m.model)
		b, ok := again.Lookup(m.provider, m.model)
		if !ok || a.Rates != b.Rates || len(a.Tiers) != len(b.Tiers) {
			t.Fatalf("%s/%s after round trip = %+v, want %+v", m.provider, m.model, b, a)
		}
	}
	data2, _ := again.Marshal()
	if string(data) != string(data2) {
		t.Fatal("Marshal is not stable")
	}
}

func TestOverLaysPricesOnABase(t *testing.T) {
	base := mustParse(t, `{"openai": {"models": {"a": {"cost": {"input": 1, "output": 1}}, "b": {"cost": {"input": 1, "output": 1}}}}}`)
	top := mustParse(t, `{"openai": {"models": {"b": {"cost": {"input": 2, "output": 2}}}}, "x": {"models": {"c": {"cost": {"input": 3, "output": 3}}}}}`)
	got := top.Over(base)
	if p, _ := got.Lookup("openai", "a"); p.Input != 1 {
		t.Fatalf("base-only model = %+v", p)
	}
	if p, _ := got.Lookup("openai", "b"); p.Input != 2 {
		t.Fatalf("overlaid model = %+v, want the top table's price", p)
	}
	if _, ok := got.Lookup("x", "c"); !ok || base.Len() != 2 {
		t.Fatal("Over lost a top-only model or changed its base")
	}
}

func TestEmbeddedSnapshotPricesAgentModels(t *testing.T) {
	table := Embedded()
	if table.Len() < 1000 {
		t.Fatalf("embedded snapshot holds %d models", table.Len())
	}
	for _, m := range []struct{ provider, model string }{
		{"openai", "gpt-5.5"}, {"opencode-go", "deepseek-v4.1-flash"}, {"anthropic", "claude-opus-4-5"},
		{"google", "gemini-helium"},
	} {
		if _, ok := table.Lookup(m.provider, m.model); !ok {
			t.Errorf("embedded snapshot has no price for %s/%s", m.provider, m.model)
		}
	}
	var nilCatalog *Catalog
	if nilCatalog.Table() != table {
		t.Fatal("a nil catalog does not price from the snapshot")
	}
}

func TestRefresherCachesAndInstallsTheCatalog(t *testing.T) {
	served := `{"openai": {"models": {"brand-new": {"cost": {"input": 7, "output": 9}}}}}`
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(served))
	}))
	t.Cleanup(srv.Close)

	cache := filepath.Join(t.TempDir(), "state", "pricing.json")
	catalog := NewCatalog()
	r := &Refresher{Catalog: catalog, URL: srv.URL, CachePath: cache, Client: srv.Client()}
	if !r.LoadCache().IsZero() {
		t.Fatal("LoadCache found a cache before one was written")
	}
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if p, ok := catalog.Lookup("openai", "brand-new"); !ok || p.Input != 7 {
		t.Fatalf("fetched model = %+v, %v", p, ok)
	}
	if _, ok := catalog.Lookup("openai", "gpt-5.5"); !ok {
		t.Fatal("the fetched catalog hid the snapshot's prices")
	}

	// A restart prices from the cache before any fetch.
	restarted := NewCatalog()
	written := (&Refresher{Catalog: restarted, CachePath: cache}).LoadCache()
	if written.IsZero() || time.Since(written) > time.Minute {
		t.Fatalf("LoadCache returned %v", written)
	}
	if _, ok := restarted.Lookup("openai", "brand-new"); !ok {
		t.Fatal("the cached catalog was not installed")
	}

	// A failed fetch keeps the table and the cache.
	status, served = http.StatusBadGateway, "oops"
	if err := r.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh accepted a 502")
	}
	status = http.StatusOK
	if err := r.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh accepted a body that is not a catalog")
	}
	if _, ok := catalog.Lookup("openai", "brand-new"); !ok {
		t.Fatal("a failed refresh dropped the prices in use")
	}
	if data, err := os.ReadFile(cache); err != nil || len(data) == 0 {
		t.Fatalf("cache after failed refreshes: %q, %v", data, err)
	}
}

func TestRefresherWithoutURLOnlyLoadsTheCache(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "pricing.json")
	if err := os.WriteFile(cache, []byte(`{"acme": {"models": {"m": {"cost": {"input": 1, "output": 2}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := NewCatalog()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	(&Refresher{Catalog: catalog, CachePath: cache}).Run(ctx) // returns at once
	if ctx.Err() != nil {
		t.Fatal("Run without a URL kept running")
	}
	if _, ok := catalog.Lookup("acme", "m"); !ok {
		t.Fatal("Run without a URL did not install the cache")
	}
}

func TestDisabledRefresherNeverFetches(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("disabled refresher contacted the catalogue")
		cancel()
	}))
	defer srv.Close()
	checked := false
	r := &Refresher{Catalog: NewCatalog(), URL: srv.URL, Enabled: func() bool { checked = true; cancel(); return false }}
	r.Run(ctx)
	if !checked {
		t.Fatal("initial refresh ignored the policy")
	}
}
