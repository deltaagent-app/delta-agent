package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCustomAgentPresetAndAdapterFile(t *testing.T) {
	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "custom.json")
	rawJSON := `{
		"kind": "mycli",
		"label": "My CLI",
		"binary": "mycli",
		"launch": {"resume_args": ["--resume"], "model_flag": "--model"},
		"transcript": {"format": "jsonl", "path_template": "{{home}}/.mycli/{{session_id}}.jsonl"},
		"dialog": {"layout": "list", "allow_labels": ["Allow once"]}
	}`
	if err := os.WriteFile(adapterPath, []byte(rawJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	tomlCfg := `
[[agents.custom]]
kind = "gemini"
binary = "gemini"
preset = "gemini"

[[agents.custom]]
kind = "goose"
binary = "goose"
protocol = "acp"

[[agents.custom]]
kind = "mycli"
binary = "mycli"
adapter_file = "` + filepath.ToSlash(adapterPath) + `"
`
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(tomlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	gem, ok := cfg.CustomAgent("gemini")
	if !ok {
		t.Fatal("missing gemini custom agent")
	}
	if gem.Transcripts != "native" || !gem.AdapterSpec().HasNativeTranscript() || !gem.AdapterSpec().HasApprovals() {
		t.Fatalf("unexpected gemini config: %+v", gem)
	}

	goose, ok := cfg.CustomAgent("goose")
	if !ok {
		t.Fatal("missing goose custom agent")
	}
	if !goose.AdapterSpec().IsACP() || !goose.AdapterSpec().HasResume() || !goose.AdapterSpec().HasApprovals() {
		t.Fatalf("unexpected goose config: %+v", goose)
	}

	mycli, ok := cfg.CustomAgent("mycli")
	if !ok {
		t.Fatal("missing mycli custom agent")
	}
	if mycli.Transcripts != "native" || mycli.ModelFlag != "--model" || mycli.Label != "My CLI" {
		t.Fatalf("unexpected mycli config: %+v", mycli)
	}
}

func TestCustomAgentCloneDeepCopiesAdapterFields(t *testing.T) {
	cfg := Defaults()
	cfg.Agents.Custom = []CustomAgent{{
		Kind:       "gemini",
		Binary:     "gemini",
		Preset:     "gemini",
		ResumeArgs: []string{"--resume"},
	}}
	cloned := cfg.Clone()
	cloned.Agents.Custom[0].ResumeArgs[0] = "--changed"
	if cfg.Agents.Custom[0].ResumeArgs[0] != "--resume" {
		t.Fatal("Clone did not deep copy ResumeArgs")
	}
}
