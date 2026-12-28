package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// The UI aborts superseded dashboard reads. Their queries fail with
// context.Canceled, which is not a dashboard failure worth a WARN.
func TestDashboardWarnSkipsAbandonedReads(t *testing.T) {
	var logs bytes.Buffer
	o := &Orchestrator{log: slog.New(slog.NewTextHandler(&logs, nil))}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	o.dashboardWarn(cancelled, "dashboard: secret requests", context.Canceled)
	if logs.Len() != 0 {
		t.Fatalf("abandoned read logged %q", logs.String())
	}

	o.dashboardWarn(context.Background(), "dashboard: secret requests", errors.New("disk I/O error"))
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "disk I/O error") {
		t.Fatalf("live read failure not logged: %q", logs.String())
	}
}
