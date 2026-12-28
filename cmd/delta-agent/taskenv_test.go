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
	clearTaskEnv()
	for _, key := range keys {
		if _, ok := os.LookupEnv("DELTA_AGENT_" + key); ok {
			t.Errorf("DELTA_AGENT_%s leaked", key)
		}
	}
}
