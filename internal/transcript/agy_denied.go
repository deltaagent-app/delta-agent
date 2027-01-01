package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A subagent of Antigravity CLI whose request the person denies stops at once,
// and its parent is not told: the parent's log says so only when its next turn
// starts. Until then just the subagent's own log, next to the parent's, shows
// that nothing runs any more: the denial is its last record. A message from the
// parent makes the subagent go on, with new records.

// maxAgyLastRecord bounds the read of a subagent's last record. A denial quotes
// the whole command, more than once.
const maxAgyLastRecord = 1 << 20

var (
	// agyDeniedPattern is the error of a call the person denied. One nobody
	// answered in time, or a rule refused, says something else, and the
	// subagent goes on after it.
	agyDeniedPattern = regexp.MustCompile(`^permission check failed for (?s:.*): user denied permission `)
	// agyConversationID keeps an id from the log from naming another folder.
	agyConversationID = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]*$`)
)

// agyDeniedLog is what the last look at a subagent's log found.
type agyDeniedLog struct {
	size   int64
	mod    time.Time
	denied bool
}

// withoutDenied leaves out the subagents in jobs that stopped at a denied
// request.
func (s *agySource) withoutDenied(jobs []model.BackgroundJob) []model.BackgroundJob {
	out := jobs[:0:0]
	for _, j := range jobs {
		if j.Kind == model.BackgroundAgent && s.agentDenied(j.ID) {
			continue
		}
		out = append(out, j)
	}
	return out
}

// agentDenied reports whether the log of subagent id ends at a request the
// person denied. A log that cannot be read does not tell.
func (s *agySource) agentDenied(id string) bool {
	if s.path == "" || !agyConversationID.MatchString(id) {
		return false
	}
	// <brain>/<conversation>/.system_generated/logs/transcript_full.jsonl
	logs := filepath.Dir(s.path)
	brain := filepath.Dir(filepath.Dir(filepath.Dir(logs)))
	path := filepath.Join(brain, id, ".system_generated", "logs", "transcript.jsonl")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	s.deniedMu.Lock()
	defer s.deniedMu.Unlock()
	if last, ok := s.denied[id]; ok && last.size == info.Size() && last.mod.Equal(info.ModTime()) {
		return last.denied
	}
	if s.denied == nil {
		s.denied = map[string]agyDeniedLog{}
	}
	found := agyDeniedLog{size: info.Size(), mod: info.ModTime(), denied: agyEndsDenied(path, info.Size())}
	s.denied[id] = found
	return found.denied
}

// agyEndsDenied reports whether the last record of the log at path is a denied
// request.
func agyEndsDenied(path string, size int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	from := max(0, size-maxAgyLastRecord)
	data, err := io.ReadAll(io.NewSectionReader(f, from, size-from))
	if err != nil || !bytes.HasSuffix(data, []byte{'\n'}) {
		return false
	}
	data = bytes.TrimRight(data, "\r\n")
	data = data[bytes.LastIndexByte(data, '\n')+1:]
	var rec struct {
		Type   string `json:"type"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return false
	}
	return rec.Type == "GENERIC" && rec.Status == "ERROR" && agyDeniedPattern.MatchString(rec.Error)
}
