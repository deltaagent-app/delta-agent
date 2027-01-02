// Package transcript normalizes agent conversation logs into model.Message
// streams.
//
// Native adapters read Claude Code JSONL logs (~/.claude/projects), Codex
// rollout JSONL files (~/.codex/sessions), the OpenCode SQLite store
// (~/.local/share/opencode/opencode.db, read-only) and Antigravity CLI
// transcripts (~/.gemini/antigravity-cli/brain). There is no terminal
// fallback: the conversation shows what the agent logged, and the terminal
// itself stays in herdr (and the UI's terminal drawer).
package transcript

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

// Agent kinds understood by the registry.
const (
	AgentClaude   = "claude"
	AgentCodex    = "codex"
	AgentOpenCode = "opencode"
	AgentAgy      = "agy"
)

var (
	// ErrNoTranscript reports that no native transcript exists (yet). Callers
	// can keep polling for it; the raw terminal stays available in herdr.
	ErrNoTranscript = errors.New("transcript: no transcript available")

	// ErrUnsupportedAgent reports an agent kind the registry does not know.
	ErrUnsupportedAgent = errors.New("transcript: unsupported agent kind")
)

// RunRef identifies the agent run whose conversation should be read.
type RunRef struct {
	AgentKind      string // "claude" | "codex" | "opencode" | "agy"
	AgentSessionID string // from herdr agent_session.value
	RepoPath       string // absolute checkout path
	PaneID         string
	Cwd            string
	// ConfigDir is the selected account's agent config directory. For Claude it
	// is CLAUDE_CONFIG_DIR, which holds projects/ and .credentials.json. Empty
	// falls back to the registry home's ~/.claude.
	ConfigDir string
	// Since, when set, is when the run started: Usage.Context counts only
	// the calls recorded from then on, so a run that resumed a session gets
	// its own figures. Zero counts the whole log.
	Since time.Time
	// ContextUntil limits OpenCode context on recovery to the run's end.
	ContextUntil *time.Time
	// PricingProvider is the models.dev provider whose list prices price the
	// run's calls when the agent's own provider is not the one that bills
	// them (opencode-go for Claude Code and Codex on opencode-go/<model>).
	// Empty prices from the agent's own provider.
	PricingProvider string
	// ACPLogDir is set for a run driven over the Agent Client Protocol: the
	// folder of its session's log, which is then read whatever AgentKind is.
	ACPLogDir string
}

// Cursor is the resumable position in a transcript source. For file-backed
// sources Offset is a byte offset; for OpenCode it is the unix-millisecond
// timestamp of the last message row.
type Cursor struct {
	Path   string
	Offset int64
}

// Source yields normalized messages appended after Cursor. Read may be called
// repeatedly and must not repeat messages once the returned cursor is used.
type Source interface {
	Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error)
	Close() error
}

// BacklogReader is implemented by sources whose Read stops at a size cap, so
// a long log (read from its start again after a restart) takes several Reads
// to catch up. Behind reports whether the last Read left complete records
// unread. While it does, what the source derived from the records it has
// consumed, such as Background, describes an earlier point of the log rather
// than the agent now.
type BacklogReader interface {
	Behind() bool
}

var (
	_ BacklogReader = (*claudeSource)(nil)
	_ BacklogReader = (*codexSource)(nil)
	_ BacklogReader = (*agySource)(nil)
)

// Adapter opens a Source for one run.
type Adapter interface {
	Kind() string
	Open(ctx context.Context, ref RunRef) (Source, error)
}

// SessionFinder is optionally implemented by adapters that can probe for a
// session's transcript path and recover a session id from its initial prompt.
type SessionFinder interface {
	DetectLog(ref RunRef) (string, error)
	FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (sessionID, path string, err error)
}

// CapabilityProvider is optionally implemented by adapters whose structured
// capabilities differ from the built-in default set.
type CapabilityProvider interface {
	Capabilities() []string
}

// LogUsageReader is optionally implemented by adapters that can compute usage
// for an ended run directly from its transcript path.
type LogUsageReader interface {
	LogUsage(ctx context.Context, path, sessionID, pricingProvider string, since, until time.Time, prices *pricing.Catalog) (Usage, error)
}

// Deps configures a Registry.
type Deps struct {
	HomeDir string // optional override, default os.UserHomeDir
	// Prices prices the tokens of agents that report no cost of their own
	// (Codex, Antigravity CLI, OpenCode on a subscription, and Claude Code
	// until it exits).
	// Nil prices from the snapshot built into the binary.
	Prices *pricing.Catalog
}

