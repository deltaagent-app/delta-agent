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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

const maxDeclarativeReadBytes = 8 << 20

// declarativeAdapter reads JSONL transcripts described purely by an
// agentadapter.TranscriptSpec.
type declarativeAdapter struct {
	spec   agentadapter.Spec
	home   string
	prices *pricing.Catalog
}

var (
	_ Adapter            = (*declarativeAdapter)(nil)
	_ SessionFinder      = (*declarativeAdapter)(nil)
	_ CapabilityProvider = (*declarativeAdapter)(nil)
)

func (a *declarativeAdapter) Kind() string { return a.spec.Kind }

func (a *declarativeAdapter) Capabilities() []string {
	t := a.spec.Transcript
	var caps []string
	if t.ToolNameField != "" {
		caps = append(caps, "structured_tools")
	}
	if len(t.KindMap) > 0 {
		for _, v := range t.KindMap {
			if strings.EqualFold(v, string(model.KindThinking)) {
				caps = append(caps, "thinking")
				break
			}
		}
	}
	if t.Usage.HasFields() {
		caps = append(caps, "usage")
	}
	return caps
}

func (a *declarativeAdapter) DetectLog(ref RunRef) (string, error) {
	tmpl := a.spec.Transcript.PathTemplate
	if tmpl == "" {
		return "", fmt.Errorf("%w: %s has no transcript path_template", ErrNoTranscript, a.spec.Kind)
	}
	path, err := agentadapter.ResolveTranscriptPath(tmpl, a.home, ref.ConfigDir, ref.RepoPath, ref.AgentSessionID)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrNoTranscript, a.spec.Kind, err)
	}
	if !isRegularFile(path) {
		return "", fmt.Errorf("%w: %s log not found at %s", ErrNoTranscript, a.spec.Kind, path)
	}
	return path, nil
}

func (a *declarativeAdapter) FindSessionByPrompt(ref RunRef, prompt string, from, until time.Time) (string, string, error) {
	pattern := a.spec.Transcript.SessionGlob
	if pattern == "" {
		return "", "", fmt.Errorf("%w: %s has no session_glob", ErrNoTranscript, a.spec.Kind)
	}
	needle := strings.TrimSpace(prompt)
	if needle == "" {
		return "", "", fmt.Errorf("%w: empty prompt", ErrNoTranscript)
	}
	if len(needle) > 200 {
		needle = needle[:200]
	}
	resolved, err := agentadapter.ResolveTranscriptPath(pattern, a.home, ref.ConfigDir, ref.RepoPath, "")
	if err != nil {
		return "", "", fmt.Errorf("%w: %s: %v", ErrNoTranscript, a.spec.Kind, err)
	}
	matches, err := homefs.Glob(resolved)
	if err != nil || len(matches) == 0 {
		return "", "", fmt.Errorf("%w: no %s transcripts matched %s", ErrNoTranscript, a.spec.Kind, resolved)
	}
	sort.Slice(matches, func(i, j int) bool {
		ii, errI := homefs.Stat(matches[i])
		ij, errJ := homefs.Stat(matches[j])
		if errI != nil || errJ != nil {
			return matches[i] > matches[j]
		}
		return ii.ModTime().After(ij.ModTime())
	})
	for _, path := range matches {
		info, err := homefs.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !from.IsZero() && info.ModTime().Before(from.Add(-2*time.Minute)) {
			continue
		}
		if !until.IsZero() && info.ModTime().After(until.Add(2*time.Minute)) {
			continue
		}
		if sid, ok := scanDeclarativeForPrompt(path, a.spec.Transcript, needle); ok {
			if sid == "" {
				sid = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			}
			return sid, path, nil
		}
	}
	return "", "", fmt.Errorf("%w: no %s transcript matched prompt", ErrNoTranscript, a.spec.Kind)
}

func (a *declarativeAdapter) Open(ctx context.Context, ref RunRef) (Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := a.DetectLog(ref)
	if err != nil {
		return nil, err
	}
	return &declarativeSource{path: path, spec: a.spec.Transcript}, nil
}

type declarativeSource struct {
	path string
	spec agentadapter.TranscriptSpec

	mu    sync.Mutex
	usage Usage
}

var _ UsageReader = (*declarativeSource)(nil)

func (s *declarativeSource) Close() error { return nil }

func (s *declarativeSource) Usage(_ context.Context) (Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, nil
}

func (s *declarativeSource) Read(ctx context.Context, c Cursor) ([]model.Message, Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, c, err
	}
	path := s.path
	if c.Path != "" && c.Path != path {
		c = Cursor{Path: path, Offset: 0}
	}
	f, err := homefs.Open(path)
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
		out = append(out, statusMessage(model.RoleSystem, msgTranscriptRotated, "rotated:"+shortHash([]byte(path)), time.Now().UTC()))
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
		// Leave an incomplete trailing line for the next Read.
		if err == io.EOF && line[len(line)-1] != '\n' {
			break
		}
		consumed += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(trimmed, &obj) != nil {
			continue
		}
		s.recordUsage(obj)
		if msg, ok := parseDeclarativeRecord(obj, s.spec, offset+consumed-int64(len(line))); ok {
			out = append(out, msg)
		}
		if err == io.EOF {
			break
		}
	}
	return out, Cursor{Path: path, Offset: offset + consumed}, nil
}

