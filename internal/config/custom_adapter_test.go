package config

import (
	"os"
	"path/filepath"
	"strings"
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
kind = "mycli"
binary = "mycli"
protocol = "terminal"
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

	mycli, ok := cfg.CustomAgent("mycli")
	if !ok {
		t.Fatal("missing mycli custom agent")
	}
	if mycli.Transcripts != "native" || mycli.ModelFlag != "--model" || mycli.Label != "My CLI" {
		t.Fatalf("unexpected mycli config: %+v", mycli)
	}
}

func TestCustomAgentRejectsACP(t *testing.T) {
	tests := []struct {
		name        string
		settings    string
		adapterFile string
		adapter     string
		want        string
	}{
		{
			name:     "protocol",
			settings: `protocol = " ACP "`,
			want:     `protocol "acp" must be "terminal"`,
		},
		{
			name:     "transcripts",
			settings: `transcripts = "acp"`,
			want:     `transcripts must be "terminal" or "native", got "acp"`,
		},
		{
			name:     "transcript format",
			settings: `transcript = {format = "acp"}`,
			want:     `transcript.format "acp" must be "jsonl" or empty`,
		},
		{
			name:     "goose preset",
			settings: `preset = "goose"`,
			want:     `unknown preset "goose"`,
		},
		{
			name:     "copilot preset",
			settings: `preset = "copilot"`,
			want:     `unknown preset "copilot"`,
		},
		{
			name:        "JSON adapter",
			adapterFile: "adapter.json",
			adapter:     `{"kind":"mycli","protocol":"acp"}`,
			want:        `protocol "acp" must be "terminal"`,
		},
		{
			name:        "TOML adapter",
			adapterFile: "adapter.toml",
			adapter:     "kind = \"mycli\"\nprotocol = \"acp\"\n",
			want:        `protocol "acp" must be "terminal"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			settings := tc.settings
			if tc.adapterFile != "" {
				adapterPath := filepath.Join(dir, tc.adapterFile)
				if err := os.WriteFile(adapterPath, []byte(tc.adapter), 0o600); err != nil {
					t.Fatal(err)
				}
				settings = `adapter_file = "` + filepath.ToSlash(adapterPath) + `"`
			}
			cfgPath := filepath.Join(dir, "config.toml")
			raw := "[[agents.custom]]\nkind = \"mycli\"\nbinary = \"mycli\"\n" + settings + "\n"
			if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(cfgPath); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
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