// Registry selects the best transcript source for an agent run.
type Registry struct {
	home    string
	homeDir string // explicit Deps.HomeDir; empty means the process home (XDG_DATA_HOME applies)
	prices  *pricing.Catalog

	mu       sync.RWMutex
	adapters map[string]Adapter
}

// NewRegistry returns a registry using d with all built-in adapters
// registered. A missing HomeDir is resolved from the process environment when
// a native transcript is opened.
func NewRegistry(d Deps) *Registry {
	raw := strings.TrimSpace(d.HomeDir)
	home := raw
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	r := &Registry{
		home:     home,
		homeDir:  raw,
		prices:   d.Prices,
		adapters: make(map[string]Adapter),
	}
	r.registerBuiltins()
	return r
}

// At returns the registry that reads the sessions in another home, such as
// one that belongs to a task alone: the same adapters and prices. An empty
// home is r itself.
func (r *Registry) At(home string) *Registry {
	if r == nil || home == "" || filepath.Clean(home) == filepath.Clean(r.home) {
		return r
	}
	out := NewRegistry(Deps{HomeDir: home, Prices: r.prices})
	r.mu.RLock()
	defer r.mu.RUnlock()
	for kind, a := range r.adapters {
		switch a := a.(type) {
		case *claudeAdapter, *codexAdapter, *opencodeAdapter, *agyAdapter:
			// NewRegistry made this one.
		case *declarativeAdapter:
			b := *a
			b.home = home
			out.adapters[kind] = &b
		default:
			out.adapters[kind] = a
		}
	}
	return out
}

func (r *Registry) registerBuiltins() {
	r.adapters[AgentClaude] = &claudeAdapter{home: r.home, prices: r.prices}
	r.adapters[AgentCodex] = &codexAdapter{home: r.home, prices: r.prices}
	r.adapters[AgentOpenCode] = &opencodeAdapter{home: r.homeDir, prices: r.prices}
	r.adapters[AgentAgy] = &agyAdapter{home: r.home, prices: r.prices}
}

// Register adds or replaces an Adapter in the registry.
func (r *Registry) Register(a Adapter) {
	if r == nil || a == nil {
		return
	}
	kind := strings.TrimSpace(a.Kind())
	if kind == "" {
		return
	}
	r.mu.Lock()
	if r.adapters == nil {
		r.adapters = make(map[string]Adapter)
	}
	r.adapters[kind] = a
	r.mu.Unlock()
}

// Unregister removes an adapter from the registry.
func (r *Registry) Unregister(kind string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.adapters, kind)
	r.mu.Unlock()
}

// RegisterSpec registers the reader spec describes: of a JSONL log, or of an
// ACP session.
func (r *Registry) RegisterSpec(spec agentadapter.Spec) error {
	if r == nil {
		return errors.New("transcript: nil registry")
	}
	n := spec.Normalize()
	if err := n.Validate(); err != nil {
		return err
	}
	if n.IsACP() {
		r.Register(&acpAdapter{kind: n.Kind})
		return nil
	}
	if n.Transcript.Format != agentadapter.TranscriptFormatJSONL {
		return fmt.Errorf("transcript: adapter %q has no native transcript format", n.Kind)
	}
	r.Register(&declarativeAdapter{spec: n, home: r.home, prices: r.prices})
	return nil
}

// Prices returns the catalog the registry prices usage with; nil means the
// embedded snapshot.
func (r *Registry) Prices() *pricing.Catalog {
	if r == nil {
		return nil
	}
	return r.prices
}

// Home returns the directory the registry reads agent sessions from: the
// operator's home, or the view of the agent user's home when agents run as a
// separate account.
func (r *Registry) Home() string {
	if r == nil {
		return ""
	}
	return r.home
}

// HomeDir returns the explicit home directory passed to NewRegistry, or ""
// when the registry reads the process's own home (so XDG_DATA_HOME applies).
func (r *Registry) HomeDir() string {
	if r == nil {
		return ""
	}
	return r.homeDir
}

// adapterFor is the adapter that reads ref's run.
func (r *Registry) adapterFor(ref RunRef) (Adapter, bool) {
	if ref.ACPLogDir != "" {
		return &acpAdapter{kind: ref.AgentKind}, true
	}
	return r.adapter(ref.AgentKind)
}

// For returns the run's native source. An error wrapping ErrNoTranscript means
// the agent's log is not there (yet), for example because the session id is
// still unknown.
func (r *Registry) For(ref RunRef) (Source, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil registry", ErrNoTranscript)
	}

	adapter, ok := r.adapterFor(ref)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedAgent, ref.AgentKind)
	}
	src, err := adapter.Open(context.Background(), ref)
	if err == nil && src != nil {
		return src, nil
	}
	if err == nil {
		err = fmt.Errorf("%w: %s returned no source", ErrNoTranscript, ref.AgentKind)
	}
	return nil, err
}

