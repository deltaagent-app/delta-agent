// Package checkrun holds what running a project check's command takes on any
// machine: the bounded tail of its output, the process group (or
// session) it starts in and the signals that stop that group, and
// RunProcess, which runs and stops a check's prepared process: sh -c in the
// task's checkout (Run), or the engine's client of a one-shot container,
// sudo as the agent user or a systemd scope around either, which
// internal/orchestrator's checkexec.go and runner_checks.go prepare. The
// server runs its own checks with it, and a runner the checks of its tasks,
// so a timeout or a cancel stops a check the same way on both:
// its process group, its scope's cgroup.kill (scope.go) or kill run as the
// agent user (AgentStop). It imports only model.
package checkrun

import (
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// TailBuffer keeps the last max bytes written to it.
type TailBuffer struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int64
}

// NewTailBuffer keeps the last max bytes.
func NewTailBuffer(max int) *TailBuffer { return &TailBuffer{max: max} }

func (t *TailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total += int64(len(p))
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return len(p), nil
	}
	if over := len(t.buf) + len(p) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.buf = append(t.buf, p...)
	return len(p), nil
}

// ansiEscape matches terminal control sequences (CSI, OSC and two-byte
// escapes) that would otherwise show as noise in the output tail.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// Result returns the kept tail as valid UTF-8 without terminal escapes, and
// whether earlier output was dropped. A truncated tail starts at a rune
// boundary.
func (t *TailBuffer) Result() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf
	truncated := t.total > int64(len(b))
	if truncated {
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	s := ansiEscape.ReplaceAllString(string(b), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ToValidUTF8(s, "�"), truncated
}
