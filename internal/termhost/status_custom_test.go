package termhost

import (
	"testing"

	"deltaagent.app/delta-agent/internal/agentadapter"
)

func TestClassifyCustomStatusRules(t *testing.T) {
	kind := "test-custom-cli"
	t.Cleanup(func() { agentadapter.UnregisterRuntime(kind) })

	err := agentadapter.RegisterRuntime(agentadapter.Spec{
		Kind: kind,
		Launch: agentadapter.LaunchSpec{
			ResumeArgs:    []string{"--resume"},
			SessionIDFlag: "--session-id",
		},
		Status: agentadapter.StatusSpec{
			Working: []string{`(?i)esc to cancel`},
			Blocked: []string{`(?i)allow execution\?`},
			Idle:    []string{`^\s*>\s*$`},
		},
	})
	if err != nil {
		t.Fatalf("RegisterRuntime: %v", err)
	}

	v := classify(kind, newScreen("working (esc to cancel)", "", "", false))
	if v.state != statusWorking {
		t.Fatalf("working = %+v, want working", v)
	}
	v = classify(kind, newScreen("Allow execution?\n1. Yes", "", "", false))
	if v.state != statusBlocked {
		t.Fatalf("blocked = %+v, want blocked", v)
	}
	v = classify(kind, newScreen("Done.\n>", "", "", false))
	if v.state != statusIdle {
		t.Fatalf("idle = %+v, want idle", v)
	}

	ses := sessionFromArgs(kind, []string{"--session-id", "my-ses-99"})
	if ses == nil || ses.Value != "my-ses-99" || ses.Agent != kind {
		t.Fatalf("sessionFromArgs = %+v, want my-ses-99", ses)
	}
}