// DetectLog probes whether a native transcript exists for ref through the
// registered adapter.
func (r *Registry) DetectLog(ref RunRef) (string, bool) {
	if r == nil {
		return "", false
	}
	a, ok := r.adapterFor(ref)
	if !ok {
		return "", false
	}
	sf, ok := a.(SessionFinder)
	if !ok {
		return "", false
	}
	path, err := sf.DetectLog(ref)
	return path, err == nil && path != ""
}

// FindSessionByPrompt finds a run's session id and transcript path from its
// initial prompt through the registered adapter.
func (r *Registry) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	if r == nil {
		return "", "", fmt.Errorf("%w: nil registry", ErrNoTranscript)
	}
	a, ok := r.adapterFor(ref)
	if !ok {
		return "", "", fmt.Errorf("%w: %q", ErrUnsupportedAgent, ref.AgentKind)
	}
	sf, ok := a.(SessionFinder)
	if !ok {
		return "", "", fmt.Errorf("%w: %s does not support prompt session discovery", ErrNoTranscript, ref.AgentKind)
	}
	return sf.FindSessionByPrompt(ref, prompt, from, until)
}

// LogUsage computes usage for an ended run through the registered adapter when
// it implements LogUsageReader.
func (r *Registry) LogUsage(ctx context.Context, kind, path, sessionID, pricingProvider string, since, until time.Time, prices *pricing.Catalog) (Usage, bool, error) {
	if r == nil {
		return Usage{}, false, nil
	}
	a, ok := r.adapter(kind)
	if !ok {
		return Usage{}, false, nil
	}
	ur, ok := a.(LogUsageReader)
	if !ok {
		return Usage{}, false, nil
	}
	u, err := ur.LogUsage(ctx, path, sessionID, pricingProvider, since, until, prices)
	return u, true, err
}

// Native reports whether kind has a native transcript parser. Resume support
// is owned by the orchestrator and is deliberately not reported here.
func (r *Registry) Native(kind string) bool {
	if r == nil {
		return false
	}
	_, ok := r.adapter(kind)
	return ok
}

// Capabilities lists what a native transcript parser can preserve. It is the
// single source of truth the orchestrator exposes through Agents(); unsupported
// or terminal-only kinds have no structured capabilities.
func (r *Registry) Capabilities(kind string) []string {
	if r == nil {
		return nil
	}
	a, ok := r.adapter(kind)
	if !ok {
		return nil
	}
	if cp, ok := a.(CapabilityProvider); ok {
		return cp.Capabilities()
	}
	return []string{"structured_tools", "thinking", "usage"}
}

// Available reports whether kind has a transcript implementation registered.
func (r *Registry) Available(kind string) bool {
	if r != nil {
		if _, ok := r.adapter(kind); ok {
			return true
		}
	}
	switch kind {
	case AgentClaude, AgentCodex, AgentOpenCode, AgentAgy:
		return true
	default:
		return false
	}
}

func (r *Registry) adapter(kind string) (Adapter, bool) {
	r.mu.RLock()
	a, ok := r.adapters[kind]
	r.mu.RUnlock()
	return a, ok
}

// resolveHome returns the effective home directory.
func resolveHome(homeDir string) (string, error) {
	if strings.TrimSpace(homeDir) != "" {
		return filepath.Clean(homeDir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", errors.New("home directory is empty")
	}
	return filepath.Clean(home), nil
}

func isRegularFile(path string) bool {
	info, err := homefs.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// shortHash returns the first 8 bytes of a SHA-256 as lowercase hex. It is
// used only where the transcript gives no stable identifier of its own.
func shortHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// The status lines the adapters write, as the panel's catalogue words them.
var (
	msgContextCompacted = i18n.Define("server.status.contextCompacted",
		"Context compacted",
		"Status line in a task's conversation: the agent summarised its earlier conversation to free room.")
	msgTranscriptRotated = i18n.Define("server.status.transcriptRotated",
		"transcript rotated; resetting to start",
		"Status line in a task's conversation: the agent's log file was replaced, so Delta Agent reads it again from the start.")
)

// statusMessage is a status line m in a conversation, its English and its
// code.
func statusMessage(role model.MessageRole, m i18n.Message, sourceKey string, at time.Time) model.Message {
	content, msg := m.Say(nil)
	return model.Message{
		Role:       role,
		Kind:       model.KindStatus,
		Content:    content,
		ContentMsg: msg,
		SourceKey:  sourceKey,
		CreatedAt:  at,
	}
}