func (s *declarativeSource) recordUsage(obj map[string]any) {
	u := s.spec.Usage
	if !u.HasFields() && s.spec.ModelField == "" {
		return
	}
	in := lookupInt64(obj, u.InputTokens)
	out := lookupInt64(obj, u.OutputTokens)
	cr := lookupInt64(obj, u.CacheReadTokens)
	cw := lookupInt64(obj, u.CacheWriteTokens)
	cost := lookupFloat64(obj, u.CostUSD)
	mdl := lookupString(obj, s.spec.ModelField)
	if in == 0 && out == 0 && cr == 0 && cw == 0 && cost == 0 && mdl == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage.Input += in
	s.usage.Output += out
	s.usage.CacheRead += cr
	s.usage.CacheWrite += cw
	s.usage.CostUSD += cost
	if mdl != "" {
		s.usage.Model = mdl
	}
	if ctxUsed := lookupInt64(obj, u.ContextUsed); ctxUsed > 0 {
		s.usage.Last.Prompt = ctxUsed
	}
	if ctxLimit := lookupInt64(obj, u.ContextLimit); ctxLimit > 0 {
		s.usage.ContextWindow = ctxLimit
	}
}

func parseDeclarativeRecord(obj map[string]any, spec agentadapter.TranscriptSpec, offset int64) (model.Message, bool) {
	roleField := firstNonEmpty(spec.RoleField, "role")
	contentField := firstNonEmpty(spec.ContentField, "content")

	rawRole := strings.ToLower(strings.TrimSpace(lookupString(obj, roleField)))
	role := mapRole(rawRole, spec.RoleMap)

	rawKind := strings.ToLower(strings.TrimSpace(lookupString(obj, spec.KindField)))
	kind := mapKind(rawKind, spec.KindMap)

	content := stringifyValue(lookupAny(obj, contentField))
	toolName := lookupString(obj, spec.ToolNameField)
	toolInput := lookupAny(obj, spec.ToolInputField)
	toolOutput := lookupAny(obj, spec.ToolOutputField)

	if kind == "" {
		switch {
		case toolName != "":
			kind = model.KindToolUse
		case toolOutput != nil:
			kind = model.KindToolResult
		default:
			kind = model.KindText
		}
	}

	if content == "" && toolName == "" && toolOutput == nil {
		return model.Message{}, false
	}

	id := lookupString(obj, firstNonEmpty(spec.IDField, "id"))
	if id == "" {
		id = fmt.Sprintf("off-%d", offset)
	}
	at := lookupTime(obj, firstNonEmpty(spec.TimestampField, "timestamp"))
	if at.IsZero() {
		at = time.Now().UTC()
	}

	msg := model.Message{
		Role:      role,
		Kind:      kind,
		Content:   content,
		ToolName:  toolName,
		SourceKey: id,
		CreatedAt: at,
	}
	if toolInput != nil && msg.Content == "" {
		if b, err := json.Marshal(toolInput); err == nil {
			msg.Content = string(b)
		}
	}
	if toolOutput != nil && msg.Content == "" {
		msg.Content = stringifyValue(toolOutput)
	}
	return msg, true
}

func scanDeclarativeForPrompt(path string, spec agentadapter.TranscriptSpec, needle string) (string, bool) {
	f, err := homefs.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	contentField := firstNonEmpty(spec.ContentField, "content")
	sid := ""
	for i := 0; i < 200; i++ {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 {
			break
		}
		var obj map[string]any
		if json.Unmarshal(bytes.TrimSpace(line), &obj) == nil {
			if spec.SessionIDField != "" && sid == "" {
				sid = lookupString(obj, spec.SessionIDField)
			}
			content := stringifyValue(lookupAny(obj, contentField))
			if content != "" && strings.Contains(content, needle) {
				return sid, true
			}
		}
		if err == io.EOF {
			break
		}
	}
	return "", false
}

func mapRole(raw string, m map[string]string) model.MessageRole {
	if mapped, ok := m[raw]; ok {
		raw = strings.ToLower(strings.TrimSpace(mapped))
	}
	switch raw {
	case "user", "human":
		return model.RoleUser
	case "system", "info", "developer":
		return model.RoleSystem
	default:
		return model.RoleAssistant
	}
}

func mapKind(raw string, m map[string]string) model.MessageKind {
	if raw == "" {
		return ""
	}
	if mapped, ok := m[raw]; ok {
		raw = strings.ToLower(strings.TrimSpace(mapped))
	}
	switch raw {
	case string(model.KindThinking), "thought", "reasoning":
		return model.KindThinking
	case string(model.KindToolUse), "tool_call":
		return model.KindToolUse
	case string(model.KindToolResult):
		return model.KindToolResult
	case string(model.KindStatus):
		return model.KindStatus
	case string(model.KindText), "message":
		return model.KindText
	default:
		return ""
	}
}

func lookupAny(obj map[string]any, path string) any {
	v, ok := agentadapter.LookupField(obj, path)
	if !ok {
		return nil
	}
	return v
}

func lookupString(obj map[string]any, path string) string {
	v, ok := agentadapter.LookupField(obj, path)
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func lookupInt64(obj map[string]any, path string) int64 {
	v, ok := agentadapter.LookupField(obj, path)
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func lookupFloat64(obj map[string]any, path string) float64 {
	v, ok := agentadapter.LookupField(obj, path)
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		n, _ := x.Float64()
		return n
	case string:
		n, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return n
	default:
		return 0
	}
}

func lookupTime(obj map[string]any, path string) time.Time {
	v, ok := agentadapter.LookupField(obj, path)
	if !ok || v == nil {
		return time.Time{}
	}
	switch x := v.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t
		}
	case float64:
		if x > 1e12 {
			return time.UnixMilli(int64(x)).UTC()
		}
		if x > 0 {
			return time.Unix(int64(x), 0).UTC()
		}
	}
	return time.Time{}
}

func stringifyValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		var parts []string
		for _, item := range x {
			if s := stringifyValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if txt, ok := x["text"].(string); ok {
			return txt
		}
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return fmt.Sprint(x)
	}
}
