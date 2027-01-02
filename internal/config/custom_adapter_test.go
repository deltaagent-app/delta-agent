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

func TestCustomAgentACP(t *testing.T) {
	const only = `has no use with protocol "acp"`
	tests := []struct {
		name        string
		settings    string
		adapterFile string
		adapter     string
		want        string // the error, "" for none
	}{
		{name: "protocol", settings: `protocol = " ACP "`},
		{name: "native transcripts", settings: "protocol = \"acp\"\ntranscripts = \"native\""},
		{name: "model flag", settings: "protocol = \"acp\"\nmodel_flag = \"--model\""},
		{name: "goose preset", settings: `preset = "goose"`},
		{name: "copilot preset", settings: `preset = "copilot"`},
		{name: "JSON adapter", adapterFile: "adapter.json", adapter: `{"kind":"mycli","protocol":"acp"}`},
		{name: "TOML adapter", adapterFile: "adapter.toml", adapter: "kind = \"mycli\"\nprotocol = \"acp\"\n"},
		{name: "unknown protocol", settings: `protocol = "mcp"`, want: `protocol "mcp" must be "terminal" or "acp"`},
		{name: "terminal transcripts", settings: "protocol = \"acp\"\ntranscripts = \"terminal\"", want: `transcripts must be "native" or unset`},
		{name: "old transcripts", settings: "protocol = \"acp\"\ntranscripts = \"acp\"", want: `transcripts must be "terminal" or "native", got "acp"`},
		{name: "format alone", settings: `transcript = {format = "acp"}`, want: `transcript.format "acp" needs protocol "acp"`},
		{name: "resume args", settings: "protocol = \"acp\"\nresume_args = [\"--resume\"]", want: "launch.resume_args " + only},
		{name: "session flag", settings: "protocol = \"acp\"\nsession_id_flag = \"--session\"", want: "launch.session_id_flag " + only},
		{name: "dialog", settings: "protocol = \"acp\"\ndialog = {allow_labels = [\"Yes\"]}", want: "dialog " + only},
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
			cfg, err := Load(cfgPath)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Load error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ca, _ := cfg.CustomAgent("mycli")
			if spec := ca.AdapterSpec(); !spec.IsACP() || !spec.HasResume() || !spec.HasApprovals() || ca.Transcripts != "native" {
				t.Fatalf("agent = %+v", ca)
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
