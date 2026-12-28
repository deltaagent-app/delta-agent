package agentadapter

// BuiltinSpecs returns the canonical adapter descriptors for the built-in
// agent platforms in display order.
func BuiltinSpecs() []Spec {
	return []Spec{
		{
			Kind:     "claude",
			Label:    "Claude Code",
			Binary:   "claude",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"--resume"},
				SessionIDFlag:  "--session-id",
				SessionIDFlags: []string{"--session-id", "--resume", "-r"},
				ModelFlag:      "--model",
				EffortFlag:     "--effort",
				Efforts:        []string{"low", "medium", "high", "xhigh", "max"},
			},
			Dialog: DialogSpec{
				Layout:      "list",
				AllowLabels: []string{"Yes"},
			},
		},
		{
			Kind:     "codex",
			Label:    "Codex",
			Binary:   "codex",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"resume"},
				SessionIDFlags: []string{"resume"},
				ModelFlag:      "-m",
			},
			Dialog: DialogSpec{
				Layout:      "list",
				AllowLabels: []string{"Yes, proceed", "Allow"},
			},
		},
		{
			Kind:     "opencode",
			Label:    "OpenCode",
			Binary:   "opencode",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"--session"},
				SessionIDFlags: []string{"--session", "-s"},
			},
			Dialog: DialogSpec{
				Layout:      "buttons",
				AllowLabels: []string{"Allow once"},
			},
		},
		{
			Kind:     "agy",
			Label:    "Antigravity CLI",
			Binary:   "agy",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"--conversation"},
				SessionIDFlags: []string{"--conversation", "--resume", "-r"},
				ModelFlag:      "--model",
				EffortFlag:     "--effort",
				Efforts:        []string{"none", "low", "medium", "high", "xhigh", "max"},
			},
		},
	}
}

// BuiltinSpec looks up one built-in descriptor by kind.
func BuiltinSpec(kind string) (Spec, bool) {
	for _, s := range BuiltinSpecs() {
		if s.Kind == kind {
			return s, true
		}
	}
	return Spec{}, false
}

// Presets returns ready-to-use declarative adapter specifications for popular
// community coding CLIs. Users can reference or customize these via
// [[agents.custom]] or adapter_file without modifying Delta Agent's source code.
func Presets() []Spec {
	return []Spec{
		{
			Kind:     "gemini",
			Label:    "Gemini CLI",
			Binary:   "gemini",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"--resume"},
				SessionIDFlags: []string{"--resume", "-r"},
				ModelFlag:      "--model",
			},
			Transcript: TranscriptSpec{
				Format:         TranscriptFormatJSONL,
				PathTemplate:   "{{home}}/.gemini/tmp/{{repo_hash}}/chats/{{session_id}}.jsonl",
				SessionGlob:    "{{home}}/.gemini/tmp/{{repo_hash}}/chats/*.jsonl",
				RoleField:      "type",
				ContentField:   "content",
				TimestampField: "timestamp",
				IDField:        "id",
				ToolNameField:  "toolCall.name",
				ToolInputField: "toolCall.args",
				ModelField:     "model",
				RoleMap: map[string]string{
					"user":   "user",
					"gemini": "assistant",
					"info":   "system",
				},
				Usage: UsageSpec{
					InputTokens:     "tokens.input",
					OutputTokens:    "tokens.output",
					CacheReadTokens: "tokens.cached",
				},
			},
			Status: StatusSpec{
				Working: []string{`(?i)esc to cancel`, `^\s*[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]\s`},
				Blocked: []string{`(?i)allow once`, `(?i)apply this change\?`, `(?i)allow execution\?`},
				Idle:    []string{`^\s*>\s*$`},
			},
			Dialog: DialogSpec{
				Layout:      "list",
				AllowLabels: []string{"Yes, allow once", "Allow once"},
			},
		},
		{
			Kind:     "goose",
			Label:    "Goose",
			Binary:   "goose",
			Args:     []string{"acp"},
			Protocol: ProtocolACP,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"session", "--resume", "--session-id"},
				SessionIDFlags: []string{"--session-id"},
				ModelFlag:      "--model",
			},
		},
		{
			Kind:     "copilot",
			Label:    "GitHub Copilot CLI",
			Binary:   "copilot",
			Args:     []string{"--acp"},
			Protocol: ProtocolACP,
			Launch: LaunchSpec{
				ModelFlag: "--model",
			},
		},
		{
			Kind:     "amp",
			Label:    "Amp",
			Binary:   "amp",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ResumeArgs:     []string{"threads", "continue"},
				SessionIDFlags: []string{"continue"},
			},
			Status: StatusSpec{
				Working: []string{`(?i)thinking\.\.\.`, `^\s*[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]\s`},
				Blocked: []string{`(?i)approve\?`, `(?i)allow\?`},
				Idle:    []string{`^\s*>\s*$`},
			},
			Dialog: DialogSpec{
				Layout:      "list",
				AllowLabels: []string{"Allow", "Yes"},
			},
		},
		{
			Kind:     "aider",
			Label:    "Aider",
			Binary:   "aider",
			Protocol: ProtocolTerminal,
			Launch: LaunchSpec{
				ModelFlag: "--model",
			},
			Status: StatusSpec{
				Blocked: []string{`(?i)\(Y\)es/\(N\)o`},
				Idle:    []string{`^>\s*$`, `^[a-zA-Z0-9._-]+>\s*$`},
			},
			Dialog: DialogSpec{
				Layout:      "buttons",
				AllowLabels: []string{"Yes", "Y"},
			},
		},
	}
}

// Preset looks up a community preset spec by kind.
func Preset(kind string) (Spec, bool) {
	for _, s := range Presets() {
		if s.Kind == kind {
			return s.Clone(), true
		}
	}
	return Spec{}, false
}
