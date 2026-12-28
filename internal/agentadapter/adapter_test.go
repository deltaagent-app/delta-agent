package agentadapter

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuiltinSpecsAndPresetsValidate(t *testing.T) {
	builtins := BuiltinSpecs()
	if len(builtins) < 4 {
		t.Fatalf("expected at least 4 built-in specs, got %d", len(builtins))
	}
	for _, s := range builtins {
		if err := s.Validate(); err != nil {
			t.Errorf("builtin %q invalid: %v", s.Kind, err)
		}
	}
	presets := Presets()
	for _, name := range []string{"gemini", "goose", "copilot", "amp", "aider"} {
		p, ok := Preset(name)
		if !ok {
			t.Errorf("missing preset %q", name)
			continue
		}
		if err := p.Validate(); err != nil {
			t.Errorf("preset %q invalid: %v", name, err)
		}
	}
	if len(presets) < 5 {
		t.Fatalf("expected at least 5 presets, got %d", len(presets))
	}
}

func TestSpecValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		spec Spec
	}{
		{"bad kind", Spec{Kind: "Bad!"}},
		{"bad protocol", Spec{Kind: "foo", Protocol: "grpc"}},
		{"bad format", Spec{Kind: "foo", Transcript: TranscriptSpec{Format: "xml"}}},
		{"jsonl without template", Spec{Kind: "foo", Transcript: TranscriptSpec{Format: "jsonl"}}},
		{"bad dialog layout", Spec{Kind: "foo", Dialog: DialogSpec{Layout: "grid"}}},
		{"bad status regex", Spec{Kind: "foo", Status: StatusSpec{Working: []string{"["}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.spec.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestSessionIDFromArgs(t *testing.T) {
	spec := LaunchSpec{
		ResumeArgs:     []string{"--resume"},
		SessionIDFlag:  "--session-id",
		SessionIDFlags: []string{"-r"},
	}
	if got := SessionIDFromArgs(spec, []string{"--session-id", "abc-123"}); got != "abc-123" {
		t.Fatalf("got %q, want abc-123", got)
	}
	if got := SessionIDFromArgs(spec, []string{"--resume=xyz-789"}); got != "xyz-789" {
		t.Fatalf("got %q, want xyz-789", got)
	}
	if got := SessionIDFromArgs(spec, []string{"-r", "short-1"}); got != "short-1" {
		t.Fatalf("got %q, want short-1", got)
	}
	if got := SessionIDFromArgs(spec, []string{"--resume", "--other"}); got != "" {
		t.Fatalf("got %q, want empty when next token is flag", got)
	}
	// Positional subcommand (e.g. codex resume <id>).
	pos := LaunchSpec{ResumeArgs: []string{"resume"}}
	if got := SessionIDFromArgs(pos, []string{"resume", "sess-42"}); got != "sess-42" {
		t.Fatalf("got %q, want sess-42", got)
	}
}

func TestResolveTranscriptPath(t *testing.T) {
	path, err := ResolveTranscriptPath("{{home}}/.myagent/{{repo_slug}}/{{session_id}}.jsonl", "/tmp/home", "", "/work/repo", "s1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := filepath.Clean("/tmp/home/.myagent/-work-repo/s1.jsonl")
	if path != want {
		t.Fatalf("got %q, want %q", path, want)
	}
	if _, err := ResolveTranscriptPath("{{home}}/{{session_id}}.jsonl", "/tmp/home", "", "", "../escape"); err == nil {
		t.Fatal("expected traversal error")
	}
}

func TestStatusMatcherAndRuntimeRegistry(t *testing.T) {
	kind := "test-status-matcher"
	t.Cleanup(func() { UnregisterRuntime(kind) })

	spec := Spec{
		Kind: kind,
		Status: StatusSpec{
			Skip:         []string{`^\[help\]`},
			Blocked:      []string{`(?i)allow once`},
			Working:      []string{`(?i)thinking\.\.\.`},
			Idle:         []string{`^>\s*$`},
			TitleWorking: `^\* `,
		},
	}
	if err := RegisterRuntime(spec); err != nil {
		t.Fatalf("RegisterRuntime: %v", err)
	}
	if state, _, _, ok := MatchStatus(kind, []string{"Thinking..."}, ""); !ok || state != StatusWorking {
		t.Fatalf("working = (%q, %v), want (%q, true)", state, ok, StatusWorking)
	}
	if state, _, _, ok := MatchStatus(kind, []string{"Thinking...", "Allow once?"}, ""); !ok || state != StatusBlocked {
		t.Fatalf("blocked precedence = (%q, %v), want (%q, true)", state, ok, StatusBlocked)
	}
	if _, skip, _, ok := MatchStatus(kind, []string{"[help] keys"}, ""); !ok || !skip {
		t.Fatalf("skip = (%v, %v), want (true, true)", skip, ok)
	}
	if state, _, _, ok := MatchStatus(kind, []string{">"}, ""); !ok || state != StatusIdle {
		t.Fatalf("idle = (%q, %v), want (%q, true)", state, ok, StatusIdle)
	}
	if state, _, _, ok := MatchStatus(kind, []string{"output"}, "* running"); !ok || state != StatusWorking {
		t.Fatalf("title working = (%q, %v), want (%q, true)", state, ok, StatusWorking)
	}
}

func TestLoadJSONFileAndMergeSpec(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "myagent.json")
	raw := `{
		"kind": "myagent",
		"label": "My Agent",
		"binary": "myagent",
		"launch": {"resume_args": ["--resume"], "model_flag": "--model"},
		"transcript": {"format": "jsonl", "path_template": "{{home}}/.myagent/{{session_id}}.jsonl"},
		"dialog": {"layout": "list", "allow_labels": ["Allow"]}
	}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadJSONFile(path)
	if err != nil {
		t.Fatalf("LoadJSONFile: %v", err)
	}
	if !loaded.HasNativeTranscript() || !loaded.HasResume() || !loaded.HasApprovals() || !loaded.HasModelSelection() {
		t.Fatalf("loaded capabilities missing: %+v", loaded)
	}
	merged := MergeSpec(Spec{Kind: "myagent", Label: "Override"}, loaded)
	if merged.Label != "Override" {
		t.Fatalf("label = %q, want Override", merged.Label)
	}
	if !reflect.DeepEqual(merged.Launch.ResumeArgs, []string{"--resume"}) {
		t.Fatalf("resume args lost on merge: %+v", merged.Launch.ResumeArgs)
	}
	if strings.Contains(merged.Transcript.PathTemplate, "wrong") {
		t.Fatal("unexpected path template")
	}
}
