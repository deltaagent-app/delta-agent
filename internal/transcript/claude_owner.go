package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"deltaagent.app/delta-agent/internal/homefs"
)

// maxClaudeOwnerScan bounds how much of a log ClaudeSessionOwner reads. Claude
// writes the session-owner record within its first few lines.
const maxClaudeOwnerScan = 1 << 20

// ClaudeSessionOwner returns the accountUuid of the first session-owner record
// in a Claude session log, or "" when none is in the first MiB yet.
func ClaudeSessionOwner(path string) (string, error) {
	f, err := homefs.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxClaudeOwnerScan))
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"session-owner"`)) {
			var rec struct {
				Type        string `json:"type"`
				AccountUUID string `json:"accountUuid"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "session-owner" {
				if id := strings.TrimSpace(rec.AccountUUID); id != "" {
					return id, nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return "", nil
			}
			return "", err
		}
	}
}
