package transcript

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

const defaultACPLogTemplate = "{{home}}/.local/share/delta-agent/acp/{{session_id}}.jsonl"

// acpAdapter reads structured Agent Client Protocol (ACP) JSONL event logs
// written by internal/acp.EventLog.
type acpAdapter struct {
	spec   agentadapter.Spec
	home   string
	prices *pricing.Catalog
}

var (
	_ Adapter            = (*acpAdapter)(nil)
	_ SessionFinder      = (*acpAdapter)(nil)
	_ CapabilityProvider = (*acpAdapter)(nil)
)

func (a *acpAdapter) Kind() string { return a.spec.Kind }

func (a *acpAdapter) Capabilities() []string {
	return []string{"structured_tools", "thinking", "usage"}
}

func (a *acpAdapter) DetectLog(ref RunRef) (string, error) {
	tmpl := a.spec.Transcript.PathTemplate
	if tmpl == "" {
		tmpl = defaultACPLogTemplate
	}
	path, err := agentadapter.ResolveTranscriptPath(tmpl, a.home, ref.ConfigDir, ref.RepoPath, ref.AgentSessionID)
	if err != nil {
		return "", fmt.Errorf("%w: acp %s: %v", ErrNoTranscript, a.spec.Kind, err)
	}
	if !isRegularFile(path) {
		return "", fmt.Errorf("%w: acp %s log not found at %s", ErrNoTranscript, a.spec.Kind, path)
	}
	return path, nil
}

func (a *acpAdapter) FindSessionByPrompt(ref RunRef, _ string, _, _ time.Time) (string, string, error) {
	if ref.AgentSessionID == "" {
		return "", "", fmt.Errorf("%w: acp %s requires a session id", ErrNoTranscript, a.spec.Kind)
	}
	path, err := a.DetectLog(ref)
	if err != nil {
		return "", "", err
	}
	return ref.AgentSessionID, path, nil
}

func (a *acpAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := a.DetectLog(ref)
	if err != nil {
		return nil, err
	}
	return &acpSource{path: path}, nil
}

// ACPLogPath returns the default ACP event-log path for sessionID under home.
func ACPLogPath(home, sessionID string) (string, error) {
	if home == "" {
		var err error
		home, err = resolveHome("")
		if err != nil {
			return "", err
		}
	}
	return filepath.Clean(filepath.Join(home, ".local", "share", "delta-agent", "acp", sessionID+".jsonl")), nil
}

type acpSource struct {
	path string

	mu    sync.Mutex
	usage Usage
}

var _ UsageReader = (*acpSource)(nil)

func (s *acpSource) Close() error { return nil }

func (s *acpSource) Usage(_ context.Context) (Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, nil
}

func (s *acpSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	if c.Path != "" && c.Path != s.path {
		c = Cursor{Path: s.path, Offset: 0}
	}
	f, err := homefs.Open(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, c, nil
		}
		return nil, c, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, c, err
	}
	offset := c.Offset
	var out []model.Message
	if info.Size() < offset {
		offset = 0
		s.mu.Lock()
		s.usage = Usage{}
		s.mu.Unlock()
		out = append(out, statusMessage(model.RoleSystem, msgTranscriptRotated, "rotated:"+shortHash([]byte(s.path)), time.Now().UTC()))
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, c, err
	}

	r := bufio.NewReaderSize(f, 64*1024)
	consumed := int64(0)
	for consumed < maxDeclarativeReadBytes {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 {
			break
		}
		if err == io.EOF && line[len(line)-1] != '\n' {
			break
		}
		lineOffset := offset + consumed
		consumed += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry acp.LogEntry
		if json.Unmarshal(trimmed, &entry) != nil {
			continue
		}
		s.recordUsage(entry)
		if msg, ok := convertACPEntry(entry, lineOffset); ok {
			out = append(out, msg)
		}
		if err == io.EOF {
			break
		}
	}
	return out, Cursor{Path: s.path, Offset: offset + consumed}, nil
}

func (s *acpSource) recordUsage(entry acp.LogEntry) {
	u := entry.Usage
	if u == nil && entry.Model == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.Model != "" {
		s.usage.Model = entry.Model
	}
	if u == nil {
		return
	}
	s.usage.Input += int64(u.InputTokens)
	s.usage.Output += int64(u.OutputTokens)
	s.usage.CacheRead += int64(u.CachedReadTokens)
	s.usage.CacheWrite += int64(u.CachedWriteTokens)
	s.usage.CostUSD += u.CostUSD
	if u.ContextUsed > 0 {
		s.usage.Last.Prompt = int64(u.ContextUsed)
	}
	if u.ContextLimit > 0 {
		s.usage.ContextWindow = int64(u.ContextLimit)
	}
}

