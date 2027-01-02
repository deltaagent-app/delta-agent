package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// EventLog is the log of one session, a LogEntry to a line. An ACP agent
// keeps its conversation in whatever form it likes; this is the one Delta
// Agent reads, also for what happened while the server was away.
type EventLog struct {
	mu sync.Mutex
	f  *os.File
}

var logNameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,99}$`)

// LogPath is the log of a session in dir. The agent names its sessions, and
// it may run isolated from whoever writes the log: a name that is not plainly
// a file's is replaced by its hash.
func LogPath(dir, sessionID string) string {
	name := sessionID
	if !logNameRE.MatchString(name) {
		sum := sha256.Sum256([]byte(sessionID))
		name = "sha256-" + hex.EncodeToString(sum[:])
	}
	return filepath.Join(dir, name+".jsonl")
}

// OpenEventLog opens the log of a session in dir, to append to it.
func OpenEventLog(dir, sessionID string) (*EventLog, error) {
	if sessionID == "" {
		return nil, errors.New("the session has no id")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := LogPath(dir, sessionID)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	l := &EventLog{f: f}
	// A writer that was killed can leave half a line, which would swallow
	// the next one.
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
			_, _ = f.Write([]byte{'\n'})
		}
	}
	return l, nil
}

// Append writes e, with the time when it has none.
func (l *EventLog) Append(e LogEntry) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return os.ErrClosed
	}
	_, err = l.f.Write(append(data, '\n'))
	return err
}

// Close closes the file.
func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
