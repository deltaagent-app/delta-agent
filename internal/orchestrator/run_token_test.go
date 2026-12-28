package orchestrator

import (
	"context"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// A started run hands its agent a token of its own, never the operator's; the
// token resolves to the task while the run lives and stops working after.
func TestRunGetsItsOwnAPIToken(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, func(c *config.Config) { c.Server.Token = "operator-secret" })
	ctx := context.Background()
	createSharedTask(t, st, "tsk_token", repo)

	if _, err := o.StartTask(ctx, "tsk_token"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspace envs = %v", envs)
	}
	token := envs[0][envPlatformToken]
	if !IsRunToken(token) || strings.Contains(token, "operator-secret") || len(token) < len(RunTokenPrefix)+40 {
		t.Fatalf("DELTA_AGENT_TOKEN = %q, want a run token", token)
	}
	taskID, ok, err := o.RunTokenTask(ctx, token)
	if err != nil || !ok || taskID != "tsk_token" {
		t.Fatalf("RunTokenTask = %q %v %v", taskID, ok, err)
	}
	if _, ok, _ := o.RunTokenTask(ctx, token+"x"); ok {
		t.Fatal("a different token resolved")
	}
	if _, ok, _ := o.RunTokenTask(ctx, RunTokenPrefix); ok {
		t.Fatal("the bare prefix resolved")
	}

	if _, err := o.StopTask(ctx, "tsk_token"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if _, ok, err := o.RunTokenTask(ctx, token); ok || err != nil {
		t.Fatalf("token after stop: ok=%v err=%v", ok, err)
	}
}