func convertACPEntry(e acp.LogEntry, offset int64) (model.Message, bool) {
	at := e.Time
	if at.IsZero() {
		at = time.Now().UTC()
	}
	key := fmt.Sprintf("acp-%d", offset)
	switch e.Type {
	case "user":
		if strings.TrimSpace(e.Text) == "" {
			return model.Message{}, false
		}
		return model.Message{
			Role:      model.RoleUser,
			Kind:      model.KindText,
			Content:   e.Text,
			SourceKey: key,
			CreatedAt: at,
		}, true
	case "update":
		if e.Update == nil {
			return model.Message{}, false
		}
		return convertACPUpdate(*e.Update, key, at)
	case "permission_request":
		if e.Permission == nil {
			return model.Message{}, false
		}
		title := e.Permission.ToolCall.Title
		if title == "" {
			title = e.Permission.ToolCall.Kind
		}
		return model.Message{
			Role:      model.RoleSystem,
			Kind:      model.KindStatus,
			Content:   "Permission requested: " + title,
			SourceKey: key,
			CreatedAt: at,
		}, true
	case "permission_response":
		if e.PermissionOutcome == nil {
			return model.Message{}, false
		}
		content := "Permission cancelled"
		if e.PermissionOutcome.Outcome == acp.OutcomeSelected {
			content = "Permission answered: " + e.PermissionOutcome.OptionID
		}
		return model.Message{
			Role:      model.RoleSystem,
			Kind:      model.KindStatus,
			Content:   content,
			SourceKey: key,
			CreatedAt: at,
		}, true
	default:
		return model.Message{}, false
	}
}

func convertACPUpdate(u acp.SessionUpdate, key string, at time.Time) (model.Message, bool) {
	switch u.Type {
	case acp.UpdateAgentMessage:
		if u.Content == nil || u.Content.Text == "" {
			return model.Message{}, false
		}
		return model.Message{
			Role:      model.RoleAssistant,
			Kind:      model.KindText,
			Content:   u.Content.Text,
			SourceKey: key,
			CreatedAt: at,
		}, true
	case acp.UpdateAgentThought:
		if u.Content == nil || u.Content.Text == "" {
			return model.Message{}, false
		}
		return model.Message{
			Role:      model.RoleAssistant,
			Kind:      model.KindThinking,
			Content:   u.Content.Text,
			SourceKey: key,
			CreatedAt: at,
		}, true
	case acp.UpdateUserMessage:
		if u.Content == nil || u.Content.Text == "" {
			return model.Message{}, false
		}
		return model.Message{
			Role:      model.RoleUser,
			Kind:      model.KindText,
			Content:   u.Content.Text,
			SourceKey: key,
			CreatedAt: at,
		}, true
	case acp.UpdateToolCall:
		name := firstNonEmpty(u.Title, u.Kind, u.ToolCallID)
		content := string(u.RawInput)
		if content == "" {
			content = u.Title
		}
		return model.Message{
			Role:      model.RoleAssistant,
			Kind:      model.KindToolUse,
			Content:   content,
			ToolName:  name,
			SourceKey: firstNonEmpty(u.ToolCallID, key),
			CreatedAt: at,
		}, true
	case acp.UpdateToolUpdate:
		if u.Status != "completed" && u.Status != "failed" && len(u.RawOutput) == 0 && len(u.Extra) == 0 {
			return model.Message{}, false
		}
		content := string(u.RawOutput)
		if content == "" && len(u.Extra) > 0 {
			var parts []string
			for _, item := range u.Extra {
				if item.Content != nil && item.Content.Text != "" {
					parts = append(parts, item.Content.Text)
				} else if item.NewText != "" {
					parts = append(parts, item.NewText)
				}
			}
			content = strings.Join(parts, "\n")
		}
		if content == "" {
			content = u.Status
		}
		return model.Message{
			Role:      model.RoleAssistant,
			Kind:      model.KindToolResult,
			Content:   content,
			ToolName:  firstNonEmpty(u.Title, u.Kind),
			SourceKey: key,
			CreatedAt: at,
		}, true
	case acp.UpdatePlan:
		if len(u.Entries) == 0 {
			return model.Message{}, false
		}
		var lines []string
		for _, entry := range u.Entries {
			lines = append(lines, fmt.Sprintf("- [%s] %s", entry.Status, entry.Content))
		}
		return model.Message{
			Role:      model.RoleAssistant,
			Kind:      model.KindStatus,
			Content:   strings.Join(lines, "\n"),
			SourceKey: key,
			CreatedAt: at,
		}, true
	default:
		return model.Message{}, false
	}
}
