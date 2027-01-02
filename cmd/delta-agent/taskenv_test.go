package main

import (
	"os"
	"testing"
)

func TestClearTaskEnv(t *testing.T) {
	keys := []string{"TOKEN", "RUNNER_TOKEN", "TASK_ID", "PROJECT_ID", "URL", "AGENT_ENV", "TASK_SCOPE"}
	for _, key := range keys {
		t.Setenv("DELTA_AGENT_"+key, "inherited")
	}
	started, invoking := startedInTask, invokingTask
	t.Cleanup(func() { startedInTask, invokingTask = started, invoking })
	clearTaskEnv()
	for _, key := range keys {
		if _, ok := os.LookupEnv("DELTA_AGENT_" + key); ok {
			t.Errorf("DELTA_AGENT_%s leaked", key)
		}
	}
	// serve still learns which task started it.
	if !startedInTask || invokingTask.ID != "inherited" || invokingTask.Scope != "inherited" {
		t.Errorf("started in task = %t, invoking task = %+v", startedInTask, invokingTask)
	}
}
