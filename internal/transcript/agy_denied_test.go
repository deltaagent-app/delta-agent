package transcript

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestAgyBackgroundLeavesOutDeniedSubagent(t *testing.T) {
	const (
		call    = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"write_file","args":{}}]}` + "\n"
		denied  = `{"step_index":2,"type":"GENERIC","status":"ERROR","error":"permission check failed for write_file \"/tmp/demo-repo/notes.txt\": user denied permission for write_file(/tmp/demo-repo/notes.txt)\nDo not attempt to circumvent this denial."}` + "\n"
		command = `{"step_index":2,"type":"GENERIC","status":"ERROR","error":"permission check failed for unsandboxed \"for f in a; do\\n  echo $f\\ndone\": user denied permission to run command:\nfor f in a; do\n  echo $f\ndone"}` + "\n"
		expired = `{"step_index":2,"type":"GENERIC","status":"ERROR","error":"permission check failed for write_file \"/tmp/demo-repo/notes.txt\": Permission prompt for action 'write_file' on target '/tmp/demo-repo/notes.txt' timed out waiting for user response after 60s"}` + "\n"
		more    = `{"step_index":3,"type":"SYSTEM_MESSAGE","status":"DONE","content":"go on"}` + "\n"
	)
	brain := t.TempDir()
	logOf := func(id string) string {
		return filepath.Join(brain, id, ".system_generated", "logs", "transcript.jsonl")
	}
	s := &agySource{path: filepath.Join(filepath.Dir(logOf("main")), "transcript_full.jsonl")}
	s.bg.start(model.BackgroundJob{ID: "sub-1", Kind: model.BackgroundAgent}, time.Time{})
	s.bg.start(model.BackgroundJob{ID: "../main", Kind: model.BackgroundAgent}, time.Time{})
	s.bg.start(model.BackgroundJob{ID: "task-1", Kind: model.BackgroundShell}, time.Time{})
	if got := len(s.Background()); got != 3 {
		t.Fatalf("without a log of the subagent: %d jobs, want 3", got)
	}
	if err := os.MkdirAll(filepath.Dir(logOf("sub-1")), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, log string
		want      int
	}{
		{"asking", call, 3},
		{"half written", call + denied[:80], 3},
		{"file denied", call + denied, 2},
		{"told to go on", call + denied + more, 3},
		{"command denied", call + command, 2},
		{"expired", call + expired, 3},
	} {
		if err := os.WriteFile(logOf("sub-1"), []byte(c.log), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := s.Background(); len(got) != c.want {
			t.Errorf("%s: jobs %+v, want %d", c.name, got, c.want)
		}
	}
}
