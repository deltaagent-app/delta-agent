// Package agentadapter defines the declarative specification and shared
// runtime helpers for pluggable coding-agent adapters.
//
// This package is stdlib-only so config, termhost, prompt, transcript, runner
// and orchestrator can all share one adapter description without import cycles.
package agentadapter

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// How Delta Agent and the agent talk.
const (
	// ProtocolTerminal is through the agent's own screen.
	ProtocolTerminal = "terminal"
	// ProtocolACP is over the Agent Client Protocol, on stdin and stdout.
	ProtocolACP = "acp"
)

// Declarative transcript formats.
const (
	TranscriptFormatNone  = ""
	TranscriptFormatJSONL = "jsonl"
	TranscriptFormatACP   = "acp"
)

// Spec is the declarative descriptor for one agent CLI adapter. It can be
// defined in code (built-ins and presets), inline in [[agents.custom]], or
// loaded from a standalone JSON/TOML adapter file.
type Spec struct {
	Kind         string         `toml:"kind" json:"kind"`
	Label        string         `toml:"label,omitempty" json:"label,omitempty"`
	Binary       string         `toml:"binary,omitempty" json:"binary,omitempty"`
	Args         []string       `toml:"args,omitempty" json:"args,omitempty"`
	Protocol     string         `toml:"protocol,omitempty" json:"protocol,omitempty"`
	Capabilities []string       `toml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Launch       LaunchSpec     `toml:"launch,omitempty" json:"launch,omitempty"`
	Transcript   TranscriptSpec `toml:"transcript,omitempty" json:"transcript,omitempty"`
	Status       StatusSpec     `toml:"status,omitempty" json:"status,omitempty"`
	Dialog       DialogSpec     `toml:"dialog,omitempty" json:"dialog,omitempty"`
}

// LaunchSpec describes how a CLI is launched, resumed, configured for
// model/effort, and how its session id is passed or extracted from argv.
type LaunchSpec struct {
	// ResumeArgs is the static prefix before the session id (e.g. ["--resume"]).
	ResumeArgs []string `toml:"resume_args,omitempty" json:"resume_args,omitempty"`
	// SessionIDFlag, when set, passes a Platform-chosen UUID on fresh starts
	// (e.g. "--session-id").
	SessionIDFlag string `toml:"session_id_flag,omitempty" json:"session_id_flag,omitempty"`
	// SessionIDFlags lists flags or subcommand prefixes whose following token
	// carries the session id (used by SessionIDFromArgs).
	SessionIDFlags []string `toml:"session_id_flags,omitempty" json:"session_id_flags,omitempty"`
	// ModelFlag passes the selected model id (e.g. "--model", "-m").
	ModelFlag string `toml:"model_flag,omitempty" json:"model_flag,omitempty"`
	// EffortFlag passes the selected reasoning effort (e.g. "--effort").
	EffortFlag string `toml:"effort_flag,omitempty" json:"effort_flag,omitempty"`
	// Efforts optionally restricts valid EffortFlag values.
	Efforts []string `toml:"efforts,omitempty" json:"efforts,omitempty"`
	// ExtraArgs are appended on every launch.
	ExtraArgs []string `toml:"extra_args,omitempty" json:"extra_args,omitempty"`
}

// TranscriptSpec describes where a declarative adapter finds its native
// transcript and how records map into Delta Agent messages and usage totals.
type TranscriptSpec struct {
	Format string `toml:"format,omitempty" json:"format,omitempty"`
	// PathTemplate locates a session log file. Supports {{home}},
	// {{config_dir}}, {{repo_path}}, {{repo_slug}}, {{repo_hash}} and
	// {{session_id}}, plus a leading ~.
	PathTemplate string `toml:"path_template,omitempty" json:"path_template,omitempty"`
	// SessionGlob is an optional filepath.Glob pattern (same placeholders,
	// without requiring {{session_id}}) scanned by prompt-based discovery.
	SessionGlob string `toml:"session_glob,omitempty" json:"session_glob,omitempty"`

	RoleField       string `toml:"role_field,omitempty" json:"role_field,omitempty"`
	ContentField    string `toml:"content_field,omitempty" json:"content_field,omitempty"`
	KindField       string `toml:"kind_field,omitempty" json:"kind_field,omitempty"`
	TimestampField  string `toml:"timestamp_field,omitempty" json:"timestamp_field,omitempty"`
	IDField         string `toml:"id_field,omitempty" json:"id_field,omitempty"`
	SessionIDField  string `toml:"session_id_field,omitempty" json:"session_id_field,omitempty"`
	ToolNameField   string `toml:"tool_name_field,omitempty" json:"tool_name_field,omitempty"`
	ToolInputField  string `toml:"tool_input_field,omitempty" json:"tool_input_field,omitempty"`
	ToolOutputField string `toml:"tool_output_field,omitempty" json:"tool_output_field,omitempty"`
	ModelField      string `toml:"model_field,omitempty" json:"model_field,omitempty"`

	Usage UsageSpec `toml:"usage,omitempty" json:"usage,omitempty"`

	// RoleMap normalizes agent-specific role strings to user|assistant|system.
	RoleMap map[string]string `toml:"role_map,omitempty" json:"role_map,omitempty"`
	// KindMap normalizes agent-specific kind/type strings to
	// text|thinking|tool_call|tool_result|status.
	KindMap map[string]string `toml:"kind_map,omitempty" json:"kind_map,omitempty"`
}

// UsageSpec maps JSON dot-paths in a transcript record to usage figures.
type UsageSpec struct {
	InputTokens      string `toml:"input_tokens,omitempty" json:"input_tokens,omitempty"`
	OutputTokens     string `toml:"output_tokens,omitempty" json:"output_tokens,omitempty"`
	CacheReadTokens  string `toml:"cache_read_tokens,omitempty" json:"cache_read_tokens,omitempty"`
	CacheWriteTokens string `toml:"cache_write_tokens,omitempty" json:"cache_write_tokens,omitempty"`
	CostUSD          string `toml:"cost_usd,omitempty" json:"cost_usd,omitempty"`
	ContextUsed      string `toml:"context_used,omitempty" json:"context_used,omitempty"`
	ContextLimit     string `toml:"context_limit,omitempty" json:"context_limit,omitempty"`
}

// HasFields reports whether any usage dot-path is configured.
func (u UsageSpec) HasFields() bool {
	return u.InputTokens != "" || u.OutputTokens != "" ||
		u.CacheReadTokens != "" || u.CacheWriteTokens != "" ||
		u.CostUSD != "" || u.ContextUsed != "" || u.ContextLimit != ""
}

// StatusSpec defines regex-based status detection rules for the built-in
// terminal host.
type StatusSpec struct {
	Working      []string `toml:"working,omitempty" json:"working,omitempty"`
	Blocked      []string `toml:"blocked,omitempty" json:"blocked,omitempty"`
	Idle         []string `toml:"idle,omitempty" json:"idle,omitempty"`
	Skip         []string `toml:"skip,omitempty" json:"skip,omitempty"`
	TitleWorking string   `toml:"title_working,omitempty" json:"title_working,omitempty"`
	TitleIdle    string   `toml:"title_idle,omitempty" json:"title_idle,omitempty"`
}

// IsEmpty reports whether no status regex rules are set.
func (s StatusSpec) IsEmpty() bool {
	return len(s.Working) == 0 && len(s.Blocked) == 0 && len(s.Idle) == 0 &&
		len(s.Skip) == 0 && s.TitleWorking == "" && s.TitleIdle == ""
}

// DialogSpec describes how an agent's approval dialog options are recognized.
type DialogSpec struct {
	// Layout is "list" (default) or "buttons".
	Layout string `toml:"layout,omitempty" json:"layout,omitempty"`
	// AllowLabels lists exact labels for the agent's allow-once option.
	AllowLabels []string `toml:"allow_labels,omitempty" json:"allow_labels,omitempty"`
	// CommandPrefix marks a single-line command in the dialog context.
	CommandPrefix string `toml:"command_prefix,omitempty" json:"command_prefix,omitempty"`
	// EditPrefix marks a file path being edited in the dialog context.
	EditPrefix string `toml:"edit_prefix,omitempty" json:"edit_prefix,omitempty"`
	// MCPPrefix marks an MCP tool call line in the dialog context.
	MCPPrefix string `toml:"mcp_prefix,omitempty" json:"mcp_prefix,omitempty"`
}

// IsEmpty reports whether no dialog rules are configured.
func (d DialogSpec) IsEmpty() bool {
	return d.Layout == "" && len(d.AllowLabels) == 0 &&
		d.CommandPrefix == "" && d.EditPrefix == "" && d.MCPPrefix == ""
}

var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Normalize trims strings and fills safe defaults without mutating s.
func (s Spec) Normalize() Spec {
	out := s.Clone()
	out.Kind = strings.TrimSpace(out.Kind)
	out.Label = strings.TrimSpace(out.Label)
	if out.Label == "" {
		out.Label = out.Kind
	}
	out.Binary = strings.TrimSpace(out.Binary)
	out.Protocol = strings.ToLower(strings.TrimSpace(out.Protocol))
	if out.Protocol == "" {
		out.Protocol = ProtocolTerminal
	}
	out.Transcript.Format = strings.ToLower(strings.TrimSpace(out.Transcript.Format))
	out.Transcript.PathTemplate = strings.TrimSpace(out.Transcript.PathTemplate)
	out.Transcript.SessionGlob = strings.TrimSpace(out.Transcript.SessionGlob)
	if out.Protocol == ProtocolACP && out.Transcript.Format == TranscriptFormatNone {
		out.Transcript.Format = TranscriptFormatACP
	}
	out.Dialog.Layout = strings.ToLower(strings.TrimSpace(out.Dialog.Layout))
	out.Dialog.AllowLabels = trimSlice(out.Dialog.AllowLabels)
	out.Launch.SessionIDFlag = strings.TrimSpace(out.Launch.SessionIDFlag)
	out.Launch.SessionIDFlags = trimSlice(out.Launch.SessionIDFlags)
	out.Launch.ResumeArgs = trimSlice(out.Launch.ResumeArgs)
	out.Launch.ModelFlag = strings.TrimSpace(out.Launch.ModelFlag)
	out.Launch.EffortFlag = strings.TrimSpace(out.Launch.EffortFlag)
	out.Launch.Efforts = trimLowerSlice(out.Launch.Efforts)
	out.Capabilities = trimSlice(out.Capabilities)
	return out
}

// Clone returns a deep copy of s.
func (s Spec) Clone() Spec {
	out := s
	if s.Args != nil {
		out.Args = append([]string(nil), s.Args...)
	}
	if s.Capabilities != nil {
		out.Capabilities = append([]string(nil), s.Capabilities...)
	}
	if s.Launch.ResumeArgs != nil {
		out.Launch.ResumeArgs = append([]string(nil), s.Launch.ResumeArgs...)
	}
	if s.Launch.SessionIDFlags != nil {
		out.Launch.SessionIDFlags = append([]string(nil), s.Launch.SessionIDFlags...)
	}
	if s.Launch.Efforts != nil {
		out.Launch.Efforts = append([]string(nil), s.Launch.Efforts...)
	}
	if s.Launch.ExtraArgs != nil {
		out.Launch.ExtraArgs = append([]string(nil), s.Launch.ExtraArgs...)
	}
	if s.Transcript.RoleMap != nil {
		out.Transcript.RoleMap = make(map[string]string, len(s.Transcript.RoleMap))
		for k, v := range s.Transcript.RoleMap {
			out.Transcript.RoleMap[k] = v
		}
	}
	if s.Transcript.KindMap != nil {
		out.Transcript.KindMap = make(map[string]string, len(s.Transcript.KindMap))
		for k, v := range s.Transcript.KindMap {
			out.Transcript.KindMap[k] = v
		}
	}
	if s.Status.Working != nil {
		out.Status.Working = append([]string(nil), s.Status.Working...)
	}
	if s.Status.Blocked != nil {
		out.Status.Blocked = append([]string(nil), s.Status.Blocked...)
	}
	if s.Status.Idle != nil {
		out.Status.Idle = append([]string(nil), s.Status.Idle...)
	}
	if s.Status.Skip != nil {
		out.Status.Skip = append([]string(nil), s.Status.Skip...)
	}
	if s.Dialog.AllowLabels != nil {
		out.Dialog.AllowLabels = append([]string(nil), s.Dialog.AllowLabels...)
	}
	return out
}

// Validate checks that s is well-formed and all configured regexes compile.
func (s Spec) Validate() error {
	n := s.Normalize()
	if !kindRE.MatchString(n.Kind) {
		return fmt.Errorf("agentadapter: kind %q must match [a-z][a-z0-9_-]{0,31}", n.Kind)
	}
	switch n.Protocol {
	case ProtocolTerminal:
	case ProtocolACP:
		if err := n.validateACP(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("agentadapter[%s]: protocol %q must be %q or %q", n.Kind, n.Protocol, ProtocolTerminal, ProtocolACP)
	}
	switch n.Transcript.Format {
	case TranscriptFormatNone, TranscriptFormatJSONL:
	case TranscriptFormatACP:
		if !n.IsACP() {
			return fmt.Errorf("agentadapter[%s]: transcript.format %q needs protocol %q", n.Kind, TranscriptFormatACP, ProtocolACP)
		}
	default:
		return fmt.Errorf("agentadapter[%s]: transcript.format %q must be %q or empty", n.Kind, n.Transcript.Format, TranscriptFormatJSONL)
	}
	if n.Transcript.Format == TranscriptFormatJSONL && n.Transcript.PathTemplate == "" && n.Transcript.SessionGlob == "" {
		return fmt.Errorf("agentadapter[%s]: transcript.format %q requires path_template or session_glob", n.Kind, n.Transcript.Format)
	}
	if n.Dialog.Layout != "" && n.Dialog.Layout != "list" && n.Dialog.Layout != "buttons" {
		return fmt.Errorf("agentadapter[%s]: dialog.layout %q must be \"list\" or \"buttons\"", n.Kind, n.Dialog.Layout)
	}
	if !n.Status.IsEmpty() {
		if _, err := CompileStatus(n.Status); err != nil {
			return fmt.Errorf("agentadapter[%s]: %w", n.Kind, err)
		}
	}
	return nil
}

// validateACP refuses what only an agent in a terminal has: over ACP the
// protocol opens and resumes the session, and Delta Agent keeps its log.
func (s Spec) validateACP() error {
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"launch.resume_args", len(s.Launch.ResumeArgs) > 0},
		{"launch.session_id_flag", s.Launch.SessionIDFlag != ""},
		{"transcript.path_template", s.Transcript.PathTemplate != ""},
		{"transcript.session_glob", s.Transcript.SessionGlob != ""},
		{"status", !s.Status.IsEmpty()},
		{"dialog", !s.Dialog.IsEmpty()},
	} {
		if f.set {
			return fmt.Errorf("agentadapter[%s]: %s has no use with protocol %q: remove it", s.Kind, f.name, ProtocolACP)
		}
	}
	if s.Transcript.Format != TranscriptFormatACP {
		return fmt.Errorf("agentadapter[%s]: transcript.format %q does not go with protocol %q", s.Kind, s.Transcript.Format, ProtocolACP)
	}
	return nil
}

// IsACP reports whether the agent is driven over the Agent Client Protocol.
func (s Spec) IsACP() bool {
	return strings.EqualFold(strings.TrimSpace(s.Protocol), ProtocolACP)
}

// HasNativeTranscript reports whether the adapter supplies a structured
// transcript reader: a declarative JSONL one, or ACP.
func (s Spec) HasNativeTranscript() bool {
	return s.IsACP() || strings.EqualFold(strings.TrimSpace(s.Transcript.Format), TranscriptFormatJSONL)
}

// HasResume reports whether the adapter can resume a previous session.
func (s Spec) HasResume() bool {
	return s.IsACP() || len(s.Launch.ResumeArgs) > 0
}

// HasApprovals reports whether the adapter can recognize and answer approval
// dialogs: over ACP, or using Dialog.AllowLabels.
func (s Spec) HasApprovals() bool {
	return s.IsACP() || len(s.Dialog.AllowLabels) > 0
}

// TakesModel reports whether a task may name the agent's model: with a flag,
// or over ACP, where the agent may list the models of its session.
func (s Spec) TakesModel() bool {
	return s.IsACP() || strings.TrimSpace(s.Launch.ModelFlag) != ""
}

// HasModelSelection reports whether the agent takes a model or an effort.
func (s Spec) HasModelSelection() bool {
	return s.TakesModel() || strings.TrimSpace(s.Launch.EffortFlag) != ""
}

// ResumeArgsFor returns the resume CLI args for sessionID, or nil when the
// adapter has no resume sequence or sessionID is empty.
func (s Spec) ResumeArgsFor(sessionID string) []string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(s.Launch.ResumeArgs) == 0 {
		return nil
	}
	args := make([]string, 0, len(s.Launch.ResumeArgs)+1)
	args = append(args, s.Launch.ResumeArgs...)
	return append(args, sessionID)
}

// SessionIDFromArgs extracts a session id from argv using spec's
// SessionIDFlag, SessionIDFlags, and ResumeArgs tokens.
func SessionIDFromArgs(spec LaunchSpec, args []string) string {
	var flags []string
	add := func(f string) {
		f = strings.TrimSpace(f)
		if f == "" {
			return
		}
		for _, existing := range flags {
			if existing == f {
				return
			}
		}
		flags = append(flags, f)
	}
	add(spec.SessionIDFlag)
	for _, f := range spec.SessionIDFlags {
		add(f)
	}
	if len(spec.ResumeArgs) > 0 {
		add(spec.ResumeArgs[len(spec.ResumeArgs)-1])
	}
	value := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		for _, flag := range flags {
			if arg == flag && next != "" && !strings.HasPrefix(next, "-") {
				value = next
			} else if strings.HasPrefix(flag, "-") {
				if v, ok := strings.CutPrefix(arg, flag+"="); ok && v != "" {
					value = v
				}
			}
		}
	}
	return value
}

// ResolveTranscriptPath expands a transcript path template for one run.
// Session IDs containing path separators or traversal segments are rejected.
func ResolveTranscriptPath(tmpl, home, configDir, repoPath, sessionID string) (string, error) {
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		return "", errors.New("agentadapter: empty transcript path template")
	}
	sessionID = strings.TrimSpace(sessionID)
	if strings.Contains(tmpl, "{{session_id}}") {
		if sessionID == "" {
			return "", errors.New("agentadapter: session id is empty")
		}
		if sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\`) {
			return "", fmt.Errorf("agentadapter: invalid session id %q", sessionID)
		}
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if configDir == "" && home != "" {
		configDir = filepath.Join(home, ".config")
	}
	repoClean := ""
	repoSlug := ""
	repoHash := ""
	if repoPath != "" {
		repoClean = filepath.Clean(repoPath)
		repoSlug = slugifyPath(repoClean)
		sum := sha256.Sum256([]byte(repoClean))
		repoHash = hex.EncodeToString(sum[:])
	}
	p := tmpl
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	replacer := strings.NewReplacer(
		"{{home}}", home,
		"{{config_dir}}", configDir,
		"{{repo_path}}", repoClean,
		"{{repo_slug}}", repoSlug,
		"{{repo_hash}}", repoHash,
		"{{session_id}}", sessionID,
	)
	p = replacer.Replace(p)
	if p == "" {
		return "", errors.New("agentadapter: resolved transcript path is empty")
	}
	return filepath.Clean(p), nil
}

// LookupField resolves a dot-separated field path inside a decoded JSON object.
func LookupField(obj map[string]any, path string) (any, bool) {
	path = strings.TrimSpace(path)
	if obj == nil || path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var cur any = obj
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// LoadJSONFile reads and validates a declarative Spec from a JSON file.
func LoadJSONFile(path string) (Spec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, fmt.Errorf("agentadapter: read %s: %w", path, err)
	}
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return Spec{}, fmt.Errorf("agentadapter: parse %s: %w", path, err)
	}
	spec = spec.Normalize()
	if err := spec.Validate(); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

// MergeSpec fills zero-valued fields in base from overlay.
func MergeSpec(base, overlay Spec) Spec {
	out := base.Clone()
	if out.Kind == "" {
		out.Kind = overlay.Kind
	}
	if out.Label == "" {
		out.Label = overlay.Label
	}
	if out.Binary == "" {
		out.Binary = overlay.Binary
	}
	if len(out.Args) == 0 && len(overlay.Args) > 0 {
		out.Args = append([]string(nil), overlay.Args...)
	}
	if out.Protocol == "" {
		out.Protocol = overlay.Protocol
	}
	if len(out.Capabilities) == 0 && len(overlay.Capabilities) > 0 {
		out.Capabilities = append([]string(nil), overlay.Capabilities...)
	}
	if len(out.Launch.ResumeArgs) == 0 && len(overlay.Launch.ResumeArgs) > 0 {
		out.Launch.ResumeArgs = append([]string(nil), overlay.Launch.ResumeArgs...)
	}
	if out.Launch.SessionIDFlag == "" {
		out.Launch.SessionIDFlag = overlay.Launch.SessionIDFlag
	}
	if len(out.Launch.SessionIDFlags) == 0 && len(overlay.Launch.SessionIDFlags) > 0 {
		out.Launch.SessionIDFlags = append([]string(nil), overlay.Launch.SessionIDFlags...)
	}
	if out.Launch.ModelFlag == "" {
		out.Launch.ModelFlag = overlay.Launch.ModelFlag
	}
	if out.Launch.EffortFlag == "" {
		out.Launch.EffortFlag = overlay.Launch.EffortFlag
	}
	if len(out.Launch.Efforts) == 0 && len(overlay.Launch.Efforts) > 0 {
		out.Launch.Efforts = append([]string(nil), overlay.Launch.Efforts...)
	}
	if len(out.Launch.ExtraArgs) == 0 && len(overlay.Launch.ExtraArgs) > 0 {
		out.Launch.ExtraArgs = append([]string(nil), overlay.Launch.ExtraArgs...)
	}
	t := &out.Transcript
	ot := overlay.Transcript
	if t.Format == "" {
		t.Format = ot.Format
	}
	if t.PathTemplate == "" {
		t.PathTemplate = ot.PathTemplate
	}
	if t.SessionGlob == "" {
		t.SessionGlob = ot.SessionGlob
	}
	if t.RoleField == "" {
		t.RoleField = ot.RoleField
	}
	if t.ContentField == "" {
		t.ContentField = ot.ContentField
	}
	if t.KindField == "" {
		t.KindField = ot.KindField
	}
	if t.TimestampField == "" {
		t.TimestampField = ot.TimestampField
	}
	if t.IDField == "" {
		t.IDField = ot.IDField
	}
	if t.SessionIDField == "" {
		t.SessionIDField = ot.SessionIDField
	}
	if t.ToolNameField == "" {
		t.ToolNameField = ot.ToolNameField
	}
	if t.ToolInputField == "" {
		t.ToolInputField = ot.ToolInputField
	}
	if t.ToolOutputField == "" {
		t.ToolOutputField = ot.ToolOutputField
	}
	if t.ModelField == "" {
		t.ModelField = ot.ModelField
	}
	if !t.Usage.HasFields() && ot.Usage.HasFields() {
		t.Usage = ot.Usage
	}
	if len(t.RoleMap) == 0 && len(ot.RoleMap) > 0 {
		t.RoleMap = make(map[string]string, len(ot.RoleMap))
		for k, v := range ot.RoleMap {
			t.RoleMap[k] = v
		}
	}
	if len(t.KindMap) == 0 && len(ot.KindMap) > 0 {
		t.KindMap = make(map[string]string, len(ot.KindMap))
		for k, v := range ot.KindMap {
			t.KindMap[k] = v
		}
	}
	if out.Status.IsEmpty() && !overlay.Status.IsEmpty() {
		out.Status = overlay.Clone().Status
	}
	if out.Dialog.IsEmpty() && !overlay.Dialog.IsEmpty() {
		out.Dialog = overlay.Clone().Dialog
	}
	return out
}

func slugifyPath(p string) string {
	var b strings.Builder
	for _, r := range p {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == ' ':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func trimSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func trimLowerSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Runtime registries for packages (termhost, prompt) that cannot depend on
// orchestrator or config directly.
var (
	regMu      sync.RWMutex
	statusRegs = map[string]*StatusMatcher{}
	launchRegs = map[string]LaunchSpec{}
	dialogRegs = map[string]DialogSpec{}
)

// RegisterRuntime registers a spec's status, launch and dialog rules for
// shared lookup by termhost and prompt.
func RegisterRuntime(spec Spec) error {
	n := spec.Normalize()
	if n.Kind == "" {
		return errors.New("agentadapter: kind is required")
	}
	var matcher *StatusMatcher
	if !n.Status.IsEmpty() {
		var err error
		matcher, err = CompileStatus(n.Status)
		if err != nil {
			return err
		}
	}
	regMu.Lock()
	defer regMu.Unlock()
	if matcher != nil {
		statusRegs[n.Kind] = matcher
	} else {
		delete(statusRegs, n.Kind)
	}
	if len(n.Launch.ResumeArgs) > 0 || n.Launch.SessionIDFlag != "" || len(n.Launch.SessionIDFlags) > 0 {
		launchRegs[n.Kind] = n.Launch
	} else {
		delete(launchRegs, n.Kind)
	}
	if !n.Dialog.IsEmpty() {
		dialogRegs[n.Kind] = n.Dialog
	} else {
		delete(dialogRegs, n.Kind)
	}
	return nil
}

// UnregisterRuntime removes a kind's runtime rules (primarily for tests).
func UnregisterRuntime(kind string) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(statusRegs, kind)
	delete(launchRegs, kind)
	delete(dialogRegs, kind)
}

// MatchStatus runs the registered declarative status rules for kind against
// lines and title. matched is false when no rule is registered for kind.
func MatchStatus(kind string, lines []string, title string) (state string, skip bool, rule string, matched bool) {
	regMu.RLock()
	m := statusRegs[kind]
	regMu.RUnlock()
	if m == nil {
		return "", false, "", false
	}
	state, skip, rule = m.Match(lines, title)
	return state, skip, rule, state != "" || skip
}

// LookupLaunch returns the registered launch spec for kind.
func LookupLaunch(kind string) (LaunchSpec, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	l, ok := launchRegs[kind]
	return l, ok
}

// LookupDialog returns the registered dialog spec for kind.
func LookupDialog(kind string) (DialogSpec, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	d, ok := dialogRegs[kind]
	return d, ok
}
