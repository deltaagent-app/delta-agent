package orchestrator

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
	"unicode"
)

// newID returns a short, URL-safe, collision-resistant identifier.
func newID(prefix string) string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic("orchestrator: entropy source failed: " + err.Error())
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
	return prefix + strings.ToLower(enc)
}

// newSessionUUID returns a random RFC 4122 version 4 UUID, the form Claude's
// --session-id flag requires.
func newSessionUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("orchestrator: entropy source failed: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// slugify produces a lowercase agent-name-safe fragment.
func slugify(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 16 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "task"
	}
	if out[0] < 'a' || out[0] > 'z' {
		out = "t" + out
	}
	return out
}

// agentName builds a unique herdr agent name: [a-z][a-z0-9_-]{0,31}.
func agentName(title, runID string) string {
	base := slugify(title)
	if len(base) > 18 {
		base = strings.TrimRight(base[:18], "-")
	}
	suffix := runID
	if len(suffix) > 4 {
		suffix = suffix[len(suffix)-4:]
	}
	name := base + "-" + suffix
	if len(name) > 32 {
		name = name[:32]
	}
	return name
}

// WorkspaceLabel is the marker reconcile uses to recognise platform-owned
// workspaces, and the name `delta-agent attach` finds a task's pane by. Keep the
// prefix stable.
func WorkspaceLabel(taskID string) string {
	short := taskID
	if len(short) > 8 {
		short = short[len(short)-8:]
	}
	return "task-" + short
}
